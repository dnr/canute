package main

import (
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
	_, err = tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(cmd.Context())).Run()
	return err
}
