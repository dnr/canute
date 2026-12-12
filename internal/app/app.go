// Package app wires config, store, GitHub client, syncer and triage together.
// Frontends (CLI, TUI) use this.
package app

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/gh"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/people"
	"github.com/dnr/canute/internal/store"
	"github.com/dnr/canute/internal/syncer"
	"github.com/dnr/canute/internal/triage"
)

type App struct {
	Cfg    *config.Config
	Store  *store.Store
	GH     *gh.Client
	Syncer *syncer.Syncer
}

func Open(cfgPath string) (*App, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return nil, err
	}
	tok, err := gh.Token()
	if err != nil {
		st.Close()
		return nil, err
	}
	client := gh.New(tok)
	a := &App{Cfg: cfg, Store: st, GH: client}
	a.Syncer = &syncer.Syncer{Cfg: cfg, GH: client, Store: st}
	return a, nil
}

// New builds an App from parts (for tests). client may be nil if nothing
// will talk to GitHub.
func New(cfg *config.Config, st *store.Store, client *gh.Client) *App {
	a := &App{Cfg: cfg, Store: st, GH: client}
	a.Syncer = &syncer.Syncer{Cfg: cfg, GH: client, Store: st}
	return a
}

func (a *App) Close() { a.Store.Close() }

// Sync runs a sync pass and fills in names for newly seen people.
func (a *App) Sync(ctx context.Context) (*syncer.Result, error) {
	res, err := a.Syncer.Sync(ctx)
	if err != nil {
		return res, err
	}
	if items, err := a.Store.Items(time.Now().Add(-a.window())); err == nil {
		seen := map[string]bool{}
		var logins []string
		for _, it := range items {
			for _, ev := range it.AllEvents() {
				if l := ev.Actor.Login; l != "" && !seen[l] && !ev.Actor.Bot {
					seen[l] = true
					logins = append(logins, l)
				}
			}
		}
		if err := a.Syncer.FillNames(ctx, logins); err != nil {
			res.Warnings = append(res.Warnings, "names: "+err.Error())
		}
	}
	return res, nil
}

func (a *App) window() time.Duration {
	return time.Duration(a.Cfg.Sync.BackfillDays*3) * 24 * time.Hour
}

// Context builds a triage context from current state.
func (a *App) Context(ctx context.Context) (*triage.Context, error) {
	me, err := a.Syncer.Me(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.Store.People()
	if err != nil {
		return nil, err
	}
	srcs, err := a.Store.Sources()
	if err != nil {
		return nil, err
	}
	notifs, err := a.Store.Notifs()
	if err != nil {
		return nil, err
	}
	us, err := a.Store.UserStates()
	if err != nil {
		return nil, err
	}
	fam, err := a.Store.Familiarity()
	if err != nil {
		return nil, err
	}
	scorer, err := triage.NewScorer(a.Cfg.Rules, a.Cfg.Buckets, fam)
	if err != nil {
		return nil, err
	}
	return &triage.Context{
		Dir:     people.New(me, rows, a.Cfg.People),
		MyTeams: a.myTeams(),
		Sources: srcs,
		Notifs:  notifs,
		User:    us,
		Scorer:  scorer,
		Now:     time.Now(),
	}, nil
}

func (a *App) myTeams() []string {
	if len(a.Cfg.Teams) > 0 {
		return a.Cfg.Teams
	}
	return a.Syncer.MyTeams()
}

// AssessAll assesses every item in the window, sorted by bucket then time.
func (a *App) AssessAll(ctx context.Context) ([]*triage.Assessment, *triage.Context, error) {
	tc, err := a.Context(ctx)
	if err != nil {
		return nil, nil, err
	}
	items, err := a.Store.Items(time.Now().Add(-a.window()))
	if err != nil {
		return nil, nil, err
	}
	out := make([]*triage.Assessment, 0, len(items))
	for _, it := range items {
		if !a.tracked(it) {
			continue
		}
		out = append(out, tc.Assess(it))
	}
	SortAssessments(out)
	return out, tc, nil
}

// tracked filters out items outside the configured org (if set), unless they
// are directly involved.
func (a *App) tracked(it *model.Item) bool {
	if a.Cfg.Org == "" {
		return true
	}
	return strings.HasPrefix(it.Repo, a.Cfg.Org+"/") || a.Cfg.Repo(it.Repo) != nil
}

func SortAssessments(as []*triage.Assessment) {
	sort.SliceStable(as, func(i, j int) bool {
		x, y := as[i], as[j]
		if x.Bucket != y.Bucket {
			return x.Bucket < y.Bucket
		}
		switch x.Bucket {
		case triage.BArea, triage.BMaybe, triage.BLow:
			if x.Unseen() != y.Unseen() {
				return x.Unseen()
			}
		}
		return x.SortTime().After(y.SortTime())
	})
}

// UpdateState applies f to an item's user state and logs the action.
func (a *App) UpdateState(key model.Key, action string, f func(*store.UserState)) error {
	us, err := a.Store.UserStates()
	if err != nil {
		return err
	}
	s := us[key]
	f(&s)
	if err := a.Store.PutUserState(key, s); err != nil {
		return err
	}
	return a.Store.LogAction(key, action, time.Now())
}

// WriteBack mirrors done/mute to GitHub notification threads, if enabled.
func (a *App) WriteBack(ctx context.Context, key model.Key, mute bool) error {
	if !a.Cfg.Sync.WriteBack {
		return nil
	}
	notifs, err := a.Store.Notifs()
	if err != nil {
		return err
	}
	for _, n := range notifs[key] {
		if mute {
			if err := a.GH.IgnoreThread(ctx, n.ThreadID); err != nil {
				return err
			}
		}
		if err := a.GH.MarkThreadDone(ctx, n.ThreadID); err != nil {
			return err
		}
	}
	return nil
}

// Notify runs the configured notification command.
func (a *App) Notify(title, body string) error {
	if len(a.Cfg.Notify.Command) == 0 {
		return nil
	}
	args := append(append([]string{}, a.Cfg.Notify.Command[1:]...), title, body)
	if err := exec.Command(a.Cfg.Notify.Command[0], args...).Run(); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}

// ResolveKey accepts "owner/repo#N", "repo#N" (matched against configured
// repos), "#N"/"N" (first configured repo), or a GitHub URL.
func (a *App) ResolveKey(s string) (model.Key, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "https://github.com/") {
		parts := strings.Split(strings.TrimPrefix(s, "https://github.com/"), "/")
		if len(parts) >= 4 && (parts[2] == "pull" || parts[2] == "issues") {
			return model.Key(parts[0] + "/" + parts[1] + "#" + parts[3]), nil
		}
		return "", fmt.Errorf("unrecognized url %q", s)
	}
	repo, num, _ := strings.Cut(s, "#")
	if num == "" {
		repo, num = "", repo
	}
	if strings.Contains(repo, "/") {
		return model.Key(repo + "#" + num), nil
	}
	for _, r := range a.Cfg.Repos {
		if repo == "" || strings.HasSuffix(r.Name, "/"+repo) {
			return model.Key(r.Name + "#" + num), nil
		}
	}
	return "", fmt.Errorf("can't resolve %q", s)
}
