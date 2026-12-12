package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dnr/canute/internal/config"
)

type prompt struct {
	label string
	buf   string
	done  func(string) tea.Cmd // called with the text on enter
}

func (m *Model) promptKey(k tea.KeyMsg) tea.Cmd {
	p := m.prompt
	switch k.String() {
	case "enter":
		m.prompt = nil
		return p.done(strings.TrimSpace(p.buf))
	case "esc", "ctrl+c":
		m.prompt = nil
		m.setStatus(false, "cancelled")
	case "backspace":
		if r := []rune(p.buf); len(r) > 0 {
			p.buf = string(r[:len(r)-1])
		}
	case "ctrl+u":
		p.buf = ""
	case "ctrl+w":
		t := strings.TrimRight(p.buf, " ")
		if i := strings.LastIndexByte(t, ' '); i >= 0 {
			p.buf = t[:i+1]
		} else {
			p.buf = ""
		}
	default:
		if k.Type == tea.KeyRunes || k.Type == tea.KeySpace {
			p.buf += string(k.Runes)
		}
	}
	return nil
}

// startAlias prompts for a display name for login and saves it to
// people.toml.
func (m *Model) startAlias(login string) {
	cur := m.tc.Dir.LookupLogin(login)
	initial := ""
	if cur.Name != login {
		initial = cur.Name
	}
	m.prompt = &prompt{
		label: "display name for @" + login + " (empty clears, esc cancels): ",
		buf:   initial,
		done: func(name string) tea.Cmd {
			if m.ReadOnly {
				m.setStatus(false, "(read-only) alias %s = %q", login, name)
				return nil
			}
			if err := config.SetAlias(m.App.Cfg, login, name); err != nil {
				m.setStatus(true, "saving alias: %v", err)
				return nil
			}
			if name == "" {
				m.setStatus(false, "cleared alias for @%s", login)
				// Reload to fall back to the GitHub profile name.
				return m.reload()
			}
			m.tc.Dir.SetName(login, name)
			m.reassessAll()
			m.setStatus(false, "@%s is now %q (saved in %s)", login, name, config.PeoplePath(m.App.Cfg))
			return nil
		},
	}
}

// reassessAll re-runs triage on all loaded items in memory (e.g. after a
// name change, since action texts include names).
func (m *Model) reassessAll() {
	for i, x := range m.as {
		m.as[i] = m.tc.Assess(x.Item)
	}
	m.buildRows()
	m.fixCursor(1)
	if m.mode == modeDetail {
		m.renderDetail(false)
	}
}
