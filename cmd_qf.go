package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/qf"
)

func qfCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "qf KEY",
		Short: "Print a vim quickfix list of a PR's unresolved review threads",
		Long: `Print a vim errorfile of the PR's unresolved review threads, newest first.
Run it in a checkout: if craft has embedded the comments there, lines point
at each thread's craft header, otherwise at GitHub's line numbers.

  craft get 123 && vim -q <(canute qf 123)`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			key, err := a.ResolveKey(args[0])
			if err != nil {
				return err
			}
			it, err := a.Store.GetItem(key)
			if err != nil {
				return err
			}
			if it == nil {
				return fmt.Errorf("%s not in store", key)
			}
			tc, err := a.Context(cmd.Context())
			if err != nil {
				return err
			}
			wd, _ := os.Getwd()
			for _, l := range qf.Lines(it, wd, tc.Dir, qf.Options{IncludeResolved: all}) {
				fmt.Println(l)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "include resolved threads")
	return cmd
}
