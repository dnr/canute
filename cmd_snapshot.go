package main

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/spf13/cobra"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/tui"
)

// snapshotCmd renders the TUI headlessly after a sequence of keys. It's for
// testing and debugging layout without a terminal.
func snapshotCmd() *cobra.Command {
	var width, height int
	var keys string
	var color bool
	cmd := &cobra.Command{
		Use:    "snapshot",
		Short:  "Render the TUI after a key sequence (debugging)",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if color {
				lipgloss.SetColorProfile(termenv.ANSI256)
			}
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			m := tui.New(cmd.Context(), a)
			m.NoSync = true
			m.ReadOnly = true
			run := func(msg tea.Msg) {
				_, c := m.Update(msg)
				drain(c, m)
			}
			run(tea.WindowSizeMsg{Width: width, Height: height})
			drain(m.Init(), m)
			for _, k := range strings.Fields(keys) {
				run(parseKey(k))
			}
			fmt.Println(m.View())
			return nil
		},
	}
	cmd.Flags().IntVar(&width, "width", 160, "")
	cmd.Flags().IntVar(&height, "height", 50, "")
	cmd.Flags().StringVar(&keys, "keys", "", "space-separated keys (e.g. 'j j enter')")
	cmd.Flags().BoolVar(&color, "color", false, "emit ANSI colors")
	return cmd
}

// drain synchronously runs commands (ignoring ticks/exec) and feeds results back.
func drain(c tea.Cmd, m *tui.Model) {
	if c == nil {
		return
	}
	msg := c()
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, cc := range msg {
			drain(cc, m)
		}
	default:
		if tui.IsInternalMsg(msg) {
			_, next := m.Update(msg)
			drain(next, m)
		}
	}
}

func parseKey(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "space":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
	case "pgdown":
		return tea.KeyMsg{Type: tea.KeyPgDown}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}
