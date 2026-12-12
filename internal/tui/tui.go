// Package tui is canute's terminal UI.
package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/store"
	"github.com/dnr/canute/internal/triage"
)

type viewMode int

const (
	modeList viewMode = iota
	modeDetail
	modeHelp
	modePopup
)

type filterMode int

const (
	filterInbox  filterMode = iota // new stuff + action/mine/involved
	filterAll                      // everything not muted/hidden
	filterHidden                   // muted + hidden
)

var filterNames = [...]string{"inbox", "all", "muted/done"}

type row struct {
	header bool
	bucket triage.Bucket
	count  int
	x      *triage.Assessment
}

type Model struct {
	App *app.App
	ctx context.Context

	width, height int
	mode          viewMode
	filter        filterMode
	expandLow     bool
	search        string
	searching     bool

	as   []*triage.Assessment
	tc   *triage.Context
	rows []row
	cur  int // index into rows
	top  int // first visible row

	detail     viewport.Model
	detailKey  model.Key
	detailOpen time.Time
	showWhy    bool
	md         mdRenderer

	popup    string
	popupCmd string // copied by y in popup

	status    string
	statusErr bool
	syncing   bool
	lastSync  time.Time
	// actionKeys from the previous assessment, to detect new action items.
	actionKeys map[model.Key]bool
	// NoSync disables background sync (for tests).
	NoSync bool
	// ReadOnly prevents state changes and external commands (for snapshots).
	ReadOnly bool
}

func New(ctx context.Context, a *app.App) *Model {
	return &Model{App: a, ctx: ctx, width: 120, height: 40}
}

type reloadMsg struct {
	as  []*triage.Assessment
	tc  *triage.Context
	err error
}

type syncDoneMsg struct {
	err  error
	info string
}

type tickMsg struct{}

type execDoneMsg struct{ err error }

// IsInternalMsg reports whether msg is one of the TUI's own messages (for
// headless driving).
func IsInternalMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case reloadMsg, syncDoneMsg, execDoneMsg:
		return true
	}
	return false
}

func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.reload()}
	if !m.NoSync {
		cmds = append(cmds, m.syncCmd())
	}
	return tea.Batch(cmds...)
}

func (m *Model) reload() tea.Cmd {
	return func() tea.Msg {
		as, tc, err := m.App.AssessAll(m.ctx)
		return reloadMsg{as, tc, err}
	}
}

func (m *Model) syncCmd() tea.Cmd {
	if m.syncing {
		return nil
	}
	m.syncing = true
	return func() tea.Msg {
		res, err := m.App.Sync(m.ctx)
		info := ""
		if res != nil {
			info = fmt.Sprintf("fetched %d", res.Fetched)
			if res.Rate != nil {
				info += fmt.Sprintf(", rate %d left", res.Rate.Remaining)
			}
			if len(res.Warnings) > 0 {
				info += "; warning: " + res.Warnings[0]
			}
		}
		return syncDoneMsg{err: err, info: info}
	}
}

func (m *Model) scheduleTick() tea.Cmd {
	return tea.Tick(m.App.Cfg.Sync.Interval.Duration, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) setStatus(err bool, f string, args ...any) {
	m.status, m.statusErr = fmt.Sprintf(f, args...), err
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.detail.Width, m.detail.Height = msg.Width, msg.Height-2
		if m.mode == modeDetail {
			m.renderDetail(false)
		}
		return m, nil

	case reloadMsg:
		if msg.err != nil {
			m.setStatus(true, "reload: %v", msg.err)
			return m, nil
		}
		m.applyReload(msg.as, msg.tc)
		return m, nil

	case syncDoneMsg:
		m.syncing = false
		m.lastSync = time.Now()
		if msg.err != nil {
			m.setStatus(true, "sync failed: %v", msg.err)
		} else {
			m.setStatus(false, "synced %s (%s)", m.lastSync.Format("15:04"), msg.info)
		}
		cmds := []tea.Cmd{m.reload()}
		if !m.NoSync {
			cmds = append(cmds, m.scheduleTick())
		}
		return m, tea.Batch(cmds...)

	case tickMsg:
		return m, m.syncCmd()

	case execDoneMsg:
		if msg.err != nil {
			m.setStatus(true, "command failed: %v", msg.err)
		}
		return m, m.reload()

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	if m.mode == modeDetail {
		var cmd tea.Cmd
		m.detail, cmd = m.detail.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) applyReload(as []*triage.Assessment, tc *triage.Context) {
	var curKey model.Key
	if x := m.current(); x != nil {
		curKey = x.Item.Key
	}
	newActions := map[model.Key]bool{}
	var fresh []*triage.Assessment
	for _, x := range as {
		if x.Bucket == triage.BAction {
			newActions[x.Item.Key] = true
			if m.actionKeys != nil && !m.actionKeys[x.Item.Key] {
				fresh = append(fresh, x)
			}
		}
	}
	if len(fresh) > 0 {
		m.notify(fresh)
	}
	m.actionKeys = newActions
	m.as, m.tc = as, tc
	m.buildRows()
	if curKey != "" {
		for i, r := range m.rows {
			if !r.header && r.x.Item.Key == curKey {
				m.cur = i
				break
			}
		}
	}
	m.fixCursor(1)
	if m.mode == modeDetail {
		m.renderDetail(false)
	}
}

func (m *Model) notify(fresh []*triage.Assessment) {
	var lines []string
	for i, x := range fresh {
		if i >= 5 {
			lines = append(lines, fmt.Sprintf("… and %d more", len(fresh)-i))
			break
		}
		reason := ""
		if len(x.Actions) > 0 {
			reason = x.Actions[0].Text
		}
		lines = append(lines, fmt.Sprintf("#%d %s: %s", x.Item.Number, trunc(x.Item.Title, 40), reason))
	}
	title := fmt.Sprintf("canute: %d new action item%s", len(fresh), map[bool]string{true: "", false: "s"}[len(fresh) == 1])
	go m.App.Notify(title, strings.Join(lines, "\n"))
}

func (m *Model) visible(x *triage.Assessment) bool {
	if m.search != "" {
		q := strings.ToLower(m.search)
		if !strings.Contains(strings.ToLower(x.Item.Title), q) &&
			!strings.Contains(string(x.Item.Key), q) &&
			!strings.Contains(strings.ToLower(x.Item.Author.Login), q) {
			return false
		}
	}
	switch m.filter {
	case filterHidden:
		return x.Bucket == triage.BMuted || x.Bucket == triage.BHidden
	case filterAll:
		return x.Bucket < triage.BMuted
	default:
		switch x.Bucket {
		case triage.BAction, triage.BMine:
			return true
		case triage.BInvolved:
			return x.Unseen() || x.Item.IsOpen()
		case triage.BArea, triage.BMaybe, triage.BLow:
			return x.Unseen()
		}
		return false
	}
}

func (m *Model) buildRows() {
	m.rows = m.rows[:0]
	counts := map[triage.Bucket]int{}
	var vis []*triage.Assessment
	for _, x := range m.as {
		if m.visible(x) {
			vis = append(vis, x)
			counts[x.Bucket]++
		}
	}
	last := triage.Bucket(-1)
	for _, x := range vis {
		if x.Bucket != last {
			m.rows = append(m.rows, row{header: true, bucket: x.Bucket, count: counts[x.Bucket]})
			last = x.Bucket
		}
		if x.Bucket == triage.BLow && !m.expandLow && m.filter != filterHidden {
			continue
		}
		m.rows = append(m.rows, row{bucket: x.Bucket, x: x})
	}
}

func (m *Model) current() *triage.Assessment {
	if m.cur >= 0 && m.cur < len(m.rows) && !m.rows[m.cur].header {
		return m.rows[m.cur].x
	}
	return nil
}

// fixCursor moves the cursor off headers in direction dir and clamps it.
func (m *Model) fixCursor(dir int) {
	if len(m.rows) == 0 {
		m.cur = 0
		return
	}
	m.cur = max(0, min(m.cur, len(m.rows)-1))
	for m.cur >= 0 && m.cur < len(m.rows) && m.rows[m.cur].header {
		m.cur += dir
	}
	if m.cur < 0 || m.cur >= len(m.rows) {
		// Try the other direction.
		m.cur = max(0, min(m.cur, len(m.rows)-1))
		for m.cur >= 0 && m.cur < len(m.rows) && m.rows[m.cur].header {
			m.cur -= dir
		}
		m.cur = max(0, min(m.cur, len(m.rows)-1))
	}
}

func (m *Model) listHeight() int { return max(1, m.height-2) }

func (m *Model) scrollToCursor() {
	h := m.listHeight()
	if m.cur < m.top {
		m.top = m.cur
		// Show the bucket header if it's just above.
		if m.top > 0 && m.rows[m.top-1].header {
			m.top--
		}
	}
	if m.cur >= m.top+h {
		m.top = m.cur - h + 1
	}
	m.top = max(0, min(m.top, max(0, len(m.rows)-h)))
}

func (m *Model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.searching {
		switch key {
		case "enter":
			m.searching = false
		case "esc":
			m.searching, m.search = false, ""
		case "backspace":
			if r := []rune(m.search); len(r) > 0 {
				m.search = string(r[:len(r)-1])
			}
		default:
			if len(k.Runes) > 0 {
				m.search += string(k.Runes)
			}
		}
		m.buildRows()
		m.fixCursor(1)
		m.scrollToCursor()
		return m, nil
	}
	switch m.mode {
	case modeHelp, modePopup:
		if m.mode == modePopup && key == "y" && m.popupCmd != "" {
			m.copy(m.popupCmd)
		}
		m.mode = modeList
		if m.detailKey != "" {
			m.mode = modeDetail
		}
		return m, nil
	case modeDetail:
		return m.detailKeyHandler(k)
	}

	switch key {
	case "q":
		return m, tea.Quit
	case "j", "down":
		m.cur++
		m.fixCursor(1)
	case "k", "up":
		m.cur--
		m.fixCursor(-1)
	case "J", "pgdown", "ctrl+d":
		m.cur += m.listHeight() / 2
		m.fixCursor(1)
	case "K", "pgup", "ctrl+u":
		m.cur -= m.listHeight() / 2
		m.fixCursor(-1)
	case "g", "home":
		m.cur = 0
		m.fixCursor(1)
	case "G", "end":
		m.cur = len(m.rows) - 1
		m.fixCursor(-1)
	case "tab":
		m.nextBucket(1)
	case "shift+tab":
		m.nextBucket(-1)
	case "enter", "l", "right":
		if x := m.current(); x != nil {
			m.openDetail(x)
		}
	case "a":
		m.filter = (m.filter + 1) % 3
		m.buildRows()
		m.fixCursor(1)
	case "z":
		m.expandLow = !m.expandLow
		m.buildRows()
		m.fixCursor(1)
	case "/":
		m.searching = true
		m.search = ""
	case "esc":
		m.search = ""
		m.buildRows()
		m.fixCursor(1)
	case "r":
		m.setStatus(false, "syncing…")
		return m, m.syncCmd()
	case "?":
		m.mode = modeHelp
	case "X":
		return m, m.markBucketSeen()
	default:
		if cmd, ok := m.itemKey(key); ok {
			return m, cmd
		}
	}
	m.scrollToCursor()
	return m, nil
}

func (m *Model) nextBucket(dir int) {
	i := m.cur
	for {
		i += dir
		if i < 0 || i >= len(m.rows) {
			return
		}
		if m.rows[i].header {
			m.cur = i
			m.fixCursor(1)
			m.top = max(0, i)
			return
		}
	}
}

// itemKey handles keys that act on the current item (in list or detail).
func (m *Model) itemKey(key string) (tea.Cmd, bool) {
	x := m.current()
	if m.mode == modeDetail {
		x = m.find(m.detailKey)
	}
	if x == nil {
		return nil, false
	}
	k := x.Item.Key
	now := time.Now()
	switch key {
	case "d":
		return m.setState(k, "done", func(s *store.UserState) { s.DoneAt, s.SeenAt = now, now }, false), true
	case "m":
		return m.setState(k, "mute", func(s *store.UserState) { s.MutedAt, s.SeenAt = now, now }, true), true
	case "s":
		until := nextMorning(now)
		return m.setState(k, "snooze", func(s *store.UserState) { s.SnoozeUntil, s.SeenAt = until, now }, false), true
	case "S":
		until := nextMorning(now.AddDate(0, 0, 6))
		return m.setState(k, "snooze-week", func(s *store.UserState) { s.SnoozeUntil, s.SeenAt = until, now }, false), true
	case "U":
		return m.setState(k, "reset", func(s *store.UserState) {
			s.DoneAt, s.MutedAt, s.SnoozeUntil = time.Time{}, time.Time{}, time.Time{}
		}, false), true
	case "x":
		return m.setState(k, "seen", func(s *store.UserState) { s.SeenAt = now }, false), true
	case "o":
		_ = exec.Command("xdg-open", x.Item.URL).Start()
		m.setStatus(false, "opened %s", x.Item.URL)
		return nil, true
	case "y":
		m.copy(x.Item.URL)
		return nil, true
	case "c":
		return m.craft(x), true
	}
	return nil, false
}

func nextMorning(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d+1, 8, 0, 0, 0, t.Location())
}

func (m *Model) find(k model.Key) *triage.Assessment {
	for _, x := range m.as {
		if x.Item.Key == k {
			return x
		}
	}
	return nil
}

func (m *Model) setState(k model.Key, action string, f func(*store.UserState), mute bool) tea.Cmd {
	if m.ReadOnly {
		m.setStatus(false, "(read-only) %s %s", action, k)
		return nil
	}
	if err := m.App.UpdateState(k, action, f); err != nil {
		m.setStatus(true, "%v", err)
		return nil
	}
	m.setStatus(false, "%s: %s", action, k)
	if m.mode == modeDetail && action != "seen" {
		m.closeDetail(false)
	}
	cmds := []tea.Cmd{m.reload()}
	if action == "done" || action == "mute" {
		cmds = append(cmds, func() tea.Msg {
			if err := m.App.WriteBack(m.ctx, k, mute); err != nil {
				return syncDoneMsg{err: fmt.Errorf("write-back: %w", err)}
			}
			return nil
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) markBucketSeen() tea.Cmd {
	if m.cur >= len(m.rows) {
		return nil
	}
	b := m.rows[m.cur].bucket
	now := time.Now()
	n := 0
	for _, r := range m.rows {
		if !r.header && r.bucket == b {
			_ = m.App.UpdateState(r.x.Item.Key, "seen", func(s *store.UserState) { s.SeenAt = now })
			n++
		}
	}
	if b == triage.BLow && !m.expandLow {
		for _, x := range m.as {
			if x.Bucket == b && m.visible(x) {
				_ = m.App.UpdateState(x.Item.Key, "seen", func(s *store.UserState) { s.SeenAt = now })
				n++
			}
		}
	}
	m.setStatus(false, "marked %d %s items seen", n, b)
	return m.reload()
}

func (m *Model) copy(s string) {
	for _, sel := range []string{"-p", "-b"} {
		c := exec.Command("xsel", "-i", sel)
		c.Stdin = strings.NewReader(s)
		if err := c.Run(); err != nil {
			m.setStatus(false, "%s", s)
			return
		}
	}
	m.setStatus(false, "copied %s", s)
}

func (m *Model) openDetail(x *triage.Assessment) {
	m.mode = modeDetail
	m.detailKey = x.Item.Key
	m.detailOpen = time.Now()
	m.detail = viewport.New(m.width, m.height-2)
	m.renderDetail(true)
}

// closeDetail leaves the detail view and marks the item seen.
func (m *Model) closeDetail(markSeen bool) tea.Cmd {
	k := m.detailKey
	if m.ReadOnly {
		markSeen = false
	}
	opened := m.detailOpen
	m.mode = modeList
	m.detailKey = ""
	if markSeen && k != "" {
		_ = m.App.UpdateState(k, "view", func(s *store.UserState) {
			if opened.After(s.SeenAt) {
				s.SeenAt = opened
			}
		})
		return m.reload()
	}
	return nil
}

func (m *Model) detailKeyHandler(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	switch key {
	case "q", "esc", "h", "left", "backspace":
		return m, m.closeDetail(true)
	case "w":
		m.showWhy = !m.showWhy
		m.renderDetail(false)
		return m, nil
	case "n", "N":
		// Next/previous item without going back to the list.
		cmd := m.closeDetail(true)
		if key == "n" {
			m.cur++
			m.fixCursor(1)
		} else {
			m.cur--
			m.fixCursor(-1)
		}
		m.scrollToCursor()
		if x := m.current(); x != nil {
			m.openDetail(x)
		}
		return m, cmd
	case "?":
		m.mode = modeHelp
		return m, nil
	}
	if cmd, ok := m.itemKey(key); ok {
		return m, cmd
	}
	var cmd tea.Cmd
	m.detail, cmd = m.detail.Update(k)
	return m, cmd
}

func (m *Model) View() string {
	switch m.mode {
	case modeHelp:
		return helpText
	case modePopup:
		return m.popup + "\n\n" + dim.Render("(any key to close)")
	case modeDetail:
		return m.detail.View() + "\n" + m.statusLine()
	}
	return m.listView()
}

func (m *Model) statusLine() string {
	left := ""
	if m.searching {
		left = "/" + m.search + "█"
	} else if m.status != "" {
		left = m.status
	}
	style := dim
	if m.statusErr {
		style = errStyle
	}
	right := ""
	if m.syncing {
		right = "syncing… "
	}
	right += "? help"
	pad := m.width - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if pad < 1 {
		left = trunc(left, max(0, m.width-lipgloss.Width(right)-2))
		pad = 1
	}
	return style.Render(left) + strings.Repeat(" ", pad) + dim.Render(right)
}

func (m *Model) headerLine() string {
	counts := map[triage.Bucket]int{}
	for _, x := range m.as {
		if x.Bucket <= triage.BInvolved || x.Unseen() {
			counts[x.Bucket]++
		}
	}
	var parts []string
	for _, b := range triage.AllBuckets[:triage.BMuted] {
		s := fmt.Sprintf("%s %d", b, counts[b])
		if b == triage.BAction && counts[b] > 0 {
			s = actionStyle.Render(s)
		}
		parts = append(parts, s)
	}
	h := title.Render("canute") + "  " + strings.Join(parts, " · ") + dim.Render("   ["+filterNames[m.filter]+"]")
	if m.search != "" && !m.searching {
		h += dim.Render("  /" + m.search)
	}
	return h
}

func (m *Model) listView() string {
	var b strings.Builder
	b.WriteString(m.headerLine())
	b.WriteString("\n")
	h := m.listHeight()
	m.scrollToCursor()
	end := min(len(m.rows), m.top+h)
	n := 0
	for i := m.top; i < end; i++ {
		b.WriteString(m.renderRow(m.rows[i], i == m.cur))
		b.WriteString("\n")
		n++
	}
	if len(m.rows) == 0 {
		b.WriteString(dim.Render("  nothing here") + "\n")
		n++
	}
	for ; n < h; n++ {
		b.WriteString("\n")
	}
	b.WriteString(m.statusLine())
	return b.String()
}

var helpText = `canute keys

 list                         item (list or detail)
  j/k ↓/↑   move               d   done (hide until new activity)
  J/K       half page          m   mute (mentions/review requests still surface)
  g/G       top/bottom         s   snooze until tomorrow 8am,  S  for a week
  tab/S-tab next/prev bucket   U   clear done/mute/snooze
  enter/l   open detail        x   mark seen
  a         inbox/all/muted    o   open in browser
  z         expand low bucket  y   copy URL (primary + clipboard)
  /         search, esc clears c   craft: review PR in a rev lane / show
  X         mark bucket seen           commands for your own PR
  r         sync now
  q         quit             detail
                               q/esc/h  back (marks seen)
                               n/N      next/prev item
                               w        toggle score explanation
                               j/k, space, pgup/pgdn  scroll

(any key to close)`

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}
