package main

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dnr/canute/internal/app"
)

func famCmd() *cobra.Command {
	var authors []string
	var years int
	cmd := &cobra.Command{
		Use:   "familiarity",
		Short: "Index your commit history in local clones for familiarity scoring",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			if len(authors) == 0 {
				for _, k := range []string{"user.email", "user.name"} {
					if out, err := exec.Command("git", "config", k).Output(); err == nil {
						authors = append(authors, strings.TrimSpace(string(out)))
					}
				}
			}
			res, err := a.BuildFamiliarity(authors, years)
			for repo, n := range res {
				fmt.Printf("%s: %d files\n", repo, n)
			}
			return err
		},
	}
	cmd.Flags().StringSliceVar(&authors, "author", nil, "author patterns (default: git user.email and user.name)")
	cmd.Flags().IntVar(&years, "years", 4, "how many years of history")
	return cmd
}
