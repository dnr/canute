package tui

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/people"
	"github.com/dnr/canute/internal/render"
	"github.com/dnr/canute/internal/triage"
)

var (
	dim          = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	errStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	title        = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
	actionStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("209")).Bold(true)
	infoStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("179"))
	headerStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("75")).Bold(true)
	unseenStyle  = lipgloss.NewStyle().Bold(true)
	newStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	insiderStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
	outsideStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("213"))
	botStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	meStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("80")).Bold(true)
	sectionStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("75")).Bold(true).Underline(true)
)

var bucketColor = map[triage.Bucket]string{
	triage.BAction: "209", triage.BMine: "80", triage.BInvolved: "141",
	triage.BArea: "114", triage.BMaybe: "179", triage.BLow: "244", triage.BMuted: "240", triage.BHidden: "240",
}

// selBG is the selected row's background (xterm-256 color 237).
const selBG = "\x1b[48;5;237m"

// withBackground paints bg behind an already-styled line, across the full
// width. Styled segments end with a reset, which would clear the
// background, so it's re-applied after each one. With no color output (e.g.
// tests), the line is returned unchanged.
func withBackground(line string, width int, bg string) string {
	if lipgloss.ColorProfile() == termenv.Ascii {
		return line
	}
	line = strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+bg)
	line = strings.ReplaceAll(line, "\x1b[m", "\x1b[m"+bg)
	pad := max(0, width-lipgloss.Width(line))
	return bg + line + strings.Repeat(" ", pad) + "\x1b[0m"
}

// person renders a name with insider/outsider/bot styling.
func person(p people.Person) string {
	switch p.Class {
	case people.Me:
		return meStyle.Render("me")
	case people.Bot:
		return botStyle.Render("⚙" + p.Login)
	case people.Outsider:
		return outsideStyle.Render(p.Plain())
	}
	return insiderStyle.Render(p.Name)
}

func personWidth(p people.Person) string {
	switch p.Class {
	case people.Me:
		return "me"
	case people.Bot:
		return "⚙" + p.Login
	case people.Outsider:
		return p.Plain()
	}
	return p.Name
}

func (m *Model) mainRepo() string {
	if len(m.App.Cfg.Repos) > 0 {
		return m.App.Cfg.Repos[0].Name
	}
	return ""
}

func (m *Model) renderRow(r row, selected bool) string {
	if r.header {
		st := headerStyle.Foreground(lipgloss.Color(bucketColor[r.bucket]))
		extra := ""
		if r.bucket == triage.BLow && !m.expandLow && m.filter != filterHidden {
			extra = dim.Render("  (z to expand)")
		}
		return st.Render(fmt.Sprintf("── %s (%d)", r.bucket, r.count)) + extra
	}
	x := r.x
	it := x.Item
	cursor := "  "
	if selected {
		cursor = actionStyle.Render("▸ ")
	}
	dot := "  "
	if x.Unseen() {
		dot = newStyle.Render("• ")
	}
	ref := render.ShortRef(it, m.mainRepo())
	left := fmt.Sprintf("%s %-*s ", render.KindGlyph(it), 9, ref)
	if len(ref) > 9 {
		left = fmt.Sprintf("%s %s ", render.KindGlyph(it), ref)
	}

	author := m.tc.Dir.Lookup(it.Author)
	authorPlain := trunc(personWidth(author), 18)
	age := render.Ago(m.tc.Now, x.SortTime())
	newCount := ""
	if n := len(x.New); n > 0 {
		newCount = fmt.Sprintf("+%d", n)
	}
	rightPlain := fmt.Sprintf(" %-18s %4s %4s", authorPlain, age, newCount)

	note, noteStyle := "", dim
	if len(x.Actions) > 0 {
		note, noteStyle = x.Actions[0].Text, actionStyle
		if len(x.Actions) > 1 {
			note += fmt.Sprintf(" (+%d)", len(x.Actions)-1)
		}
	} else if len(x.Info) > 0 {
		note, noteStyle = strings.Join(x.Info, "; "), infoStyle
	} else if x.Bucket >= triage.BArea && x.Bucket <= triage.BLow {
		note = fmt.Sprintf("%.0f", x.Score)
	}

	avail := m.width - 4 - lipgloss.Width(left) - lipgloss.Width(rightPlain)
	titleText := it.Title
	noteW := 0
	if note != "" {
		// Notes start at a fixed column so they line up.
		noteW = avail - avail*55/100
		noteW = min(noteW, avail-5)
	}
	titleW := max(5, avail-noteW)
	titleText = trunc(titleText, titleW)
	pad := 0
	titleOut := titleText + strings.Repeat(" ", max(0, titleW-lipgloss.Width(titleText)))
	if x.Unseen() {
		titleOut = unseenStyle.Render(titleOut)
	}
	noteOut := ""
	if noteW > 2 {
		noteOut = "  " + noteStyle.Render(trunc(note, noteW-2))
		pad = noteW - 2 - lipgloss.Width(trunc(note, noteW-2))
	}
	authorOut := person(people.Person{Login: author.Login, Name: authorPlain, Class: author.Class})
	if author.Class == people.Outsider || author.Class == people.Bot || author.Class == people.Me {
		authorOut = lipgloss.NewStyle().Inherit(styleFor(author.Class)).Render(authorPlain)
	}
	right := " " + authorOut + strings.Repeat(" ", max(0, 18-lipgloss.Width(authorPlain))) +
		dim.Render(fmt.Sprintf(" %4s ", age)) + newStyle.Render(fmt.Sprintf("%4s", newCount))
	line := cursor + dot + left + titleOut + noteOut + strings.Repeat(" ", max(0, pad)) + right
	if selected {
		return withBackground(line, m.width, selBG)
	}
	return line
}

func styleFor(c people.Class) lipgloss.Style {
	switch c {
	case people.Me:
		return meStyle
	case people.Bot:
		return botStyle
	case people.Outsider:
		return outsideStyle
	}
	return insiderStyle
}

func (m *Model) who(a model.Actor) string { return person(m.tc.Dir.Lookup(a)) }

// renderDetail fills the detail viewport for the current detail item.
func (m *Model) renderDetail(reset bool) {
	x := m.find(m.detailKey)
	if x == nil {
		m.detail.SetContent("(item not found)")
		return
	}
	m.detail.SetContent(m.detailContent(x))
	if reset {
		m.detail.GotoTop()
	}
}

func (m *Model) detailContent(x *triage.Assessment) string {
	it := x.Item
	m.terms = m.terms[:0]
	for _, p := range x.ScoreParts {
		for _, t := range p.Matches {
			if !slices.ContainsFunc(m.terms, func(u string) bool { return strings.EqualFold(t, u) }) {
				m.terms = append(m.terms, t)
			}
		}
	}
	w := min(m.width, 120)
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }

	line(title.Render(render.KindGlyph(it)+" "+string(it.Key)) + "  " + unseenStyle.Render(highlight(it.Title, m.terms)))
	line(dim.Render(it.URL))
	meta := []string{it.State}
	if it.Draft {
		meta = append(meta, "draft")
	}
	meta = append(meta, "by "+m.who(it.Author), "opened "+render.Ago(m.tc.Now, it.CreatedAt)+" ago")
	if it.Kind == model.KindPR {
		meta = append(meta, fmt.Sprintf("%s → %s", it.HeadRef, it.BaseRef))
		if it.HeadCheck != "" {
			meta = append(meta, "CI "+strings.ToLower(it.HeadCheck))
		}
		if it.ReviewDecision != "" {
			meta = append(meta, strings.ToLower(strings.ReplaceAll(it.ReviewDecision, "_", " ")))
		}
		if it.Mergeable == "CONFLICTING" {
			meta = append(meta, errStyle.Render("conflicts"))
		}
	}
	line(strings.Join(meta, dim.Render(" · ")))
	if len(it.Labels) > 0 {
		line(dim.Render("labels: ") + strings.Join(it.Labels, ", "))
	}
	if len(it.ReviewRequests) > 0 {
		var rs []string
		for _, r := range it.ReviewRequests {
			if r.Login != "" {
				rs = append(rs, m.who(model.Actor{Login: r.Login}))
			} else {
				rs = append(rs, r.Team)
			}
		}
		line(dim.Render("review requested: ") + strings.Join(rs, ", "))
	}
	bucketLine := headerStyle.Foreground(lipgloss.Color(bucketColor[x.Bucket])).Render(x.Bucket.String())
	if x.HiddenWhy != "" {
		bucketLine += dim.Render(" (" + x.HiddenWhy + ")")
	}
	bucketLine += dim.Render(fmt.Sprintf("  score %.0f", x.Score))
	if len(x.Involvement) > 0 {
		bucketLine += dim.Render("  · " + strings.Join(x.Involvement, ", "))
	}
	line(bucketLine)
	for _, r := range x.Actions {
		line(actionStyle.Render("! "+r.Text) + dim.Render("  "+render.Ago(m.tc.Now, r.At)))
	}
	for _, i := range x.Info {
		line(infoStyle.Render("- " + i))
	}
	if m.showWhy {
		line(sectionStyle.Render("score"))
		if len(x.ScoreParts) == 0 {
			line(dim.Render("  no rules matched"))
		}
		for _, p := range x.ScoreParts {
			s := fmt.Sprintf("  %+5.0f  %s", p.Delta, p.Rule)
			if p.Note != "" {
				s += dim.Render("  " + p.Note)
			}
			if p.Err != "" {
				s += errStyle.Render("  error: " + p.Err)
			}
			if len(p.Matches) > 0 {
				var q []string
				for _, mt := range p.Matches {
					q = append(q, fmt.Sprintf("%q", mt))
				}
				s += infoStyle.Render("  matched " + strings.Join(q, ", "))
			}
			line(s)
		}
	} else {
		line(dim.Render("(w: explain score)"))
	}

	if it.Kind == model.KindPR && len(it.Files) > 0 {
		line("")
		line(sectionStyle.Render(fmt.Sprintf("files %d", it.ChangedFiles)) + dim.Render(fmt.Sprintf("  +%d −%d", it.Additions, it.Deletions)))
		for _, l := range fileSummary(it.Files, 12) {
			line("  " + l)
		}
	}

	// New activity first.
	if len(x.New) > 0 {
		line("")
		since := "ever"
		if !x.State.SeenAt.IsZero() {
			since = render.Ago(m.tc.Now, x.State.SeenAt) + " ago"
		}
		line(sectionStyle.Render(fmt.Sprintf("new (%d) since %s", len(x.New), since)))
		m.renderEvents(&b, it, x.New, w)
	}

	if body := cleanMarkdown(it.Body, m.tc.Dir); body != "" {
		line("")
		line(sectionStyle.Render("description"))
		line(highlight(m.md.render(body, w-2), m.terms))
	}

	// Full timeline, condensed.
	evs := it.AllEvents()
	if len(evs) > 1 {
		line("")
		hdr := "timeline"
		if it.EventsTruncated {
			hdr += " (older events not fetched)"
		}
		line(sectionStyle.Render(hdr))
		newSet := map[string]bool{}
		for _, ev := range x.New {
			newSet[evKey(ev)] = true
		}
		start := max(0, len(evs)-60)
		for _, ev := range evs[start:] {
			marker := "  "
			if newSet[evKey(ev)] {
				marker = newStyle.Render("• ")
			}
			line(marker + dim.Render(fmt.Sprintf("%4s ", render.Ago(m.tc.Now, ev.At))) + m.who(ev.Actor) + " " + trunc(render.EventSummary(ev), w-30))
		}
	}
	return b.String()
}

func evKey(ev model.Event) string {
	return fmt.Sprintf("%s|%s|%d|%s", ev.Type, ev.ID, ev.At.UnixNano(), ev.Actor.Login)
}

// renderEvents renders events in full, grouping review-thread comments by
// thread (with earlier comments in the thread for context).
func (m *Model) renderEvents(b *strings.Builder, it *model.Item, evs []model.Event, w int) {
	threads := map[string]*model.Thread{}
	for i := range it.Threads {
		threads[it.Threads[i].ID] = &it.Threads[i]
	}
	doneThreads := map[string]bool{}
	for _, ev := range evs {
		hdr := dim.Render(render.Ago(m.tc.Now, ev.At)+" ") + m.who(ev.Actor)
		switch ev.Type {
		case model.EvThreadComment:
			if doneThreads[ev.Thread] {
				continue
			}
			doneThreads[ev.Thread] = true
			th := threads[ev.Thread]
			if th == nil {
				continue
			}
			loc := th.Path
			if th.Line > 0 {
				loc = fmt.Sprintf("%s:%d", th.Path, th.Line)
			}
			flags := ""
			if th.Resolved {
				flags += " resolved"
			}
			if th.Outdated {
				flags += " outdated"
			}
			b.WriteString("\n" + infoStyle.Render("┌ "+loc) + dim.Render(flags) + "\n")
			for _, c := range th.Comments {
				isNew := false
				for _, e := range evs {
					if e.Type == model.EvThreadComment && e.ID == c.ID {
						isNew = true
					}
				}
				ch := "│ " + dim.Render(render.Ago(m.tc.Now, c.At)+" ") + m.who(c.Actor)
				if !isNew {
					b.WriteString(ch + dim.Render(": "+trunc(firstLine(c.Body), w-30)) + "\n")
					continue
				}
				b.WriteString(ch + "\n")
				b.WriteString(indent(highlight(m.md.render(cleanMarkdown(c.Body, m.tc.Dir), w-6), m.terms), "│ ") + "\n")
			}
		case model.EvComment, model.EvOpened:
			if ev.Type == model.EvOpened {
				b.WriteString("\n" + hdr + " opened\n")
				continue
			}
			b.WriteString("\n" + hdr + " commented\n")
			b.WriteString(indent(highlight(m.md.render(cleanMarkdown(ev.Body, m.tc.Dir), w-4), m.terms), "  ") + "\n")
		case model.EvReview:
			st := strings.ToLower(strings.ReplaceAll(ev.State, "_", " "))
			if ev.State == "APPROVED" {
				st = newStyle.Render(st)
			} else if ev.State == "CHANGES_REQUESTED" {
				st = actionStyle.Render(st)
			}
			b.WriteString("\n" + hdr + " " + st + "\n")
			if strings.TrimSpace(ev.Body) != "" {
				b.WriteString(indent(highlight(m.md.render(cleanMarkdown(ev.Body, m.tc.Dir), w-4), m.terms), "  ") + "\n")
			}
		default:
			b.WriteString(hdr + " " + render.EventSummary(ev) + "\n")
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

func indent(s, pfx string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = pfx + l
	}
	return strings.Join(lines, "\n")
}

// fileSummary lists files, or if there are many, directories with counts.
func fileSummary(files []model.File, maxLines int) []string {
	if len(files) <= maxLines {
		var out []string
		for _, f := range files {
			out = append(out, f.Path+dim.Render(fmt.Sprintf("  +%d −%d", f.Additions, f.Deletions)))
		}
		return out
	}
	dirs := map[string]int{}
	for _, f := range files {
		dirs[path.Dir(f.Path)]++
	}
	type dc struct {
		d string
		n int
	}
	var ds []dc
	for d, n := range dirs {
		ds = append(ds, dc{d, n})
	}
	sort.Slice(ds, func(i, j int) bool {
		if ds[i].n != ds[j].n {
			return ds[i].n > ds[j].n
		}
		return ds[i].d < ds[j].d
	})
	var out []string
	for i, d := range ds {
		if i >= maxLines {
			out = append(out, dim.Render(fmt.Sprintf("… %d more directories", len(ds)-i)))
			break
		}
		out = append(out, fmt.Sprintf("%s/ %s", d.d, dim.Render(fmt.Sprintf("(%d)", d.n))))
	}
	return out
}
