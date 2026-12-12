// canute: a personal GitHub notification triage tool.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/spf13/cobra"
)

var cfgPath string

func main() {
	root := &cobra.Command{
		Use:          "canute",
		Short:        "Triage GitHub issues and PRs",
		SilenceUsage: true,
		RunE:         runTUI,
	}
	root.PersistentFlags().StringVar(&cfgPath, "config", "", "config file (default ~/.config/canute/config.toml)")
	root.AddCommand(syncCmd(), lsCmd(), showCmd(), famCmd(), markCmd(), tuiCmd(), snapshotCmd(), qfCmd())

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
