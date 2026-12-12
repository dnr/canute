// Package triage decides what bucket each item belongs in, why, and what is
// new. "Action" reasons are facts about whose court the ball is in; the score
// (see score.go) only orders things that aren't directly yours.
package triage

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/people"
	"github.com/dnr/canute/internal/store"
)

type Bucket int

const (
	BAction   Bucket = iota // ball is in your court
	BMine                   // yours, waiting on others
	BInvolved               // you participated / were requested / assigned
	BArea                   // high score
	BMaybe                  // medium score
	BLow                    // low score
	BMuted                  // muted by you
	BHidden                 // done (no new activity) or snoozed
)

var bucketNames = [...]string{"action", "mine", "involved", "area", "maybe", "low", "muted", "hidden"}

func (b Bucket) String() string { return bucketNames[b] }

var AllBuckets = []Bucket{BAction, BMine, BInvolved, BArea, BMaybe, BLow, BMuted, BHidden}

// ReasonKind classifies action reasons; mentions and direct review requests
// break through mutes.
type ReasonKind int

const (
	RReview ReasonKind = iota
	RComment
	RThreadReply
	RMention
	RReviewRequest
	RNewCommits
	RCI
	RConflict
	RReadyToMerge
	RAssigned
	RFlag // manually flagged by you
)

type Reason struct {
	Kind ReasonKind
	At   time.Time
	Text string
	// URL of the triggering event, if any.
	URL string
}

func (r Reason) breaksMute() bool { return r.Kind == RMention || r.Kind == RReviewRequest }

type Assessment struct {
	Item   *model.Item
	Bucket Bucket
	// Actions are ball-in-your-court reasons (after done/mute filtering).
	Actions []Reason
	// Info are status notes ("waiting on review from x", "draft").
	Info []string
	// HiddenWhy explains BHidden/BMuted.
	HiddenWhy string

	Mine         bool
	Involved     bool
	Involvement  []string // why involved
	DirectReview bool     // review requested from you directly
	TeamReview   []string // your teams requested
	Assigned     bool

	Score      float64
	ScoreParts []ScorePart

	// New are events by others (excluding bots) since you last saw or
	// dismissed the item.
	New []model.Event
	// LastOther is the time of the latest non-bot activity by someone else.
	LastOther time.Time
	// LastAny is the latest activity by anyone (including bots and you).
	LastAny time.Time
	// MyLast is your latest activity.
	MyLast time.Time

	State store.UserState
}

// Unseen reports whether there is new activity by others.
func (a *Assessment) Unseen() bool { return len(a.New) > 0 }

// SortTime is the time used for ordering within a bucket.
func (a *Assessment) SortTime() time.Time {
	if len(a.Actions) > 0 {
		t := a.Actions[0].At
		for _, r := range a.Actions {
			if r.At.After(t) {
				t = r.At
			}
		}
		return t
	}
	if !a.LastOther.IsZero() {
		return a.LastOther
	}
	return a.Item.UpdatedAt
}

type Context struct {
	Dir     *people.Directory
	MyTeams []string // "org/slug"
	Sources map[model.Key][]store.Source
	Notifs  map[model.Key][]store.Notif
	User    map[model.Key]store.UserState
	Scorer  *Scorer
	Now     time.Time

	mentionRE *regexp.Regexp
}

func (c *Context) mentions(body string) bool {
	if c.mentionRE == nil {
		alts := []string{regexp.QuoteMeta(c.Dir.Me())}
		for _, t := range c.MyTeams {
			alts = append(alts, regexp.QuoteMeta(t))
		}
		c.mentionRE = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_/` + "`" + `])@(?:` + strings.Join(alts, "|") + `)(?:[^A-Za-z0-9/-]|$)`)
	}
	return c.mentionRE.MatchString(stripQuotesAndCode(body))
}

var (
	codeBlockRE = regexp.MustCompile("(?s)```.*?```")
	quoteLineRE = regexp.MustCompile(`(?m)^\s*>.*$`)
)

// stripQuotesAndCode removes fenced code and quoted lines so that quoting
// someone's mention of you doesn't count as a new mention.
func stripQuotesAndCode(s string) string {
	s = codeBlockRE.ReplaceAllString(s, "")
	return quoteLineRE.ReplaceAllString(s, "")
}

func (c *Context) isMe(a model.Actor) bool { return c.Dir.IsMe(a) }

func (c *Context) isOther(a model.Actor) bool { return !c.Dir.IsMe(a) && !c.Dir.IsBot(a) }

func (c *Context) name(a model.Actor) string { return c.Dir.Lookup(a).Plain() }

// Assess computes the assessment for one item.
func (c *Context) Assess(it *model.Item) *Assessment {
	a := &Assessment{Item: it, State: c.User[it.Key]}
	evs := it.AllEvents()
	me := c.Dir.Me()

	a.Mine = c.isMe(it.Author)
	for _, ev := range evs {
		if ev.At.After(a.LastAny) {
			a.LastAny = ev.At
		}
		if c.isMe(ev.Actor) {
			if ev.Type != model.EvCrossRef && ev.At.After(a.MyLast) {
				a.MyLast = ev.At
			}
		} else if c.isOther(ev.Actor) && ev.At.After(a.LastOther) {
			a.LastOther = ev.At
		}
	}
	if slices.ContainsFunc(it.Assignees, func(s string) bool { return strings.EqualFold(s, me) }) {
		a.Assigned = true
	}
	for _, rr := range it.ReviewRequests {
		if strings.EqualFold(rr.Login, me) {
			a.DirectReview = true
		} else if rr.Team != "" && slices.Contains(c.MyTeams, rr.Team) {
			a.TeamReview = append(a.TeamReview, rr.Team)
		}
	}

	var actions []Reason
	add := func(kind ReasonKind, at time.Time, url, format string, args ...any) {
		actions = append(actions, Reason{Kind: kind, At: at, URL: url, Text: fmt.Sprintf(format, args...)})
	}

	if !a.State.FlaggedAt.IsZero() {
		add(RFlag, a.State.FlaggedAt, "", "flagged by you")
	}

	// Mentions of you (or your teams) by others since your last activity.
	{
		var who []string
		var at time.Time
		var url string
		n := 0
		for _, ev := range evs {
			if !c.isOther(ev.Actor) || !ev.At.After(a.MyLast) || ev.Body == "" || !c.mentions(ev.Body) {
				continue
			}
			n++
			who = appendUniq(who, c.name(ev.Actor))
			at, url = ev.At, ev.URL
		}
		if n > 0 {
			times := ""
			if n > 1 {
				times = fmt.Sprintf(" (%d×)", n)
			}
			add(RMention, at, url, "%s mentioned you%s", strings.Join(who, ", "), times)
		}
	}

	// Replies in review threads you participated in.
	var replyWho []string
	var replyAt time.Time
	var replyURL, replyPath string
	replies := 0
	for _, th := range it.Threads {
		var myLastInThread time.Time
		for _, cm := range th.Comments {
			if c.isMe(cm.Actor) {
				myLastInThread = cm.At
			}
		}
		last := th.Last()
		if last == nil || th.Resolved {
			continue
		}
		if !myLastInThread.IsZero() && c.isOther(last.Actor) && last.At.After(myLastInThread) {
			replies++
			replyWho = appendUniq(replyWho, c.name(last.Actor))
			if last.At.After(replyAt) {
				replyAt, replyURL, replyPath = last.At, last.URL, th.Path
			}
		}
	}
	if replies == 1 {
		add(RThreadReply, replyAt, replyURL, "%s replied on %s", replyWho[0], shortPath(replyPath))
	} else if replies > 1 {
		add(RThreadReply, replyAt, replyURL, "replies in %d threads from %s", replies, strings.Join(replyWho, ", "))
	}

	open := it.IsOpen()
	if it.Kind == model.KindPR {
		if a.Mine {
			c.minePR(a, evs, add)
		} else if open {
			c.otherPR(a, evs, add)
		}
	}
	if a.Mine || a.Assigned {
		// New top-level comments on your items (or assigned items).
		var who []string
		var at time.Time
		var url string
		n := 0
		for _, ev := range evs {
			if ev.Type == model.EvComment && c.isOther(ev.Actor) && ev.At.After(a.MyLast) {
				n++
				who = appendUniq(who, c.name(ev.Actor))
				at, url = ev.At, ev.URL
			}
		}
		if n > 0 {
			add(RComment, at, url, "%d new comment%s from %s", n, plural(n), strings.Join(who, ", "))
		}
		if a.Assigned && !a.Mine {
			for _, ev := range evs {
				if ev.Type == model.EvAssigned && strings.EqualFold(ev.Target, me) && ev.At.After(a.MyLast) {
					add(RAssigned, ev.At, "", "assigned to you by %s", c.name(ev.Actor))
				}
			}
		}
	}

	// Involvement.
	if a.Mine {
		a.Involvement = append(a.Involvement, "author")
	}
	if !a.MyLast.IsZero() && !a.Mine {
		a.Involvement = append(a.Involvement, "participated")
	}
	if a.Assigned {
		a.Involvement = append(a.Involvement, "assigned")
	}
	if a.DirectReview {
		a.Involvement = append(a.Involvement, "review requested")
	}
	if !a.State.InvolvedAt.IsZero() {
		a.Involvement = append(a.Involvement, "promoted by you")
	}
	// Team review requests are not personal involvement; rules can score
	// them via TeamReview.
	for _, s := range c.Sources[it.Key] {
		if s.Source == "involves" {
			a.Involvement = appendUniq(a.Involvement, "involved (search)")
		}
	}
	for _, n := range c.Notifs[it.Key] {
		// review_requested and team_mention are mostly team-wide noise; direct
		// requests and your teams' mentions are computed from item data.
		switch n.Reason {
		case "author", "comment", "mention", "assign", "manual", "state_change", "your_activity":
			a.Involvement = appendUniq(a.Involvement, "notif: "+n.Reason)
		}
	}
	a.Involved = len(a.Involvement) > 0

	// New activity since seen/done.
	cut := a.State.SeenAt
	if a.State.DoneAt.After(cut) {
		cut = a.State.DoneAt
	}
	for _, ev := range evs {
		if c.isOther(ev.Actor) && ev.At.After(cut) {
			a.New = append(a.New, ev)
		}
	}

	if c.Scorer != nil {
		a.Score, a.ScoreParts = c.Scorer.Score(c, a)
	}

	// Filter actions by done/mute/closed and pick bucket.
	sort.SliceStable(actions, func(i, j int) bool {
		if !actions[i].At.Equal(actions[j].At) {
			return actions[i].At.After(actions[j].At)
		}
		return actions[i].Kind < actions[j].Kind
	})
	st := a.State
	for _, r := range actions {
		if !open && r.Kind != RMention && r.Kind != RFlag {
			// On closed/merged items only mentions demand action.
			a.Info = append(a.Info, r.Text)
			continue
		}
		if !st.DoneAt.IsZero() && !r.At.After(st.DoneAt) {
			continue
		}
		if !st.MutedAt.IsZero() && !(r.breaksMute() && r.At.After(st.MutedAt)) {
			continue
		}
		a.Actions = append(a.Actions, r)
	}

	switch {
	case c.Now.Before(st.SnoozeUntil) && !slices.ContainsFunc(a.Actions, func(r Reason) bool {
		return r.breaksMute() && r.At.After(st.SeenAt)
	}):
		a.Bucket = BHidden
		a.HiddenWhy = "snoozed until " + st.SnoozeUntil.Local().Format("Jan 2 15:04")
	case len(a.Actions) > 0:
		a.Bucket = BAction
	case !st.MutedAt.IsZero():
		a.Bucket = BMuted
		a.HiddenWhy = "muted " + st.MutedAt.Local().Format("Jan 2")
	case !st.DoneAt.IsZero() && !a.LastOther.After(st.DoneAt):
		a.Bucket = BHidden
		a.HiddenWhy = "done " + st.DoneAt.Local().Format("Jan 2 15:04")
	case a.Mine && open:
		a.Bucket = BMine
	case a.Involved && (open || a.Unseen()):
		a.Bucket = BInvolved
	default:
		a.Bucket = c.Scorer.bucketFor(a.Score)
	}
	return a
}

type addFunc func(kind ReasonKind, at time.Time, url, format string, args ...any)

func (c *Context) minePR(a *Assessment, evs []model.Event, add addFunc) {
	it := a.Item
	// Reviews by others since your last activity.
	for _, ev := range evs {
		if ev.Type != model.EvReview || !c.isOther(ev.Actor) || !ev.At.After(a.MyLast) {
			continue
		}
		var verb string
		switch ev.State {
		case "APPROVED":
			verb = "approved"
		case "CHANGES_REQUESTED":
			verb = "requested changes"
		case "DISMISSED":
			continue
		default:
			verb = "reviewed"
		}
		add(RReview, ev.At, ev.URL, "%s %s", c.name(ev.Actor), verb)
	}
	// Unresolved review threads by others that you haven't commented in, newer
	// than your last push (a push may have addressed them).
	var myLastPush time.Time
	for _, ev := range evs {
		if (ev.Type == model.EvCommit || ev.Type == model.EvForcePush || ev.Type == model.EvOpened) && c.isMe(ev.Actor) {
			myLastPush = ev.At
		}
	}
	var who []string
	var at time.Time
	var url string
	n := 0
	for _, th := range it.Threads {
		if th.Resolved || len(th.Comments) == 0 {
			continue
		}
		mineInThread := slices.ContainsFunc(th.Comments, func(cm model.Comment) bool { return c.isMe(cm.Actor) })
		last := th.Last()
		if !mineInThread && c.isOther(last.Actor) && last.At.After(myLastPush) {
			n++
			who = appendUniq(who, c.name(last.Actor))
			if last.At.After(at) {
				at, url = last.At, last.URL
			}
		}
	}
	if n > 0 {
		add(RThreadReply, at, url, "%d new review thread%s from %s", n, plural(n), strings.Join(who, ", "))
	}
	unresolved := 0
	for _, th := range it.Threads {
		if !th.Resolved {
			unresolved++
		}
	}
	if unresolved > 0 {
		a.Info = append(a.Info, fmt.Sprintf("%d unresolved thread%s", unresolved, plural(unresolved)))
	}
	if !it.IsOpen() {
		return
	}
	headAt := it.UpdatedAt
	for _, ev := range evs {
		if ev.Type == model.EvCommit || ev.Type == model.EvForcePush {
			headAt = ev.At
		}
	}
	switch it.HeadCheck {
	case "FAILURE", "ERROR":
		add(RCI, headAt, it.URL+"/checks", "CI failing")
	case "PENDING", "EXPECTED":
		a.Info = append(a.Info, "CI running")
	}
	if it.Mergeable == "CONFLICTING" {
		add(RConflict, headAt, it.URL, "merge conflict")
	}
	approved := it.ReviewDecision == "APPROVED"
	if it.ReviewDecision == "" {
		approved = slices.ContainsFunc(evs, func(ev model.Event) bool {
			return ev.Type == model.EvReview && ev.State == "APPROVED" && c.isOther(ev.Actor)
		})
	}
	if approved && it.HeadCheck == "SUCCESS" && it.Mergeable == "MERGEABLE" && !it.Draft {
		at := headAt
		for _, ev := range evs {
			if ev.Type == model.EvReview && ev.State == "APPROVED" && ev.At.After(at) {
				at = ev.At
			}
		}
		add(RReadyToMerge, at, it.URL, "approved & green: ready to merge")
	}
	if it.Draft {
		a.Info = append(a.Info, "draft")
	}
	switch it.ReviewDecision {
	case "APPROVED":
		a.Info = append(a.Info, "approved")
	case "CHANGES_REQUESTED":
		a.Info = append(a.Info, "changes requested")
	}
	if len(it.ReviewRequests) > 0 {
		var rs []string
		for _, r := range it.ReviewRequests {
			if r.Login != "" {
				rs = append(rs, c.name(model.Actor{Login: r.Login}))
			} else {
				rs = append(rs, r.Team)
			}
		}
		a.Info = append(a.Info, "waiting on "+strings.Join(rs, ", "))
	}
}

func (c *Context) otherPR(a *Assessment, evs []model.Event, add addFunc) {
	me := c.Dir.Me()
	if a.DirectReview {
		at := a.Item.CreatedAt
		by := a.Item.Author
		for _, ev := range evs {
			if ev.Type == model.EvReviewReq && strings.EqualFold(ev.Target, me) {
				at, by = ev.At, ev.Actor
			}
		}
		add(RReviewRequest, at, a.Item.URL, "review requested by %s", c.name(by))
	}
	if len(a.TeamReview) > 0 {
		a.Info = append(a.Info, "team review requested: "+strings.Join(a.TeamReview, ", "))
	}
	// New commits since your last review.
	var lastReview *model.Event
	for i := range evs {
		if evs[i].Type == model.EvReview && c.isMe(evs[i].Actor) {
			lastReview = &evs[i]
		}
	}
	if lastReview == nil {
		return
	}
	n := 0
	var at time.Time
	for _, ev := range evs {
		if (ev.Type == model.EvCommit || ev.Type == model.EvForcePush) && !c.isMe(ev.Actor) && ev.At.After(lastReview.At) {
			n++
			at = ev.At
		}
	}
	if n == 0 {
		return
	}
	msg := fmt.Sprintf("%d new commit%s since your review", n, plural(n))
	if lastReview.State == "APPROVED" {
		a.Info = append(a.Info, msg+" (you approved)")
		return
	}
	add(RNewCommits, at, a.Item.URL+"/files", "%s", msg)
}

func shortPath(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) > 2 {
		return ".../" + strings.Join(parts[len(parts)-2:], "/")
	}
	return p
}

func appendUniq(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
