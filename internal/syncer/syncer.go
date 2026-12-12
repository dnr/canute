// Package syncer pulls data from GitHub into the store.
package syncer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/gh"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/store"
)

type Syncer struct {
	Cfg   *config.Config
	GH    *gh.Client
	Store *store.Store
	// Log receives progress messages (may be nil).
	Log func(format string, args ...any)
}

type Result struct {
	Fetched  int
	Duration time.Duration
	Rate     *gh.RateInfo
	Warnings []string
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

const hydrateBatch = 8

// Me returns (and caches) the viewer login.
func (s *Syncer) Me(ctx context.Context) (string, error) {
	if s.Cfg.Me != "" {
		return s.Cfg.Me, nil
	}
	if me, err := s.Store.GetKV("me"); err != nil || me != "" {
		return me, err
	}
	login, _, err := s.GH.Viewer(ctx)
	if err != nil {
		return "", err
	}
	return login, s.Store.SetKV("me", login)
}

// MyTeams returns the cached list of your teams.
func (s *Syncer) MyTeams() []string {
	v, _ := s.Store.GetKV("my_teams")
	var out []string
	_ = json.Unmarshal([]byte(v), &out)
	return out
}

func (s *Syncer) Searches() []string {
	if len(s.Cfg.Sync.Searches) > 0 {
		return s.Cfg.Sync.Searches
	}
	pfx := ""
	if s.Cfg.Org != "" {
		pfx = "org:" + s.Cfg.Org + " "
	}
	return []string{pfx + "involves:@me", pfx + "user-review-requested:@me", pfx + "assignee:@me is:open"}
}

// Sync does one full sync pass.
func (s *Syncer) Sync(ctx context.Context) (*Result, error) {
	start := time.Now()
	res := &Result{}
	me, err := s.Me(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting viewer: %w", err)
	}
	if err := s.syncPeople(ctx, me); err != nil {
		res.Warnings = append(res.Warnings, "people: "+err.Error())
	}

	known, err := s.Store.ItemUpdatedAt()
	if err != nil {
		return nil, err
	}
	want := map[model.Key]bool{}
	consider := func(u gh.Updated) {
		if t, ok := known[u.Key]; !ok || u.UpdatedAt.After(t) {
			want[u.Key] = true
		}
	}

	backfill := start.Add(-time.Duration(s.Cfg.Sync.BackfillDays) * 24 * time.Hour)

	// Polled repos.
	for _, r := range s.Cfg.Repos {
		if !r.Poll {
			continue
		}
		for _, kind := range []model.Kind{model.KindPR, model.KindIssue} {
			ck := fmt.Sprintf("poll:%s:%s", r.Name, kind)
			since, err := s.Store.GetTime(ck)
			if err != nil {
				return nil, err
			}
			if since.IsZero() {
				since = backfill
			}
			s.logf("listing %s %ss since %s", r.Name, kind, since.Local().Format(time.DateTime))
			ups, err := s.GH.ListUpdated(ctx, r.Name, kind, since.Add(-2*time.Minute))
			if err != nil {
				return nil, fmt.Errorf("listing %s: %w", r.Name, err)
			}
			for _, u := range ups {
				consider(u)
				_ = s.Store.AddSource(u.Key, "poll", "", u.UpdatedAt)
			}
			if err := s.Store.SetTime(ck, start); err != nil {
				return nil, err
			}
		}
	}

	// Searches.
	ssince, err := s.Store.GetTime("search")
	if err != nil {
		return nil, err
	}
	if ssince.IsZero() {
		ssince = backfill
	}
	for _, q := range s.Searches() {
		full := q + " updated:>=" + ssince.Add(-10*time.Minute).UTC().Format("2006-01-02T15:04:05Z")
		s.logf("search: %s", full)
		ups, err := s.GH.Search(ctx, full)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("search %q: %v", q, err))
			continue
		}
		src := searchSource(q)
		for _, u := range ups {
			consider(u)
			_ = s.Store.AddSource(u.Key, src, q, u.UpdatedAt)
		}
	}
	if err := s.Store.SetTime("search", start); err != nil {
		return nil, err
	}

	// Notifications.
	if *s.Cfg.Sync.Notifications {
		if err := s.syncNotifs(ctx, backfill, consider); err != nil {
			res.Warnings = append(res.Warnings, "notifications: "+err.Error())
		}
	}

	// Always refresh your own open PRs: CI and mergeability changes don't bump
	// updatedAt.
	if items, err := s.Store.Items(backfill.Add(-365 * 24 * time.Hour)); err == nil {
		for _, it := range items {
			if it.Kind == model.KindPR && it.IsOpen() && strings.EqualFold(it.Author.Login, me) {
				want[it.Key] = true
			}
		}
	}

	keys := make([]model.Key, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i += hydrateBatch {
		batch := keys[i:min(i+hydrateBatch, len(keys))]
		s.logf("fetching %d-%d of %d", i+1, i+len(batch), len(keys))
		items, rate, err := s.GH.FetchItems(ctx, batch)
		if err != nil {
			return res, fmt.Errorf("fetching items: %w", err)
		}
		res.Rate = rate
		now := time.Now()
		for _, it := range items {
			if err := s.Store.PutItem(it, now); err != nil {
				return res, err
			}
			res.Fetched++
		}
	}
	res.Duration = time.Since(start)
	return res, nil
}

// searchSource names the source for a search query. "involves" means the
// results are things you're personally involved in.
func searchSource(q string) string {
	for _, f := range strings.Fields(q) {
		k, v, ok := strings.Cut(f, ":")
		if !ok || v != "@me" {
			continue
		}
		switch k {
		case "involves", "mentions", "assignee", "author", "commenter":
			return "involves"
		case "review-requested", "user-review-requested":
			return "review-requested"
		}
	}
	return "search"
}

func (s *Syncer) syncNotifs(ctx context.Context, backfill time.Time, consider func(gh.Updated)) error {
	since, err := s.Store.GetTime("notifs")
	if err != nil {
		return err
	}
	if since.IsZero() {
		since = backfill
	}
	lm, _ := s.Store.GetKV("notifs_lm")
	start := time.Now()
	s.logf("notifications since %s", since.Local().Format(time.DateTime))
	ns, newLM, err := s.GH.Notifications(ctx, since.Add(-time.Minute), lm)
	if err == gh.ErrNotModified {
		return nil
	} else if err != nil {
		return err
	}
	for _, n := range ns {
		if n.Key == "" {
			continue
		}
		if err := s.Store.PutNotif(store.Notif{ThreadID: n.ThreadID, Key: n.Key, Reason: n.Reason, Unread: n.Unread, UpdatedAt: n.UpdatedAt}); err != nil {
			return err
		}
		consider(gh.Updated{Key: n.Key, UpdatedAt: n.UpdatedAt})
	}
	_ = s.Store.SetKV("notifs_lm", newLM)
	return s.Store.SetTime("notifs", start)
}

func (s *Syncer) syncPeople(ctx context.Context, me string) error {
	if s.Cfg.Org == "" {
		return nil
	}
	last, err := s.Store.GetTime("people")
	if err != nil {
		return err
	}
	if time.Since(last) < 24*time.Hour {
		return nil
	}
	s.logf("loading %s members", s.Cfg.Org)
	members, err := s.GH.OrgMembers(ctx, s.Cfg.Org)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return fmt.Errorf("no members found for org %s", s.Cfg.Org)
	}
	if err := s.Store.ClearMembers(); err != nil {
		return err
	}
	now := time.Now()
	for _, m := range members {
		if err := s.Store.PutPerson(store.PersonRow{Login: m.Login, Name: m.Name, Member: true, FetchedAt: now}); err != nil {
			return err
		}
	}
	teams, err := s.GH.UserTeams(ctx, s.Cfg.Org, me)
	if err != nil {
		return err
	}
	tb, _ := json.Marshal(teams)
	if err := s.Store.SetKV("my_teams", string(tb)); err != nil {
		return err
	}
	return s.Store.SetTime("people", now)
}

// FillNames looks up names for non-member logins we've seen but don't know.
func (s *Syncer) FillNames(ctx context.Context, logins []string) error {
	rows, err := s.Store.People()
	if err != nil {
		return err
	}
	var need []string
	for _, l := range logins {
		if _, ok := rows[l]; !ok && l != "" && l != "ghost" {
			need = append(need, l)
		}
	}
	if len(need) == 0 {
		return nil
	}
	names, err := s.GH.UserNames(ctx, need)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, l := range need {
		if err := s.Store.PutPerson(store.PersonRow{Login: l, Name: names[l], FetchedAt: now}); err != nil {
			return err
		}
	}
	return nil
}
