package triage

import (
	"strings"
	"testing"
	"time"

	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/people"
	"github.com/dnr/canute/internal/store"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func at(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }

func act(login string) model.Actor { return model.Actor{Login: login} }

func newCtx(t *testing.T, rules ...config.Rule) *Context {
	t.Helper()
	rows := map[string]store.PersonRow{
		"alice": {Login: "alice", Name: "Alice A", Member: true},
		"bob":   {Login: "bob", Name: "Bob B", Member: true},
	}
	sc, err := NewScorer(rules, config.Buckets{Area: 50, Maybe: 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Context{
		Dir:     people.New("me", rows, nil),
		MyTeams: []string{"org/myteam"},
		User:    map[model.Key]store.UserState{},
		Scorer:  sc,
		Now:     at(100),
	}
}

func pr(author string) *model.Item {
	return &model.Item{
		Key: "org/repo#1", Repo: "org/repo", Number: 1, Kind: model.KindPR, State: "OPEN",
		Author: act(author), CreatedAt: at(0), UpdatedAt: at(10), Title: "a pr",
		HeadCheck: "SUCCESS", Mergeable: "MERGEABLE",
	}
}

func hasAction(a *Assessment, kind ReasonKind) bool {
	for _, r := range a.Actions {
		if r.Kind == kind {
			return true
		}
	}
	return false
}

func texts(a *Assessment) string {
	var s []string
	for _, r := range a.Actions {
		s = append(s, r.Text)
	}
	return strings.Join(s, " | ")
}

func TestMinePRReview(t *testing.T) {
	c := newCtx(t)
	it := pr("me")
	it.Events = []model.Event{
		{Type: model.EvCommit, At: at(1), Actor: act("me")},
		{Type: model.EvReview, At: at(2), Actor: act("alice"), State: "CHANGES_REQUESTED"},
	}
	a := c.Assess(it)
	if a.Bucket != BAction || !hasAction(a, RReview) {
		t.Fatalf("want action review, got %v %q", a.Bucket, texts(a))
	}
	if !strings.Contains(texts(a), "Alice A requested changes") {
		t.Errorf("text: %q", texts(a))
	}
	// After I push, ball is back in their court.
	it.Events = append(it.Events, model.Event{Type: model.EvForcePush, At: at(3), Actor: act("me")})
	a = c.Assess(it)
	if a.Bucket != BMine {
		t.Fatalf("want mine, got %v %q", a.Bucket, texts(a))
	}
}

func TestMinePRThreads(t *testing.T) {
	c := newCtx(t)
	it := pr("me")
	it.Events = []model.Event{{Type: model.EvCommit, At: at(1), Actor: act("me")}}
	it.Threads = []model.Thread{
		{ID: "t1", Path: "a/b/c.go", Comments: []model.Comment{{At: at(2), Actor: act("alice")}}},
		{ID: "t2", Path: "a/b/d.go", Comments: []model.Comment{{At: at(2), Actor: act("bob")}, {At: at(3), Actor: act("me")}}},
		{ID: "t3", Path: "a/b/e.go", Resolved: true, Comments: []model.Comment{{At: at(2), Actor: act("bob")}}},
	}
	a := c.Assess(it)
	if !strings.Contains(texts(a), "1 new review thread from Alice A") {
		t.Fatalf("got %q", texts(a))
	}
	// Reply in a thread I participated in.
	it.Threads[1].Comments = append(it.Threads[1].Comments, model.Comment{At: at(4), Actor: act("bob")})
	a = c.Assess(it)
	if !strings.Contains(texts(a), "Bob B replied on .../b/d.go") {
		t.Fatalf("got %q", texts(a))
	}
}

func TestMinePRStates(t *testing.T) {
	c := newCtx(t)
	it := pr("me")
	it.ReviewDecision = "APPROVED"
	a := c.Assess(it)
	if !hasAction(a, RReadyToMerge) {
		t.Fatalf("want ready, got %q", texts(a))
	}
	it.HeadCheck = "FAILURE"
	a = c.Assess(it)
	if !hasAction(a, RCI) || hasAction(a, RReadyToMerge) {
		t.Fatalf("got %q", texts(a))
	}
	it.HeadCheck, it.Mergeable = "SUCCESS", "CONFLICTING"
	a = c.Assess(it)
	if !hasAction(a, RConflict) {
		t.Fatalf("got %q", texts(a))
	}
}

func TestBotsIgnored(t *testing.T) {
	c := newCtx(t)
	it := pr("me")
	it.Events = []model.Event{
		{Type: model.EvComment, At: at(2), Actor: model.Actor{Login: "codecov", Bot: true}, Body: "coverage"},
	}
	a := c.Assess(it)
	if a.Bucket != BMine {
		t.Fatalf("got %v %q", a.Bucket, texts(a))
	}
}

func TestReviewRequest(t *testing.T) {
	c := newCtx(t)
	it := pr("alice")
	it.ReviewRequests = []model.Reviewer{{Login: "me"}}
	it.Events = []model.Event{{Type: model.EvReviewReq, At: at(1), Actor: act("alice"), Target: "me"}}
	a := c.Assess(it)
	if !hasAction(a, RReviewRequest) {
		t.Fatalf("got %q", texts(a))
	}
	// Team request is neither involvement nor action (rules may score it).
	it.ReviewRequests = []model.Reviewer{{Team: "org/myteam"}}
	a = c.Assess(it)
	if a.Bucket != BLow || len(a.TeamReview) != 1 {
		t.Fatalf("got %v %v", a.Bucket, a.TeamReview)
	}
}

func TestPushesAfterMyReview(t *testing.T) {
	c := newCtx(t)
	it := pr("alice")
	it.Events = []model.Event{
		{Type: model.EvReview, At: at(1), Actor: act("me"), State: "COMMENTED"},
		{Type: model.EvForcePush, At: at(2), Actor: act("alice")},
	}
	a := c.Assess(it)
	if !hasAction(a, RNewCommits) {
		t.Fatalf("got %q", texts(a))
	}
	it.Events[0].State = "APPROVED"
	a = c.Assess(it)
	if hasAction(a, RNewCommits) {
		t.Fatalf("approved: got %q", texts(a))
	}
}

func TestMention(t *testing.T) {
	c := newCtx(t)
	it := pr("alice")
	it.Events = []model.Event{
		{Type: model.EvComment, At: at(1), Actor: act("bob"), Body: "cc @me what do you think"},
		{Type: model.EvComment, At: at(2), Actor: act("bob"), Body: "> @me quoted\nnot a mention"},
		{Type: model.EvComment, At: at(3), Actor: act("bob"), Body: "@meh is someone else, @me-too also"},
	}
	a := c.Assess(it)
	if n := len(a.Actions); n != 1 || !hasAction(a, RMention) {
		t.Fatalf("got %q", texts(a))
	}
	// Team mention.
	it.Events = []model.Event{{Type: model.EvComment, At: at(1), Actor: act("bob"), Body: "@org/myteam ptal"}}
	if a = c.Assess(it); !hasAction(a, RMention) {
		t.Fatalf("team: got %q", texts(a))
	}
	// I replied after the mention: no action.
	it.Events = append(it.Events, model.Event{Type: model.EvComment, At: at(2), Actor: act("me"), Body: "ok"})
	if a = c.Assess(it); len(a.Actions) != 0 {
		t.Fatalf("replied: got %q", texts(a))
	}
}

func TestMuteDoneSnooze(t *testing.T) {
	c := newCtx(t)
	it := pr("alice")
	it.Events = []model.Event{
		{Type: model.EvComment, At: at(1), Actor: act("bob"), Body: "hello"},
		{Type: model.EvComment, At: at(5), Actor: act("bob"), Body: "@me look"},
	}
	// Muted before the mention: mention breaks through.
	c.User[it.Key] = store.UserState{MutedAt: at(3)}
	if a := c.Assess(it); a.Bucket != BAction {
		t.Fatalf("got %v", a.Bucket)
	}
	// Muted after: stays muted.
	c.User[it.Key] = store.UserState{MutedAt: at(6)}
	if a := c.Assess(it); a.Bucket != BMuted {
		t.Fatalf("got %v", a.Bucket)
	}
	// Done after all activity: hidden; new activity un-hides.
	c.User[it.Key] = store.UserState{DoneAt: at(6)}
	if a := c.Assess(it); a.Bucket != BHidden {
		t.Fatalf("got %v", a.Bucket)
	}
	it.Events = append(it.Events, model.Event{Type: model.EvComment, At: at(7), Actor: act("bob"), Body: "more"})
	if a := c.Assess(it); a.Bucket == BHidden || len(a.New) != 1 {
		t.Fatalf("got %v new=%d", a.Bucket, len(a.New))
	}
	// Snoozed.
	c.User[it.Key] = store.UserState{SnoozeUntil: at(200), SeenAt: at(8)}
	if a := c.Assess(it); a.Bucket != BHidden {
		t.Fatalf("got %v", a.Bucket)
	}
}

func TestScoring(t *testing.T) {
	c := newCtx(t,
		config.Rule{Name: "area", When: `AnyFile("svc/match/")`, Score: `40 + 40 * FileFrac("svc/match/")`},
		config.Rule{Name: "bot", When: `AuthorClass == "bot"`, Score: int64(-40)},
		config.Rule{Name: "words", When: `TextHas("\\bqueue")`, Score: 10.0},
	)
	it := pr("alice")
	it.Files = []model.File{{Path: "svc/match/a.go"}, {Path: "svc/other/b.go"}}
	it.Title = "fix task queue thing"
	a := c.Assess(it)
	if a.Score != 70 || a.Bucket != BArea {
		t.Fatalf("score %v bucket %v parts %+v", a.Score, a.Bucket, a.ScoreParts)
	}
	it.Author = model.Actor{Login: "dependabot", Bot: true}
	it.Files = it.Files[1:]
	it.Title = "bump"
	a = c.Assess(it)
	if a.Score != -40 || a.Bucket != BLow {
		t.Fatalf("score %v bucket %v", a.Score, a.Bucket)
	}
}

func TestGlob(t *testing.T) {
	for _, tc := range []struct {
		pat, path string
		want      bool
	}{
		{"service/matching/", "service/matching/a/b.go", true},
		{"service/matching/", "service/matchingx/a.go", false},
		{"**/go.mod", "a/b/go.mod", true},
		{"go.mod", "a/go.mod", false},
		{"common/persistence/sql/sqlplugin/*task*", "common/persistence/sql/sqlplugin/task_queues.go", true},
	} {
		if got := globMatch(tc.pat, tc.path); got != tc.want {
			t.Errorf("%s %s: got %v", tc.pat, tc.path, got)
		}
	}
}
