package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/triage"
)

// lane is a tlane workspace with a checkout of the item's repo.
type lane struct {
	Name   string
	Dir    string // repo dir inside the lane
	CraftN int    // PR number craft last fetched here (0 if none)
	Dirty  bool
}

var craftDescRE = regexp.MustCompile(`craft: PR #(\d+) state`)

func jjOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("jj", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}

func inspectLane(root, name, repoName string) *lane {
	dir := filepath.Join(root, name, repoName)
	if _, err := os.Stat(filepath.Join(dir, ".jj")); err != nil {
		return nil
	}
	l := &lane{Name: name, Dir: dir}
	if out, err := jjOut(dir, "log", "--no-graph", "-r", "@|@-", "-T", `description.first_line() ++ "\n"`); err == nil {
		if m := craftDescRE.FindStringSubmatch(out); m != nil {
			fmt.Sscan(m[1], &l.CraftN)
		}
	}
	if out, err := jjOut(dir, "diff", "-r", "@", "--summary"); err == nil {
		l.Dirty = strings.TrimSpace(out) != ""
	}
	return l
}

func repoShortName(repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	return name
}

func shellQuote(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9_./~=:+-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (m *Model) homeRel(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~/" + p[len(h)+1:]
	}
	return p
}

// craft handles the `c` key: review someone else's PR in a rev lane, or show
// how to get to your own PR's branch.
func (m *Model) craft(x *triage.Assessment) tea.Cmd {
	it := x.Item
	if it.Kind != model.KindPR {
		m.setStatus(true, "not a PR")
		return nil
	}
	if x.Mine {
		m.showOwnPR(x)
		return nil
	}
	lanes := m.App.Cfg.Launch.ReviewLanes
	if len(lanes) == 0 {
		lanes = []string{"rev", "rev2", "rev3"}
	}
	var found []*lane
	for _, name := range lanes {
		if l := inspectLane(m.App.Cfg.Launch.LaneRoot, name, repoShortName(it.Repo)); l != nil {
			found = append(found, l)
		}
	}
	if len(found) == 0 {
		m.setStatus(true, "no review lane with %s (tried %s)", repoShortName(it.Repo), strings.Join(lanes, ", "))
		return nil
	}
	// Prefer a lane already on this PR, then a clean one.
	var pick *lane
	for _, l := range found {
		if l.CraftN == it.Number {
			pick = l
			break
		}
	}
	if pick == nil {
		for _, l := range found {
			if !l.Dirty {
				pick = l
				break
			}
		}
	}
	if pick == nil {
		var desc []string
		for _, l := range found {
			desc = append(desc, fmt.Sprintf("%s (PR #%d, has unsent changes)", l.Name, l.CraftN))
		}
		m.setStatus(true, "no clean review lane: %s", strings.Join(desc, "; "))
		return nil
	}
	script := fmt.Sprintf("cd %s && ", shellQuote(pick.Dir))
	if pick.CraftN == it.Number && pick.Dirty {
		// Mid-review: don't refetch over your comments.
		script += "exec vim +Ctool"
	} else {
		script += fmt.Sprintf("craft get %d && exec vim +Ctool || { echo; echo 'press enter'; read x; }", it.Number)
	}
	if m.ReadOnly {
		m.setStatus(false, "(read-only) would run: %s", script)
		return nil
	}
	_ = m.App.Store.LogAction(it.Key, "craft", time.Now())
	m.setStatus(false, "reviewing #%d in %s", it.Number, pick.Name)
	return tea.ExecProcess(exec.Command("sh", "-c", script), func(err error) tea.Msg { return execDoneMsg{err} })
}

// showOwnPR finds lanes with a bookmark for the PR's head branch, writes a
// quickfix file of unresolved review threads, and shows commands to copy.
func (m *Model) showOwnPR(x *triage.Assessment) {
	it := x.Item
	root := m.App.Cfg.Launch.LaneRoot
	repoName := repoShortName(it.Repo)
	var dirs []string
	ents, _ := filepath.Glob(filepath.Join(root, "*", ".tlane.json"))
	for _, e := range ents {
		dir := filepath.Join(filepath.Dir(e), repoName)
		out, err := jjOut(dir, "bookmark", "list", "--", it.HeadRef)
		if err == nil && strings.HasPrefix(strings.TrimSpace(out), it.HeadRef+":") {
			dirs = append(dirs, dir)
		}
	}
	qf, n, err := m.writeQuickfix(x)
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", title.Render(fmt.Sprintf("#%d", it.Number)), it.Title)
	fmt.Fprintf(&b, "branch %s\n\n", it.HeadRef)
	if err != nil {
		fmt.Fprintf(&b, "%s\n", errStyle.Render("quickfix: "+err.Error()))
	}
	m.popupCmd = ""
	if len(dirs) == 0 {
		fmt.Fprintf(&b, "No lane has bookmark %q.\n", it.HeadRef)
		if n > 0 {
			fmt.Fprintf(&b, "\nQuickfix (%d unresolved threads):\n  vim -q %s\n", n, m.homeRel(qf))
			m.popupCmd = "vim -q " + m.homeRel(qf)
		}
	}
	for i, d := range dirs {
		cmd := "cd " + m.homeRel(d)
		if n > 0 {
			cmd += " && vim -q " + m.homeRel(qf)
		}
		if i == 0 {
			m.popupCmd = cmd
		}
		fmt.Fprintf(&b, "  %s\n", cmd)
	}
	if n > 0 {
		fmt.Fprintf(&b, "\n%d unresolved thread%s in quickfix (newest first).\n", n, map[bool]string{true: "", false: "s"}[n == 1])
	}
	b.WriteString("\n" + dim.Render("y: copy first command"))
	m.popup = b.String()
	m.mode = modePopup
}

var qfSanitize = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")

// writeQuickfix writes unresolved threads as a vim errorfile.
func (m *Model) writeQuickfix(x *triage.Assessment) (string, int, error) {
	it := x.Item
	type ent struct {
		at   time.Time
		line string
	}
	var ents []ent
	for _, th := range it.Threads {
		last := th.Last()
		if th.Resolved || last == nil {
			continue
		}
		who := m.tc.Dir.Lookup(last.Actor).Plain()
		state := ""
		if m.tc.Dir.IsMe(last.Actor) {
			state = "(you replied) "
		}
		if th.Outdated {
			state += "(outdated) "
		}
		line := max(th.Line, 1)
		ents = append(ents, ent{last.At, fmt.Sprintf("%s:%d: %s%s: %s", th.Path, line, state, who,
			trunc(qfSanitize.Replace(strings.TrimSpace(last.Body)), 200))})
	}
	if len(ents) == 0 {
		return "", 0, nil
	}
	slices.SortFunc(ents, func(a, b ent) int { return b.at.Compare(a.at) })
	dir := filepath.Join(m.App.Cfg.StateDir, "qf")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.qf", repoShortName(it.Repo), it.Number))
	var sb strings.Builder
	for _, e := range ents {
		sb.WriteString(e.line + "\n")
	}
	return path, len(ents), os.WriteFile(path, []byte(sb.String()), 0o600)
}
