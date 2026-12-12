// Package qf builds vim quickfix (errorfile) lists of a PR's review threads.
package qf

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/people"
)

var sanitize = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")

// Options control which threads are listed.
type Options struct {
	// IncludeResolved lists resolved threads too.
	IncludeResolved bool
}

// Lines returns errorfile lines ("path:line: text") for the PR's threads,
// newest activity first. If root is a checkout where `craft get` has embedded
// comments, lines point at the craft header of each thread's latest comment;
// otherwise they use GitHub's line numbers.
func Lines(it *model.Item, root string, dir *people.Directory, opts Options) []string {
	type ent struct {
		at   time.Time
		line string
	}
	cache := map[string][]string{}
	var ents []ent
	for _, th := range it.Threads {
		last := th.Last()
		if last == nil || (th.Resolved && !opts.IncludeResolved) {
			continue
		}
		line := max(th.Line, 1)
		if root != "" {
			if n := findCraftHeader(cache, filepath.Join(root, th.Path), last.ID); n > 0 {
				line = n
			} else if n := findCraftHeader(cache, filepath.Join(root, th.Path), th.Comments[0].ID); n > 0 {
				line = n
			}
		}
		var flags []string
		if dir != nil && dir.IsMe(last.Actor) {
			flags = append(flags, "you replied")
		}
		if th.Resolved {
			flags = append(flags, "resolved")
		}
		if th.Outdated {
			flags = append(flags, "outdated")
		}
		fl := ""
		if len(flags) > 0 {
			fl = "(" + strings.Join(flags, ", ") + ") "
		}
		who := last.Actor.Login
		if dir != nil {
			who = dir.Lookup(last.Actor).Plain()
		}
		body := sanitize.Replace(strings.TrimSpace(last.Body))
		if r := []rune(body); len(r) > 200 {
			body = string(r[:199]) + "…"
		}
		ents = append(ents, ent{last.At, fmt.Sprintf("%s:%d: %s%s: %s", th.Path, line, fl, who, body)})
	}
	slices.SortStableFunc(ents, func(a, b ent) int { return b.at.Compare(a.at) })
	out := make([]string, len(ents))
	for i, e := range ents {
		out[i] = e.line
	}
	return out
}

// craftID converts a node id to craft's header form: "PRRC_abc" -> "prrc abc".
func craftID(id string) string {
	p, s, ok := strings.Cut(id, "_")
	if !ok {
		return strings.ToLower(id)
	}
	return strings.ToLower(p) + " " + s
}

func findCraftHeader(cache map[string][]string, path, nodeID string) int {
	if nodeID == "" {
		return 0
	}
	lines, ok := cache[path]
	if !ok {
		f, err := os.Open(path)
		if err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
			f.Close()
		}
		cache[path] = lines
	}
	want := craftID(nodeID)
	for i, l := range lines {
		if (strings.Contains(l, "╓─") || strings.Contains(l, "╟─")) && strings.HasSuffix(strings.TrimSpace(l), want) {
			return i + 1
		}
	}
	return 0
}
