package main

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/dnr/canute/internal/app"
	"github.com/dnr/canute/internal/render"
	"github.com/dnr/canute/internal/store"
	"github.com/dnr/canute/internal/triage"
)

func syncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Sync from GitHub once",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			a.Syncer.Log = func(f string, args ...any) { fmt.Fprintf(os.Stderr, f+"\n", args...) }
			res, err := a.Sync(cmd.Context())
			if res != nil {
				for _, w := range res.Warnings {
					fmt.Fprintln(os.Stderr, "warning:", w)
				}
				fmt.Fprintf(os.Stderr, "fetched %d items in %s", res.Fetched, res.Duration.Round(time.Millisecond))
				if res.Rate != nil {
					fmt.Fprintf(os.Stderr, " (rate remaining %d)", res.Rate.Remaining)
				}
				fmt.Fprintln(os.Stderr)
			}
			return err
		},
	}
}

func lsCmd() *cobra.Command {
	var buckets []string
	var all, why bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List items by bucket",
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			as, tc, err := a.AssessAll(cmd.Context())
			if err != nil {
				return err
			}
			want := map[string]bool{}
			for _, b := range buckets {
				want[b] = true
			}
			last := triage.Bucket(-1)
			counts := map[triage.Bucket]int{}
			for _, x := range as {
				counts[x.Bucket]++
			}
			for _, x := range as {
				if len(want) > 0 && !want[x.Bucket.String()] {
					continue
				}
				if len(want) == 0 && x.Bucket >= triage.BMuted {
					continue
				}
				if !all && !x.Unseen() && x.Bucket > triage.BInvolved {
					continue
				}
				if x.Bucket != last {
					fmt.Printf("\n== %s (%d) ==\n", x.Bucket, counts[x.Bucket])
					last = x.Bucket
				}
				fmt.Println(render.PlainLine(tc, x))
				for _, r := range x.Actions {
					fmt.Printf("      ! %s  (%s)\n", r.Text, render.Ago(tc.Now, r.At))
				}
				if why {
					for _, p := range x.ScoreParts {
						fmt.Printf("      %+.0f %s %s\n", p.Delta, p.Rule, p.Err)
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVarP(&buckets, "bucket", "b", nil, "only these buckets")
	cmd.Flags().BoolVarP(&all, "all", "a", false, "include items with no new activity")
	cmd.Flags().BoolVarP(&why, "why", "w", false, "show score breakdown")
	return cmd
}

func showCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show KEY",
		Short: "Show one item (KEY is owner/repo#N, repo#N, or N for the first polled repo)",
		Args:  cobra.ExactArgs(1),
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
			x := tc.Assess(it)
			fmt.Print(render.PlainDetail(tc, x))
			return nil
		},
	}
}

func markCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mark {seen|done|mute|unmute|undone} KEY...",
		Short: "Change local state of items",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := app.Open(cfgPath)
			if err != nil {
				return err
			}
			defer a.Close()
			now := time.Now()
			for _, k := range args[1:] {
				key, err := a.ResolveKey(k)
				if err != nil {
					return err
				}
				var f func(*store.UserState)
				switch args[0] {
				case "seen":
					f = func(s *store.UserState) { s.SeenAt = now }
				case "done":
					f = func(s *store.UserState) { s.DoneAt, s.SeenAt = now, now }
				case "undone":
					f = func(s *store.UserState) { s.DoneAt = time.Time{} }
				case "mute":
					f = func(s *store.UserState) { s.MutedAt, s.SeenAt = now, now }
				case "unmute":
					f = func(s *store.UserState) { s.MutedAt = time.Time{} }
				default:
					return fmt.Errorf("unknown mark %q", args[0])
				}
				if err := a.UpdateState(key, args[0], f); err != nil {
					return err
				}
			}
			return nil
		},
	}
}
