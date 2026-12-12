package app

import (
	"bufio"
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dnr/canute/internal/triage"
)

// BuildFamiliarity scans the local clone of each configured repo and stores,
// per file, your ownership share: your recency-weighted commits to the file
// divided by everyone's (0..1). Shared hot files (constants, go.mod) end up
// low even if you touched them; files you mostly wrote end up high. Authors
// are matched by case-insensitive substrings of "name <email>".
func (a *App) BuildFamiliarity(authors []string, years int) (map[string]int, error) {
	var res []*regexp.Regexp
	for _, p := range authors {
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(p))
		if err != nil {
			return nil, err
		}
		res = append(res, re)
	}
	isMe := func(who string) bool {
		for _, re := range res {
			if re.MatchString(who) {
				return true
			}
		}
		return false
	}
	out := map[string]int{}
	for _, r := range a.Cfg.Repos {
		if r.Local == "" {
			continue
		}
		args := []string{"-C", r.Local, "log", "--no-merges", "--format=@%ct %an <%ae>", "--name-only",
			fmt.Sprintf("--since=%d.years", years)}
		// Prefer the upstream main branch if present.
		for _, ref := range []string{"up/main", "origin/main", "main", "up/master", "origin/master"} {
			if exec.Command("git", "-C", r.Local, "rev-parse", "--verify", "-q", ref).Run() == nil {
				args = append(args, ref)
				break
			}
		}
		data, err := exec.Command("git", args...).Output()
		if err != nil {
			return out, fmt.Errorf("git log in %s: %w", r.Local, err)
		}
		mine := map[string]float64{}
		total := map[string]float64{}
		now := time.Now()
		var cur float64
		var me bool
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "@") {
				ts, who, _ := strings.Cut(line[1:], " ")
				sec, _ := strconv.ParseInt(ts, 10, 64)
				cur = triage.FamiliarityWeight(now.Sub(time.Unix(sec, 0)))
				me = isMe(who)
				continue
			}
			total[line] += cur
			if me {
				mine[line] += cur
			}
		}
		weights := map[string]float64{}
		for p, w := range mine {
			// Smooth so a single old commit on a rarely-touched file doesn't
			// read as full ownership.
			weights[p] = w / (total[p] + 0.5)
		}
		if err := a.Store.ReplaceFamiliarity(r.Name, weights); err != nil {
			return out, err
		}
		out[r.Name] = len(weights)
	}
	return out, nil
}
