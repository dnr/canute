// Package render produces text representations of items, shared by the CLI
// and TUI.
package render

import (
	"fmt"
	"strings"
	"time"

	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/triage"
)

// Ago formats a compact relative time.
func Ago(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	}
}

// ShortRef renders "#123" for the main repo or "repo#123" otherwise.
func ShortRef(it *model.Item, mainRepo string) string {
	if it.Repo == mainRepo {
		return fmt.Sprintf("#%d", it.Number)
	}
	_, name, _ := strings.Cut(it.Repo, "/")
	return fmt.Sprintf("%s#%d", name, it.Number)
}

func KindGlyph(it *model.Item) string {
	switch {
	case it.Kind == model.KindIssue && it.IsOpen():
		return "○"
	case it.Kind == model.KindIssue:
		return "●"
	case it.State == "MERGED":
		return "⇥"
	case it.State == "CLOSED":
		return "✗"
	case it.Draft:
		return "◌"
	default:
		return "↑"
	}
}

func PlainLine(tc *triage.Context, x *triage.Assessment) string {
	it := x.Item
	author := tc.Dir.Lookup(it.Author).Plain()
	newStr := ""
	if n := len(x.New); n > 0 {
		newStr = fmt.Sprintf(" +%d", n)
	}
	extra := ""
	if len(x.Info) > 0 {
		extra = "  [" + strings.Join(x.Info, "; ") + "]"
	}
	score := ""
	if x.Bucket >= triage.BArea && x.Bucket <= triage.BLow {
		score = fmt.Sprintf(" s=%.0f", x.Score)
	}
	return fmt.Sprintf("  %s %-22s %-70s %s %s%s%s%s",
		KindGlyph(it), it.Repo+"#"+fmt.Sprint(it.Number), Trunc(it.Title, 70), author,
		Ago(tc.Now, x.SortTime()), newStr, score, extra)
}

func Trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// PlainDetail renders a full plain-text view of an item.
func PlainDetail(tc *triage.Context, x *triage.Assessment) string {
	it := x.Item
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s  %s\n", KindGlyph(it), it.Key, it.Title)
	fmt.Fprintf(&b, "%s\n", it.URL)
	fmt.Fprintf(&b, "state %s  author %s  bucket %s  score %.0f\n", it.State, tc.Dir.Lookup(it.Author).Plain(), x.Bucket, x.Score)
	if x.HiddenWhy != "" {
		fmt.Fprintf(&b, "hidden: %s\n", x.HiddenWhy)
	}
	if len(x.Involvement) > 0 {
		fmt.Fprintf(&b, "involvement: %s\n", strings.Join(x.Involvement, ", "))
	}
	for _, r := range x.Actions {
		fmt.Fprintf(&b, "! %s (%s)\n", r.Text, Ago(tc.Now, r.At))
	}
	for _, i := range x.Info {
		fmt.Fprintf(&b, "- %s\n", i)
	}
	for _, p := range x.ScoreParts {
		fmt.Fprintf(&b, "  score %+.0f %s %s\n", p.Delta, p.Rule, p.Err)
	}
	if it.Kind == model.KindPR {
		fmt.Fprintf(&b, "files (%d, +%d -%d):\n", it.ChangedFiles, it.Additions, it.Deletions)
		for i, f := range it.Files {
			if i >= 15 {
				fmt.Fprintf(&b, "  ... %d more\n", len(it.Files)-i)
				break
			}
			fmt.Fprintf(&b, "  %s\n", f.Path)
		}
	}
	fmt.Fprintf(&b, "\nnew since seen (%d):\n", len(x.New))
	for _, ev := range x.New {
		fmt.Fprintf(&b, "  %s %s %s\n", Ago(tc.Now, ev.At), tc.Dir.Lookup(ev.Actor).Plain(), EventSummary(ev))
	}
	return b.String()
}

// EventSummary is a one-line description of an event.
func EventSummary(ev model.Event) string {
	first := func(s string) string {
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[:i]
		}
		return Trunc(s, 80)
	}
	switch ev.Type {
	case model.EvOpened:
		return "opened"
	case model.EvComment:
		return "commented: " + first(ev.Body)
	case model.EvThreadComment:
		return "on " + ev.Path + ": " + first(ev.Body)
	case model.EvReview:
		s := strings.ToLower(strings.ReplaceAll(ev.State, "_", " "))
		if ev.Body != "" {
			s += ": " + first(ev.Body)
		}
		return s
	case model.EvCommit:
		return "pushed " + shortOID(ev.Target) + " " + first(ev.Title)
	case model.EvForcePush:
		return "force-pushed " + shortOID(ev.Target)
	case model.EvReviewReq:
		return "requested review from " + ev.Target
	case model.EvReviewReqRm:
		return "removed review request for " + ev.Target
	case model.EvAssigned:
		return "assigned " + ev.Target
	case model.EvCrossRef:
		return "referenced from " + ev.Target + " " + first(ev.Title)
	default:
		return string(ev.Type)
	}
}

func shortOID(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
