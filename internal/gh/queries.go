package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dnr/canute/internal/model"
)

const actorFrag = `fragment A on Actor { __typename login }`

const prFrag = `fragment PRF on PullRequest {
  id number title body url state isDraft createdAt updatedAt closedAt mergedAt
  author { ...A } authorAssociation
  headRefName baseRefName headRefOid mergeable reviewDecision
  additions deletions changedFiles
  labels(first:30) { nodes { name } }
  assignees(first:10) { nodes { login } }
  reviewRequests(first:30) { nodes { requestedReviewer { __typename ... on User { login } ... on Team { combinedSlug } } } }
  files(first:100) { pageInfo { hasNextPage endCursor } nodes { path additions deletions } }
  commits(last:1) { nodes { commit { oid statusCheckRollup { state } } } }
  timelineItems(last:100, itemTypes:[ISSUE_COMMENT, PULL_REQUEST_REVIEW, PULL_REQUEST_COMMIT,
      HEAD_REF_FORCE_PUSHED_EVENT, REVIEW_REQUESTED_EVENT, REVIEW_REQUEST_REMOVED_EVENT,
      MERGED_EVENT, CLOSED_EVENT, REOPENED_EVENT, READY_FOR_REVIEW_EVENT,
      CONVERT_TO_DRAFT_EVENT, ASSIGNED_EVENT, CROSS_REFERENCED_EVENT]) {
    totalCount
    nodes { __typename ...TL }
  }
  reviewThreads(first:100) {
    totalCount
    nodes {
      id isResolved isOutdated path line originalLine
      comments(first:50) { nodes { id createdAt author { ...A } authorAssociation body url } }
    }
  }
}`

const issueFrag = `fragment ISF on Issue {
  id number title body url state createdAt updatedAt closedAt
  author { ...A } authorAssociation
  labels(first:30) { nodes { name } }
  assignees(first:10) { nodes { login } }
  timelineItems(last:100, itemTypes:[ISSUE_COMMENT, CLOSED_EVENT, REOPENED_EVENT,
      ASSIGNED_EVENT, CROSS_REFERENCED_EVENT]) {
    totalCount
    nodes { __typename ...TL }
  }
}`

const timelineFrag = `fragment TL on Node {
  ... on IssueComment { id createdAt author { ...A } authorAssociation body url }
  ... on PullRequestReview { id createdAt submittedAt state author { ...A } authorAssociation body url }
  ... on PullRequestCommit { url commit { oid committedDate messageHeadline author { user { login } } } }
  ... on HeadRefForcePushedEvent { createdAt actor { ...A } afterCommit { oid } }
  ... on ReviewRequestedEvent { createdAt actor { ...A } requestedReviewer { __typename ... on User { login } ... on Team { combinedSlug } } }
  ... on ReviewRequestRemovedEvent { createdAt actor { ...A } requestedReviewer { __typename ... on User { login } ... on Team { combinedSlug } } }
  ... on MergedEvent { createdAt actor { ...A } }
  ... on ClosedEvent { createdAt actor { ...A } }
  ... on ReopenedEvent { createdAt actor { ...A } }
  ... on ReadyForReviewEvent { createdAt actor { ...A } }
  ... on ConvertToDraftEvent { createdAt actor { ...A } }
  ... on AssignedEvent { createdAt actor { ...A } assignee { ... on User { login } } }
  ... on CrossReferencedEvent { createdAt actor { ...A }
      source { __typename ... on PullRequest { number title url repository { nameWithOwner } }
                          ... on Issue { number title url repository { nameWithOwner } } } }
}`

// --- raw response types ---

type gActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
}

func (a *gActor) conv(assoc string) model.Actor {
	if a == nil {
		return model.Actor{Login: "ghost", Assoc: assoc}
	}
	return model.Actor{Login: a.Login, Bot: a.Typename == "Bot", Assoc: assoc}
}

type gReviewer struct {
	Typename     string `json:"__typename"`
	Login        string `json:"login"`
	CombinedSlug string `json:"combinedSlug"`
}

func (r *gReviewer) conv() model.Reviewer {
	if r == nil {
		return model.Reviewer{}
	}
	if r.Typename == "Team" {
		return model.Reviewer{Team: r.CombinedSlug}
	}
	return model.Reviewer{Login: r.Login}
}

type gRef struct {
	Typename   string `json:"__typename"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type gTimelineItem struct {
	Typename          string     `json:"__typename"`
	ID                string     `json:"id"`
	CreatedAt         time.Time  `json:"createdAt"`
	SubmittedAt       *time.Time `json:"submittedAt"`
	Author            *gActor    `json:"author"`
	Actor             *gActor    `json:"actor"`
	AuthorAssociation string     `json:"authorAssociation"`
	Body              string     `json:"body"`
	URL               string     `json:"url"`
	State             string     `json:"state"`
	Commit            *struct {
		OID             string    `json:"oid"`
		CommittedDate   time.Time `json:"committedDate"`
		MessageHeadline string    `json:"messageHeadline"`
		Author          struct {
			User *struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"author"`
	} `json:"commit"`
	AfterCommit *struct {
		OID string `json:"oid"`
	} `json:"afterCommit"`
	RequestedReviewer *gReviewer `json:"requestedReviewer"`
	Assignee          *struct {
		Login string `json:"login"`
	} `json:"assignee"`
	Source *gRef `json:"source"`
}

type gComment struct {
	ID                string    `json:"id"`
	CreatedAt         time.Time `json:"createdAt"`
	Author            *gActor   `json:"author"`
	AuthorAssociation string    `json:"authorAssociation"`
	Body              string    `json:"body"`
	URL               string    `json:"url"`
}

type gNodes[T any] struct {
	TotalCount int `json:"totalCount"`
	PageInfo   struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []T `json:"nodes"`
}

type gFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

func convFiles(fs []gFile) []model.File {
	out := make([]model.File, len(fs))
	for i, f := range fs {
		out[i] = model.File{Path: f.Path, Additions: f.Additions, Deletions: f.Deletions}
	}
	return out
}

type gItem struct {
	Typename          string     `json:"__typename"`
	ID                string     `json:"id"`
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	Body              string     `json:"body"`
	URL               string     `json:"url"`
	State             string     `json:"state"`
	IsDraft           bool       `json:"isDraft"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	ClosedAt          *time.Time `json:"closedAt"`
	Author            *gActor    `json:"author"`
	AuthorAssociation string     `json:"authorAssociation"`
	HeadRefName       string     `json:"headRefName"`
	BaseRefName       string     `json:"baseRefName"`
	HeadRefOid        string     `json:"headRefOid"`
	Mergeable         string     `json:"mergeable"`
	ReviewDecision    string     `json:"reviewDecision"`
	Additions         int        `json:"additions"`
	Deletions         int        `json:"deletions"`
	ChangedFiles      int        `json:"changedFiles"`
	Labels            gNodes[struct {
		Name string `json:"name"`
	}] `json:"labels"`
	Assignees gNodes[struct {
		Login string `json:"login"`
	}] `json:"assignees"`
	ReviewRequests gNodes[struct {
		RequestedReviewer *gReviewer `json:"requestedReviewer"`
	}] `json:"reviewRequests"`
	Files   gNodes[gFile] `json:"files"`
	Commits gNodes[struct {
		Commit struct {
			OID               string `json:"oid"`
			StatusCheckRollup *struct {
				State string `json:"state"`
			} `json:"statusCheckRollup"`
		} `json:"commit"`
	}] `json:"commits"`
	TimelineItems gNodes[gTimelineItem] `json:"timelineItems"`
	ReviewThreads gNodes[struct {
		ID           string           `json:"id"`
		IsResolved   bool             `json:"isResolved"`
		IsOutdated   bool             `json:"isOutdated"`
		Path         string           `json:"path"`
		Line         *int             `json:"line"`
		OriginalLine *int             `json:"originalLine"`
		Comments     gNodes[gComment] `json:"comments"`
	}] `json:"reviewThreads"`
}

func (g *gItem) conv(repo string) *model.Item {
	it := &model.Item{
		Repo:      repo,
		Number:    g.Number,
		Key:       model.MakeKey(repo, g.Number),
		NodeID:    g.ID,
		Title:     g.Title,
		Body:      g.Body,
		URL:       g.URL,
		State:     g.State,
		Draft:     g.IsDraft,
		Author:    g.Author.conv(g.AuthorAssociation),
		CreatedAt: g.CreatedAt,
		UpdatedAt: g.UpdatedAt,
	}
	if g.ClosedAt != nil {
		it.ClosedAt = *g.ClosedAt
	}
	if g.Typename == "PullRequest" {
		it.Kind = model.KindPR
	} else {
		it.Kind = model.KindIssue
	}
	for _, l := range g.Labels.Nodes {
		it.Labels = append(it.Labels, l.Name)
	}
	for _, a := range g.Assignees.Nodes {
		it.Assignees = append(it.Assignees, a.Login)
	}
	if it.Kind == model.KindPR {
		it.HeadRef, it.BaseRef, it.HeadOID = g.HeadRefName, g.BaseRefName, g.HeadRefOid
		it.Mergeable, it.ReviewDecision = g.Mergeable, g.ReviewDecision
		it.Additions, it.Deletions, it.ChangedFiles = g.Additions, g.Deletions, g.ChangedFiles
		for _, rr := range g.ReviewRequests.Nodes {
			if r := rr.RequestedReviewer.conv(); r != (model.Reviewer{}) {
				it.ReviewRequests = append(it.ReviewRequests, r)
			}
		}
		it.Files = convFiles(g.Files.Nodes)
		if len(g.Commits.Nodes) > 0 {
			if r := g.Commits.Nodes[0].Commit.StatusCheckRollup; r != nil {
				it.HeadCheck = r.State
			}
		}
		for _, t := range g.ReviewThreads.Nodes {
			th := model.Thread{ID: t.ID, Path: t.Path, Resolved: t.IsResolved, Outdated: t.IsOutdated}
			if t.Line != nil {
				th.Line = *t.Line
			} else if t.OriginalLine != nil {
				th.Line = *t.OriginalLine
			}
			for _, c := range t.Comments.Nodes {
				th.Comments = append(th.Comments, model.Comment{
					ID: c.ID, At: c.CreatedAt, Actor: c.Author.conv(c.AuthorAssociation), Body: c.Body, URL: c.URL,
				})
			}
			it.Threads = append(it.Threads, th)
		}
	}
	it.EventsTruncated = g.TimelineItems.TotalCount > len(g.TimelineItems.Nodes)
	for _, t := range g.TimelineItems.Nodes {
		if ev, ok := convEvent(&t); ok {
			it.Events = append(it.Events, ev)
		}
	}
	return it
}

func convEvent(t *gTimelineItem) (model.Event, bool) {
	ev := model.Event{At: t.CreatedAt, ID: t.ID, URL: t.URL, Body: t.Body}
	if t.Actor != nil {
		ev.Actor = t.Actor.conv("")
	}
	switch t.Typename {
	case "IssueComment":
		ev.Type = model.EvComment
		ev.Actor = t.Author.conv(t.AuthorAssociation)
	case "PullRequestReview":
		if t.State == "PENDING" || t.SubmittedAt == nil {
			return ev, false
		}
		ev.Type = model.EvReview
		ev.At = *t.SubmittedAt
		ev.State = t.State
		ev.Actor = t.Author.conv(t.AuthorAssociation)
	case "PullRequestCommit":
		if t.Commit == nil {
			return ev, false
		}
		ev.Type = model.EvCommit
		ev.At = t.Commit.CommittedDate
		ev.Target = t.Commit.OID
		ev.Title = t.Commit.MessageHeadline
		if u := t.Commit.Author.User; u != nil {
			ev.Actor = model.Actor{Login: u.Login}
		}
	case "HeadRefForcePushedEvent":
		ev.Type = model.EvForcePush
		if t.AfterCommit != nil {
			ev.Target = t.AfterCommit.OID
		}
	case "ReviewRequestedEvent":
		ev.Type = model.EvReviewReq
		ev.Target = t.RequestedReviewer.conv().String()
	case "ReviewRequestRemovedEvent":
		ev.Type = model.EvReviewReqRm
		ev.Target = t.RequestedReviewer.conv().String()
	case "MergedEvent":
		ev.Type = model.EvMerged
	case "ClosedEvent":
		ev.Type = model.EvClosed
	case "ReopenedEvent":
		ev.Type = model.EvReopened
	case "ReadyForReviewEvent":
		ev.Type = model.EvReadyForReview
	case "ConvertToDraftEvent":
		ev.Type = model.EvDraft
	case "AssignedEvent":
		ev.Type = model.EvAssigned
		if t.Assignee != nil {
			ev.Target = t.Assignee.Login
		}
	case "CrossReferencedEvent":
		if t.Source == nil || t.Source.Number == 0 {
			return ev, false
		}
		ev.Type = model.EvCrossRef
		ev.Target = string(model.MakeKey(t.Source.Repository.NameWithOwner, t.Source.Number))
		ev.Title = t.Source.Title
		ev.URL = t.Source.URL
	default:
		return ev, false
	}
	return ev, true
}

var loginRE = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// RateInfo reports GraphQL rate limit status after a call.
type RateInfo struct {
	Cost      int       `json:"cost"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"resetAt"`
}

// FetchItems hydrates the given items (issues or PRs) in one query. Items that
// are not found are omitted from the result.
func (c *Client) FetchItems(ctx context.Context, keys []model.Key) ([]*model.Item, *RateInfo, error) {
	var sb strings.Builder
	sb.WriteString("query {\n")
	repos := make([]string, len(keys))
	for i, k := range keys {
		repo, num, ok := k.Split()
		if !ok || !repoRE.MatchString(repo) {
			return nil, nil, fmt.Errorf("bad key %q", k)
		}
		repos[i] = repo
		owner, name, _ := strings.Cut(repo, "/")
		fmt.Fprintf(&sb, "  i%d: repository(owner:%q, name:%q) { issueOrPullRequest(number:%d) { __typename ...PRF ...ISF } }\n",
			i, owner, name, num)
	}
	sb.WriteString("  rateLimit { cost remaining resetAt }\n}\n")
	sb.WriteString(prFrag + "\n" + issueFrag + "\n" + timelineFrag + "\n" + actorFrag + "\n")

	var raw map[string]json.RawMessage
	err := c.GraphQL(ctx, sb.String(), nil, &raw)
	var gerrs GraphQLErrors
	if err != nil && !(errors.As(err, &gerrs) && gerrs.OnlyNotFound() && raw != nil) {
		return nil, nil, err
	}
	var out []*model.Item
	for i := range keys {
		r, ok := raw[fmt.Sprintf("i%d", i)]
		if !ok || string(r) == "null" {
			continue
		}
		var wrap struct {
			IssueOrPullRequest *gItem `json:"issueOrPullRequest"`
		}
		if err := json.Unmarshal(r, &wrap); err != nil {
			return nil, nil, fmt.Errorf("decoding %s: %w", keys[i], err)
		}
		if wrap.IssueOrPullRequest == nil {
			continue
		}
		g := wrap.IssueOrPullRequest
		it := g.conv(repos[i])
		if g.Files.PageInfo.HasNextPage {
			more, err := c.fetchMoreFiles(ctx, repos[i], g.Number, g.Files.PageInfo.EndCursor)
			if err != nil {
				return nil, nil, err
			}
			it.Files = append(it.Files, more...)
		}
		out = append(out, it)
	}
	var rate *RateInfo
	if r, ok := raw["rateLimit"]; ok {
		rate = new(RateInfo)
		_ = json.Unmarshal(r, rate)
	}
	return out, rate, nil
}

func (c *Client) fetchMoreFiles(ctx context.Context, repo string, num int, after string) ([]model.File, error) {
	const q = `query($owner:String!, $name:String!, $num:Int!, $after:String) {
  repository(owner:$owner, name:$name) { pullRequest(number:$num) {
    files(first:100, after:$after) { pageInfo { hasNextPage endCursor } nodes { path additions deletions } } } } }`
	owner, name, _ := strings.Cut(repo, "/")
	var files []model.File
	for range 30 {
		var resp struct {
			Repository struct {
				PullRequest struct {
					Files gNodes[gFile] `json:"files"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		err := c.GraphQL(ctx, q, map[string]any{"owner": owner, "name": name, "num": num, "after": after}, &resp)
		if err != nil {
			return nil, err
		}
		f := resp.Repository.PullRequest.Files
		files = append(files, convFiles(f.Nodes)...)
		if !f.PageInfo.HasNextPage {
			break
		}
		after = f.PageInfo.EndCursor
	}
	return files, nil
}

// Updated is a lightweight reference to an item and when it was last updated.
type Updated struct {
	Key       model.Key
	Kind      model.Kind
	UpdatedAt time.Time
}

// ListUpdated lists PRs or issues in repo updated at or after since, newest
// first.
func (c *Client) ListUpdated(ctx context.Context, repo string, kind model.Kind, since time.Time) ([]Updated, error) {
	conn := "issues"
	if kind == model.KindPR {
		conn = "pullRequests"
	}
	q := fmt.Sprintf(`query($owner:String!, $name:String!, $after:String) {
  repository(owner:$owner, name:$name) {
    %s(first:100, after:$after, orderBy:{field:UPDATED_AT, direction:DESC}) {
      pageInfo { hasNextPage endCursor } nodes { number updatedAt } } } }`, conn)
	owner, name, _ := strings.Cut(repo, "/")
	var out []Updated
	var after *string
	for {
		var resp struct {
			Repository map[string]gNodes[struct {
				Number    int       `json:"number"`
				UpdatedAt time.Time `json:"updatedAt"`
			}] `json:"repository"`
		}
		if err := c.GraphQL(ctx, q, map[string]any{"owner": owner, "name": name, "after": after}, &resp); err != nil {
			return nil, err
		}
		page := resp.Repository[conn]
		for _, n := range page.Nodes {
			if n.UpdatedAt.Before(since) {
				return out, nil
			}
			out = append(out, Updated{Key: model.MakeKey(repo, n.Number), Kind: kind, UpdatedAt: n.UpdatedAt})
		}
		if !page.PageInfo.HasNextPage {
			return out, nil
		}
		cur := page.PageInfo.EndCursor
		after = &cur
	}
}

// Search runs an issue/PR search query and returns matching references (up to
// GitHub's 1000 result cap).
func (c *Client) Search(ctx context.Context, query string) ([]Updated, error) {
	const q = `query($q:String!, $after:String) {
  search(query:$q, type:ISSUE, first:100, after:$after) {
    pageInfo { hasNextPage endCursor }
    nodes { __typename
      ... on Issue { number updatedAt repository { nameWithOwner } }
      ... on PullRequest { number updatedAt repository { nameWithOwner } } } } }`
	var out []Updated
	var after *string
	for {
		var resp struct {
			Search gNodes[struct {
				Typename   string    `json:"__typename"`
				Number     int       `json:"number"`
				UpdatedAt  time.Time `json:"updatedAt"`
				Repository struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
			}] `json:"search"`
		}
		if err := c.GraphQL(ctx, q, map[string]any{"q": query, "after": after}, &resp); err != nil {
			return nil, err
		}
		for _, n := range resp.Search.Nodes {
			if n.Number == 0 {
				continue
			}
			kind := model.KindIssue
			if n.Typename == "PullRequest" {
				kind = model.KindPR
			}
			out = append(out, Updated{Key: model.MakeKey(n.Repository.NameWithOwner, n.Number), Kind: kind, UpdatedAt: n.UpdatedAt})
		}
		if !resp.Search.PageInfo.HasNextPage {
			return out, nil
		}
		cur := resp.Search.PageInfo.EndCursor
		after = &cur
	}
}

// Viewer returns the authenticated user's login and name.
func (c *Client) Viewer(ctx context.Context) (login, name string, err error) {
	var resp struct {
		Viewer struct {
			Login string `json:"login"`
			Name  string `json:"name"`
		} `json:"viewer"`
	}
	if err := c.GraphQL(ctx, `{ viewer { login name } }`, nil, &resp); err != nil {
		return "", "", err
	}
	c.Login = resp.Viewer.Login
	return resp.Viewer.Login, resp.Viewer.Name, nil
}

type Member struct {
	Login string
	Name  string
}

// OrgMembers lists all members of an org (with names).
func (c *Client) OrgMembers(ctx context.Context, org string) ([]Member, error) {
	const q = `query($org:String!, $after:String) { organization(login:$org) {
    membersWithRole(first:100, after:$after) { pageInfo { hasNextPage endCursor } nodes { login name } } } }`
	var out []Member
	var after *string
	for {
		var resp struct {
			Organization struct {
				MembersWithRole gNodes[struct {
					Login string `json:"login"`
					Name  string `json:"name"`
				}] `json:"membersWithRole"`
			} `json:"organization"`
		}
		if err := c.GraphQL(ctx, q, map[string]any{"org": org, "after": after}, &resp); err != nil {
			return nil, err
		}
		for _, n := range resp.Organization.MembersWithRole.Nodes {
			out = append(out, Member{Login: n.Login, Name: n.Name})
		}
		pi := resp.Organization.MembersWithRole.PageInfo
		if !pi.HasNextPage {
			return out, nil
		}
		cur := pi.EndCursor
		after = &cur
	}
}

// UserTeams lists the "org/slug" of teams in org that login belongs to.
func (c *Client) UserTeams(ctx context.Context, org, login string) ([]string, error) {
	const q = `query($org:String!, $login:String!) { organization(login:$org) {
    teams(first:100, userLogins:[$login]) { nodes { combinedSlug } } } }`
	var resp struct {
		Organization struct {
			Teams gNodes[struct {
				CombinedSlug string `json:"combinedSlug"`
			}] `json:"teams"`
		} `json:"organization"`
	}
	if err := c.GraphQL(ctx, q, map[string]any{"org": org, "login": login}, &resp); err != nil {
		return nil, err
	}
	var out []string
	for _, t := range resp.Organization.Teams.Nodes {
		out = append(out, t.CombinedSlug)
	}
	return out, nil
}

// UserNames looks up display names for logins (e.g. non-members).
func (c *Client) UserNames(ctx context.Context, logins []string) (map[string]string, error) {
	out := map[string]string{}
	for len(logins) > 0 {
		n := min(len(logins), 50)
		batch := logins[:n]
		logins = logins[n:]
		var sb strings.Builder
		sb.WriteString("query {\n")
		for i, l := range batch {
			if !loginRE.MatchString(l) {
				continue
			}
			fmt.Fprintf(&sb, "  u%d: user(login:%q) { login name }\n", i, l)
		}
		sb.WriteString("}\n")
		var raw map[string]*struct {
			Login string `json:"login"`
			Name  string `json:"name"`
		}
		err := c.GraphQL(ctx, sb.String(), nil, &raw)
		var gerrs GraphQLErrors
		if err != nil && !(errors.As(err, &gerrs) && gerrs.OnlyNotFound()) {
			return out, err
		}
		for _, u := range raw {
			if u != nil {
				out[u.Login] = u.Name
			}
		}
	}
	return out, nil
}
