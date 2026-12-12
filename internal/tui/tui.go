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
	filterInbox  filterMode = iota // everything not done/muted/snoozed
	filterAll                      // everything
	filterHidden                   // only done/muted/snoozed
)

var filterNames = [...]string{"inbox", "all", "muted/done"}

type undoEntry struct {
	key   model.Key
	state store.UserState
}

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

	// prompt is a one-line text input shown in the status line.
	prompt *prompt

	// lastArrow detects bursts of arrow keys (mouse wheel via xterm
	// alternate scroll) so the list moves one row per wheel event.
	lastArrow    time.Time
	lastArrowKey string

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
	terms      []string // score-matched text to highlight in detail

	popup    string
	popupCmd string // copied by y in popup

	undo []undoEntry
	// recent local state changes, re-applied over reloads that started
	// before them.
	recent map[model.Key]localChange
	// confirmBulk is the bucket awaiting a second D press.
	confirmBulk *triage.Bucket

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
	as      []*triage.Assessment
	tc      *triage.Context
	err     error
	started time.Time
}

type localChange struct {
	state store.UserState
	at    time.Time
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
	started := time.Now()
	return func() tea.Msg {
		as, tc, err := m.App.AssessAll(m.ctx)
		return reloadMsg{as, tc, err, started}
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
		// Re-apply local changes the reload may not have seen.
		redo := map[model.Key]store.UserState{}
		for k, c := range m.recent {
			if !c.at.Before(msg.started) {
				redo[k] = c.state
			} else {
				delete(m.recent, k)
			}
		}
		if len(redo) > 0 {
			m.applyLocal(redo)
		}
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
		return x.Bucket >= triage.BMuted
	case filterAll:
		return true
	default:
		return x.Bucket < triage.BMuted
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
	if key != "D" {
		m.confirmBulk = nil
	}
	if m.prompt != nil {
		return m, m.promptKey(k)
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
		if !m.wheelBurst(key) {
			m.cur++
			m.fixCursor(1)
		}
	case "k", "up":
		if !m.wheelBurst(key) {
			m.cur--
			m.fixCursor(-1)
		}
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
	case "enter", "l", "right", "o":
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
	case "D":
		return m, m.bulkDone()
	case "A":
		if x := m.current(); x != nil {
			m.startAlias(x.Item.Author.Login)
		}
	default:
		if cmd, ok := m.itemKey(key); ok {
			return m, cmd
		}
	}
	m.scrollToCursor()
	return m, nil
}

// wheelBurst reports whether an arrow key arrived as part of a burst (xterm
// sends several arrows per wheel notch in alternate scroll mode; nobody types
// that fast), so the list moves one row per notch.
func (m *Model) wheelBurst(key string) bool {
	if key != "up" && key != "down" {
		return false
	}
	now := time.Now()
	burst := key == m.lastArrowKey && now.Sub(m.lastArrow) < 8*time.Millisecond
	m.lastArrow, m.lastArrowKey = now, key
	return burst
}

// cursorTo moves the cursor to an item's row, if visible.
func (m *Model) cursorTo(k model.Key) {
	for i, r := range m.rows {
		if !r.header && r.x.Item.Key == k {
			m.cur = i
			m.scrollToCursor()
			return
		}
	}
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
		m.setState(k, "done", func(s *store.UserState) { s.DoneAt, s.SeenAt, s.FlaggedAt = now, now, time.Time{} })
	case "m":
		m.setState(k, "mute", func(s *store.UserState) { s.MutedAt, s.SeenAt = now, now })
	case "s":
		until := nextMorning(now)
		m.setState(k, "snooze", func(s *store.UserState) { s.SnoozeUntil, s.SeenAt = until, now })
	case "S":
		until := nextMorning(now.AddDate(0, 0, 6))
		m.setState(k, "snooze-week", func(s *store.UserState) { s.SnoozeUntil, s.SeenAt = until, now })
	case "f":
		if x.State.FlaggedAt.IsZero() {
			m.setState(k, "flag", func(s *store.UserState) { s.FlaggedAt = now })
		} else {
			m.setState(k, "unflag", func(s *store.UserState) { s.FlaggedAt = time.Time{} })
		}
	case "i":
		if x.State.InvolvedAt.IsZero() {
			m.setState(k, "promote", func(s *store.UserState) { s.InvolvedAt = now })
		} else {
			m.setState(k, "unpromote", func(s *store.UserState) { s.InvolvedAt = time.Time{} })
		}
	case "U":
		m.setState(k, "reset", func(s *store.UserState) {
			s.DoneAt, s.MutedAt, s.SnoozeUntil = time.Time{}, time.Time{}, time.Time{}
		})
	case "x":
		m.setState(k, "seen", func(s *store.UserState) { s.SeenAt = now })
	case "u":
		m.undoLast()
	case "O":
		_ = exec.Command("xdg-open", x.Item.URL).Start()
		m.setStatus(false, "xdg-open %s", x.Item.URL)
	case "y":
		m.copy(x.Item.URL)
	case "c":
		return m.craft(x), true
	default:
		return nil, false
	}
	return nil, true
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

// setState changes an item's state optimistically: memory first (instant),
// then a single-row SQLite write. No network IO.
func (m *Model) setState(k model.Key, action string, f func(*store.UserState)) {
	x := m.find(k)
	if x == nil {
		return
	}
	old := x.State
	nw := old
	f(&nw)
	if m.ReadOnly {
		m.setStatus(false, "(read-only) %s %s", action, k)
		return
	}
	if action != "seen" {
		m.undo = append(m.undo, undoEntry{k, old})
		if len(m.undo) > 200 {
			m.undo = m.undo[1:]
		}
	}
	if err := m.App.SetState(k, action, nw); err != nil {
		m.setStatus(true, "%v", err)
		return
	}
	m.applyLocal(map[model.Key]store.UserState{k: nw})
	if m.mode == modeDetail && action != "seen" && action != "flag" && action != "unflag" &&
		action != "promote" && action != "unpromote" {
		m.closeDetail(false)
	}
	m.setStatus(false, "%s: %s  (u to undo)", action, k)
}

// applyLocal updates in-memory states and re-assesses just those items. The
// cursor stays at the same row position, so acting on an item that leaves
// the view lands on the next one.
func (m *Model) applyLocal(states map[model.Key]store.UserState) {
	if m.tc == nil {
		return
	}
	if m.recent == nil {
		m.recent = map[model.Key]localChange{}
	}
	now := time.Now()
	for k, st := range states {
		m.tc.User[k] = st
		m.recent[k] = localChange{st, now}
	}
	for i, x := range m.as {
		if _, ok := states[x.Item.Key]; ok {
			m.as[i] = m.tc.Assess(x.Item)
		}
	}
	app.SortAssessments(m.as)
	m.buildRows()
	m.fixCursor(1)
	m.scrollToCursor()
	if m.mode == modeDetail {
		m.renderDetail(false)
	}
}

func (m *Model) undoLast() {
	if len(m.undo) == 0 {
		m.setStatus(false, "nothing to undo")
		return
	}
	e := m.undo[len(m.undo)-1]
	m.undo = m.undo[:len(m.undo)-1]
	if err := m.App.SetState(e.key, "undo", e.state); err != nil {
		m.setStatus(true, "%v", err)
		return
	}
	m.applyLocal(map[model.Key]store.UserState{e.key: e.state})
	// Put the cursor on the restored item.
	for i, r := range m.rows {
		if !r.header && r.x.Item.Key == e.key {
			m.cur = i
		}
	}
	m.scrollToCursor()
	m.setStatus(false, "undid %s", e.key)
}

// bulkDone marks every item in the cursor's bucket done (after a second D).
func (m *Model) bulkDone() tea.Cmd {
	if m.cur >= len(m.rows) {
		return nil
	}
	b := m.rows[m.cur].bucket
	var keys []model.Key
	for _, x := range m.as {
		if x.Bucket == b && m.visible(x) {
			keys = append(keys, x.Item.Key)
		}
	}
	if m.confirmBulk == nil || *m.confirmBulk != b {
		m.confirmBulk = &b
		m.setStatus(true, "press D again to mark all %d %s items done", len(keys), b)
		return nil
	}
	m.confirmBulk = nil
	if m.ReadOnly {
		return nil
	}
	now := time.Now()
	states := map[model.Key]store.UserState{}
	for _, k := range keys {
		x := m.find(k)
		st := x.State
		m.undo = append(m.undo, undoEntry{k, st})
		st.DoneAt, st.SeenAt, st.FlaggedAt = now, now, time.Time{}
		states[k] = st
	}
	if err := m.App.Store.PutUserStates(states, "done-bulk", now); err != nil {
		m.setStatus(true, "%v", err)
		return nil
	}
	m.applyLocal(states)
	m.setStatus(false, "marked %d %s items done (u undoes one at a time)", len(keys), b)
	return nil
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
		if x := m.find(k); x != nil && opened.After(x.State.SeenAt) {
			st := x.State
			st.SeenAt = opened
			if err := m.App.SetState(k, "view", st); err == nil {
				m.applyLocal(map[model.Key]store.UserState{k: st})
				m.cursorTo(k)
			}
		}
	}
	return nil
}

func (m *Model) detailKeyHandler(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	switch key {
	case "q", "esc", "h", "left", "backspace", "u":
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
	if m.prompt != nil {
		left = m.prompt.label + m.prompt.buf + "█"
	} else if m.searching {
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
		counts[x.Bucket]++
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
  j/k ↓/↑   move               d   done: hide until someone else is active
  J/K       half page          m   mute (mentions/review requests still surface)
  g/G       top/bottom         s   snooze until tomorrow 8am,  S  for a week
  tab/S-tab next/prev bucket   f   flag/unflag: put in action ("flagged by you")
  enter/o/l open detail        i   promote/unpromote to involved
  a         inbox/all/muted    U   clear done/mute/snooze
  z         expand low bucket  u   undo last change (list only)
  /         search, esc clears x   mark seen (clears • and +N)
  D D       done whole bucket  y   copy URL (primary + clipboard)
  r         sync now           O   open in browser (xdg-open)
  A         alias the author   c   craft: review in a rev lane / commands
  q         quit                   for your own PR
 detail
  q/u/esc/h back (marks seen)  w   toggle score explanation
  n/N       next/prev item     j/k, space, pgup/pgdn, wheel: scroll

 legend
  ↑ open PR   ◌ draft PR   ⇥ merged PR   ✗ closed PR   ○ open issue   ● closed issue
  •  new activity since you last viewed      +N  that many new events
  names: plain = org member   ⊕name (@login) = outside org   ⚙login = bot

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
