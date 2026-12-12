package main

import (
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"
	"os"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/tui"
)

func tuiCmd() *cobra.Command {
	return &cobra.Command{Use: "tui", Short: "Run the TUI (default)", RunE: runTUI}
}

func runTUI(cmd *cobra.Command, args []string) error {
	a, err := app.Open(cfgPath)
	if err != nil {
		return err
	}
	defer a.Close()
	m := tui.New(cmd.Context(), a)
	// CANUTE_NOSYNC=1 disables background sync (for testing).
	m.NoSync = os.Getenv("CANUTE_NOSYNC") != ""
	// Alternate scroll mode: in the alt screen, xterm turns mouse wheel
	// events into up/down arrow keys. Unlike mouse reporting, this keeps
	// normal text selection working.
	fmt.Print("\x1b[?1007h")
	defer fmt.Print("\x1b[?1007l")
	_, err = tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(cmd.Context())).Run()
	return err
}
