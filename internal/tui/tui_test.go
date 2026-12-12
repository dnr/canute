package tui

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/store"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func setup(t *testing.T) *Model {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{Me: "me", Org: "org", StateDir: dir, Path: filepath.Join(dir, "config.toml"),
		Repos:  []config.Repo{{Name: "org/repo", Poll: true}},
		Rules:  []config.Rule{{Name: "area", When: `AnyFile("svc/")`, Score: int64(60)}},
		Notify: config.Notify{Command: []string{}}}
	cfg.ApplyDefaults()
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now()
	_ = st.PutPerson(store.PersonRow{Login: "alice", Name: "Alice Insider", Member: true, FetchedAt: now})
	_ = st.PutPerson(store.PersonRow{Login: "zed", Name: "Zed Outside", FetchedAt: now})
	items := []*model.Item{
		{Key: "org/repo#1", Repo: "org/repo", Number: 1, Kind: model.KindPR, State: "OPEN", Title: "my pr needing action",
			Author: model.Actor{Login: "me"}, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-time.Hour),
			HeadCheck: "SUCCESS", Mergeable: "MERGEABLE",
			Events: []model.Event{{Type: model.EvReview, At: now.Add(-time.Hour), Actor: model.Actor{Login: "alice"}, State: "CHANGES_REQUESTED", Body: "please fix @me"}}},
		{Key: "org/repo#2", Repo: "org/repo", Number: 2, Kind: model.KindPR, State: "OPEN", Title: "outsider pr in area",
			Author: model.Actor{Login: "zed"}, CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour),
			Files: []model.File{{Path: "svc/a.go"}}, Body: "## What changed?\nstuff\n\n## Why?\n<!-- comment -->\n"},
		{Key: "org/repo#3", Repo: "org/repo", Number: 3, Kind: model.KindIssue, State: "OPEN", Title: "boring issue",
			Author: model.Actor{Login: "alice"}, CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now.Add(-3 * time.Hour)},
	}
	for _, it := range items {
		if err := st.PutItem(it, now); err != nil {
			t.Fatal(err)
		}
	}
	m := New(context.Background(), app.New(cfg, st, nil))
	m.NoSync = true
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	run(m, m.Init())
	return m
}

func run(m *Model, c tea.Cmd) {
	if c == nil {
		return
	}
	switch msg := c().(type) {
	case tea.BatchMsg:
		for _, cc := range msg {
			run(m, cc)
		}
	case nil:
	default:
		if IsInternalMsg(msg) {
			_, next := m.Update(msg)
			run(m, next)
		}
	}
}

func key(m *Model, k string) {
	var msg tea.KeyMsg
	switch k {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "backspace":
		msg = tea.KeyMsg{Type: tea.KeyBackspace}
	case "ctrl+u":
		msg = tea.KeyMsg{Type: tea.KeyCtrlU}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
	_, c := m.Update(msg)
	run(m, c)
}

func view(m *Model) string { return ansiRE.ReplaceAllString(m.View(), "") }

func TestListAndDetail(t *testing.T) {
	m := setup(t)
	v := view(m)
	for _, want := range []string{"── action (1)", "my pr needing action", "Alice Insider requested changes",
		"── area (1)", "⊕Zed Outside", "(z to expand)"} {
		if !strings.Contains(v, want) {
			t.Errorf("list missing %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "boring issue") {
		t.Errorf("low bucket should be collapsed:\n%s", v)
	}
	// Open detail of the first item.
	key(m, "enter")
	v = view(m)
	for _, want := range []string{"org/repo#1", "! Alice Insider requested changes", "new (1)", "please fix @me"} {
		if !strings.Contains(v, want) {
			t.Errorf("detail missing %q:\n%s", want, v)
		}
	}
	// Leaving marks seen; the action remains (ball still in my court).
	key(m, "q")
	us, _ := m.App.Store.UserStates()
	if us["org/repo#1"].SeenAt.IsZero() {
		t.Error("expected seen")
	}
	if v = view(m); !strings.Contains(v, "── action (1)") {
		t.Errorf("action should remain:\n%s", v)
	}
}

func TestDoneAndMute(t *testing.T) {
	m := setup(t)
	key(m, "d") // done on first item (action)
	if v := view(m); strings.Contains(v, "my pr needing action") {
		t.Errorf("done item should be hidden:\n%s", v)
	}
	key(m, "a") // all
	key(m, "a") // muted/done
	if v := view(m); !strings.Contains(v, "my pr needing action") {
		t.Errorf("done item should show in muted/done view:\n%s", v)
	}
	key(m, "U") // clear
	key(m, "a") // back to inbox
	if v := view(m); !strings.Contains(v, "── action (1)") {
		t.Errorf("cleared item should be back:\n%s", v)
	}
}

func TestMarkdownCleanup(t *testing.T) {
	got := cleanMarkdown("## What changed?\nstuff\n\n## Why?\n<!-- tmpl -->\n\n## How tested?\n- [ ] built\n- [x] unit tests\n", nil)
	if strings.Contains(got, "Why?") || strings.Contains(got, "built") || !strings.Contains(got, "unit tests") {
		t.Errorf("got %q", got)
	}
}

func TestFlagPromoteUndoBulk(t *testing.T) {
	m := setup(t)
	// Move to the area item (#2) and flag it: it moves to action.
	key(m, "j")
	if x := m.current(); x == nil || x.Item.Number != 2 {
		t.Fatalf("cursor on %v", x)
	}
	key(m, "f")
	if v := view(m); !strings.Contains(v, "── action (2)") || !strings.Contains(v, "flagged by you") {
		t.Fatalf("flag:\n%s", v)
	}
	key(m, "u")
	if v := view(m); !strings.Contains(v, "── action (1)") {
		t.Fatalf("undo flag:\n%s", v)
	}
	// Promote to involved.
	x := m.current()
	if x == nil || x.Item.Number != 2 {
		t.Fatalf("cursor after undo on %v", x)
	}
	key(m, "i")
	if v := view(m); !strings.Contains(v, "── involved (1)") {
		t.Fatalf("promote:\n%s", v)
	}
	// Persisted.
	us, _ := m.App.Store.GetUserState("org/repo#2")
	if us.InvolvedAt.IsZero() {
		t.Error("promote not persisted")
	}
	// Bulk done the low bucket (collapsed): needs two presses.
	key(m, "G")
	key(m, "z")
	key(m, "G")
	key(m, "D")
	if v := view(m); !strings.Contains(v, "press D again") {
		t.Fatalf("confirm:\n%s", v)
	}
	key(m, "D")
	if v := view(m); strings.Contains(v, "boring issue") {
		t.Fatalf("bulk done:\n%s", v)
	}
}

func TestOpenKeys(t *testing.T) {
	m := setup(t)
	key(m, "o")
	if m.mode != modeDetail {
		t.Fatal("o should open detail")
	}
}

func TestNavigationStable(t *testing.T) {
	m := setup(t)
	key(m, "j") // #2, unseen, in area
	before := view(m)
	key(m, "o")
	key(m, "q")
	if x := m.current(); x == nil || x.Item.Number != 2 {
		t.Fatalf("cursor moved to %v", x)
	}
	after := view(m)
	// Only the new-activity markers should differ.
	strip := func(s string) string {
		return regexp.MustCompile(`•|\+\d+`).ReplaceAllStringFunc(s, func(m string) string {
			return strings.Repeat(" ", len([]rune(m)))
		})
	}
	if strip(before) != strip(after) {
		t.Errorf("view changed:\n%s\n---\n%s", before, after)
	}
}

func TestWheelBurst(t *testing.T) {
	m := setup(t)
	key(m, "z") // expand low so there are 3 items
	key(m, "down")
	key(m, "down") // same burst: ignored
	key(m, "down")
	if x := m.current(); x == nil || x.Item.Number != 2 {
		t.Fatalf("after wheel burst cursor on %v", x)
	}
	key(m, "j")
	if x := m.current(); x == nil || x.Item.Number != 3 {
		t.Fatalf("after j cursor on %v", x)
	}
}

func TestAliasPrompt(t *testing.T) {
	m := setup(t)
	key(m, "j") // zed's PR
	key(m, "A")
	if v := view(m); !strings.Contains(v, "display name for @zed") {
		t.Fatalf("no prompt:\n%s", v)
	}
	key(m, "ctrl+u")
	for _, r := range "Zed Z" {
		key(m, string(r))
	}
	key(m, "enter")
	if v := view(m); !strings.Contains(v, "⊕Zed Z (@zed)") {
		t.Fatalf("alias not shown:\n%s", v)
	}
	data, err := os.ReadFile(filepath.Join(m.App.Cfg.StateDir, "people.toml"))
	if err != nil || !strings.Contains(string(data), `name = "Zed Z"`) {
		t.Fatalf("people.toml: %v\n%s", err, data)
	}
	// Loads back.
	cfg, err := config.Load(m.App.Cfg.Path)
	if err != nil || cfg.People["zed"].Name != "Zed Z" {
		t.Fatalf("reload: %v %+v", err, cfg.People)
	}
}

func TestDetailUGoesBack(t *testing.T) {
	m := setup(t)
	key(m, "o")
	key(m, "u")
	if m.mode != modeList {
		t.Fatal("u in detail should go back to list")
	}
}
