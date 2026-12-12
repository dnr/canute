// Package model holds the normalized representation of GitHub issues and pull
// requests that canute stores and reasons about. It is deliberately independent
// of the GitHub API response shapes (see package gh for conversion).
package model

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type Kind string

const (
	KindPR    Kind = "pr"
	KindIssue Kind = "issue"
)

// Key identifies an item: "owner/repo#123".
type Key string

func MakeKey(repo string, number int) Key {
	return Key(fmt.Sprintf("%s#%d", repo, number))
}

func (k Key) Split() (repo string, number int, ok bool) {
	s := string(k)
	i := strings.LastIndexByte(s, '#')
	if i < 0 {
		return "", 0, false
	}
	if _, err := fmt.Sscanf(s[i+1:], "%d", &number); err != nil {
		return "", 0, false
	}
	return s[:i], number, true
}

// Actor is a GitHub account reference as seen in API data.
type Actor struct {
	Login string `json:"login,omitempty"`
	Bot   bool   `json:"bot,omitempty"`
	// Assoc is GitHub's authorAssociation relative to the repo, when known
	// (MEMBER, OWNER, COLLABORATOR, CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR, NONE...).
	Assoc string `json:"assoc,omitempty"`
}

type EventType string

const (
	EvComment        EventType = "comment"        // issue-level comment
	EvReview         EventType = "review"         // PR review submission
	EvCommit         EventType = "commit"         // commit on PR
	EvForcePush      EventType = "force_push"     // head ref force-pushed
	EvReviewReq      EventType = "review_req"     // review requested
	EvReviewReqRm    EventType = "review_req_rm"  // review request removed
	EvMerged         EventType = "merged"         //
	EvClosed         EventType = "closed"         //
	EvReopened       EventType = "reopened"       //
	EvReadyForReview EventType = "ready"          //
	EvDraft          EventType = "draft"          // converted to draft
	EvAssigned       EventType = "assigned"       //
	EvCrossRef       EventType = "cross_ref"      // referenced from another issue/PR
	EvOpened         EventType = "opened"         // synthesized from createdAt
	EvThreadComment  EventType = "thread_comment" // synthesized from review threads
)

// Event is one entry in an item's timeline.
type Event struct {
	Type  EventType `json:"type"`
	At    time.Time `json:"at"`
	Actor Actor     `json:"actor"`
	ID    string    `json:"id,omitempty"`
	URL   string    `json:"url,omitempty"`
	Body  string    `json:"body,omitempty"`
	// State is the review state for EvReview (APPROVED, CHANGES_REQUESTED,
	// COMMENTED, DISMISSED).
	State string `json:"state,omitempty"`
	// Target is the subject of the event: requested reviewer ("user" or
	// "org/team"), assignee login, commit oid, or cross-referencing item key.
	Target string `json:"target,omitempty"`
	// Title holds a commit headline or cross-referencing item title.
	Title string `json:"title,omitempty"`
	// Thread is the review thread id for EvThreadComment.
	Thread string `json:"thread,omitempty"`
	Path   string `json:"path,omitempty"`
}

type Comment struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Actor Actor     `json:"actor"`
	Body  string    `json:"body"`
	URL   string    `json:"url,omitempty"`
}

type Thread struct {
	ID       string    `json:"id"`
	Path     string    `json:"path"`
	Line     int       `json:"line,omitempty"`
	Resolved bool      `json:"resolved,omitempty"`
	Outdated bool      `json:"outdated,omitempty"`
	Comments []Comment `json:"comments"`
}

func (t *Thread) Last() *Comment {
	if len(t.Comments) == 0 {
		return nil
	}
	return &t.Comments[len(t.Comments)-1]
}

type File struct {
	Path      string `json:"path"`
	Additions int    `json:"add,omitempty"`
	Deletions int    `json:"del,omitempty"`
}

// Reviewer is a requested reviewer: either a user login or a team ("org/slug").
type Reviewer struct {
	Login string `json:"login,omitempty"`
	Team  string `json:"team,omitempty"`
}

func (r Reviewer) String() string {
	if r.Team != "" {
		return r.Team
	}
	return r.Login
}

// Item is a hydrated issue or pull request.
type Item struct {
	Key       Key       `json:"key"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Kind      Kind      `json:"kind"`
	NodeID    string    `json:"node_id,omitempty"`
	Title     string    `json:"title"`
	Body      string    `json:"body,omitempty"`
	URL       string    `json:"url"`
	State     string    `json:"state"` // OPEN, CLOSED, MERGED
	Draft     bool      `json:"draft,omitempty"`
	Author    Actor     `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ClosedAt  time.Time `json:"closed_at,omitzero"`
	Labels    []string  `json:"labels,omitempty"`
	Assignees []string  `json:"assignees,omitempty"`

	// PR-only fields.
	HeadRef        string     `json:"head_ref,omitempty"`
	BaseRef        string     `json:"base_ref,omitempty"`
	HeadOID        string     `json:"head_oid,omitempty"`
	HeadCheck      string     `json:"head_check,omitempty"` // SUCCESS, FAILURE, ERROR, PENDING, EXPECTED, ""
	Mergeable      string     `json:"mergeable,omitempty"`  // MERGEABLE, CONFLICTING, UNKNOWN
	ReviewDecision string     `json:"review_decision,omitempty"`
	ReviewRequests []Reviewer `json:"review_requests,omitempty"`
	Files          []File     `json:"files,omitempty"`
	ChangedFiles   int        `json:"changed_files,omitempty"`
	Additions      int        `json:"additions,omitempty"`
	Deletions      int        `json:"deletions,omitempty"`
	Threads        []Thread   `json:"threads,omitempty"`

	Events []Event `json:"events,omitempty"`
	// EventsTruncated is set when older timeline events were not fetched.
	EventsTruncated bool `json:"events_truncated,omitempty"`
}

func (it *Item) IsOpen() bool { return it.State == "OPEN" }

// AllEvents returns timeline events plus synthesized events (opened, review
// thread comments), sorted by time.
func (it *Item) AllEvents() []Event {
	evs := make([]Event, 0, len(it.Events)+8)
	evs = append(evs, Event{Type: EvOpened, At: it.CreatedAt, Actor: it.Author, URL: it.URL, Body: it.Body})
	evs = append(evs, it.Events...)
	for _, th := range it.Threads {
		for _, c := range th.Comments {
			evs = append(evs, Event{
				Type: EvThreadComment, At: c.At, Actor: c.Actor, ID: c.ID, URL: c.URL,
				Body: c.Body, Thread: th.ID, Path: th.Path,
			})
		}
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].At.Before(evs[j].At) })
	return evs
}

// FilePaths returns the paths of changed files.
func (it *Item) FilePaths() []string {
	out := make([]string, len(it.Files))
	for i, f := range it.Files {
		out[i] = f.Path
	}
	return out
}
