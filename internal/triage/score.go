package triage

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/model"
)

// ScorePart is one rule's contribution to an item's score.
type ScorePart struct {
	Rule  string
	Note  string
	Delta float64
	Err   string
	// Matches are the text snippets TitleHas/TextHas matched for this rule.
	Matches []string
}

type compiledRule struct {
	cfg   config.Rule
	when  *vm.Program // nil = always
	score *vm.Program // nil = constant
	konst float64
}

// Scorer evaluates configured rules. See docs/scoring.md for the language.
type Scorer struct {
	rules   []compiledRule
	buckets config.Buckets
	// fam: repo -> path -> familiarity weight
	fam map[string]map[string]float64
}

// Env is the environment rule expressions are evaluated in. Every exported
// field and method is available in expressions; keep docs/scoring.md in sync.
type Env struct {
	Me           string
	Repo         string
	Kind         string // "pr" or "issue"
	Number       int
	Title        string
	Body         string
	Labels       []string
	Files        []string
	Author       string // login
	AuthorName   string
	AuthorClass  string // insider, outsider, bot, me
	AuthorTeams  []string
	Draft        bool
	Open         bool
	State        string // OPEN, CLOSED, MERGED
	Mine         bool
	Involved     bool
	TeamReview   bool
	DirectReview bool
	Additions    int
	Deletions    int
	ChangedFiles int
	AgeDays      float64
	Commenters   []string // logins of everyone who commented or reviewed

	fam  map[string]float64
	hits *[]string // text matches recorded by TitleHas/TextHas
}

func (e Env) hit(re *regexp.Regexp, s string) bool {
	m := re.FindString(s)
	if m == "" {
		return re.MatchString(s) // empty match
	}
	if e.hits != nil && !slices.Contains(*e.hits, m) {
		*e.hits = append(*e.hits, m)
	}
	return true
}

func globMatch(pattern, path string) bool {
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	ok, _ := doublestar.Match(pattern, path)
	return ok
}

func (e Env) matchAny(path string, globs []string) bool {
	for _, g := range globs {
		if globMatch(g, path) {
			return true
		}
	}
	return false
}

// AnyFile: some changed file matches one of the globs.
func (e Env) AnyFile(globs ...string) bool {
	return slices.ContainsFunc(e.Files, func(p string) bool { return e.matchAny(p, globs) })
}

// AllFiles: there are changed files and every one matches one of the globs.
func (e Env) AllFiles(globs ...string) bool {
	return len(e.Files) > 0 && !slices.ContainsFunc(e.Files, func(p string) bool { return !e.matchAny(p, globs) })
}

// FileCount: number of changed files matching any glob.
func (e Env) FileCount(globs ...string) int {
	n := 0
	for _, p := range e.Files {
		if e.matchAny(p, globs) {
			n++
		}
	}
	return n
}

// FileFrac: fraction (0..1) of changed files matching any glob.
func (e Env) FileFrac(globs ...string) float64 {
	if len(e.Files) == 0 {
		return 0
	}
	return float64(e.FileCount(globs...)) / float64(len(e.Files))
}

// Familiarity: mean over changed files of your ownership share of the file
// (0..1): your recency-weighted commits divided by everyone's.
func (e Env) Familiarity() float64 {
	if len(e.Files) == 0 || e.fam == nil {
		return 0
	}
	var sum float64
	for _, p := range e.Files {
		sum += math.Min(1, e.fam[p])
	}
	return sum / float64(len(e.Files))
}

// Touched: fraction of changed files you have committed to (within the
// familiarity window).
func (e Env) Touched() float64 {
	if len(e.Files) == 0 || e.fam == nil {
		return 0
	}
	n := 0
	for _, p := range e.Files {
		if e.fam[p] > 0 {
			n++
		}
	}
	return float64(n) / float64(len(e.Files))
}

// HasLabel: the item has the label (case-insensitive).
func (e Env) HasLabel(l string) bool {
	return slices.ContainsFunc(e.Labels, func(x string) bool { return strings.EqualFold(x, l) })
}

var reCache sync.Map

func cachedRE(pat string) *regexp.Regexp {
	if v, ok := reCache.Load(pat); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile("(?i)" + pat)
	if err != nil {
		re = regexp.MustCompile(`\A\z.`) // never matches
	}
	reCache.Store(pat, re)
	return re
}

// TitleHas: title matches the regexp (case-insensitive).
func (e Env) TitleHas(pat string) bool { return e.hit(cachedRE(pat), e.Title) }

// TextHas: title or body matches the regexp (case-insensitive).
func (e Env) TextHas(pat string) bool {
	re := cachedRE(pat)
	return e.hit(re, e.Title) || e.hit(re, e.Body)
}

// AuthorIn: author login is one of the given logins (case-insensitive).
func (e Env) AuthorIn(logins ...string) bool {
	return slices.ContainsFunc(logins, func(l string) bool { return strings.EqualFold(l, e.Author) })
}

// CommentedBy: any of the logins commented or reviewed.
func (e Env) CommentedBy(logins ...string) bool {
	return slices.ContainsFunc(logins, func(l string) bool {
		return slices.ContainsFunc(e.Commenters, func(c string) bool { return strings.EqualFold(c, l) })
	})
}

func NewScorer(rules []config.Rule, buckets config.Buckets, fam map[string]map[string]float64) (*Scorer, error) {
	s := &Scorer{buckets: buckets, fam: fam}
	for _, r := range rules {
		cr := compiledRule{cfg: r}
		if r.Name == "" {
			return nil, fmt.Errorf("rule with empty name")
		}
		if r.When != "" {
			p, err := expr.Compile(r.When, expr.Env(Env{}), expr.AsBool())
			if err != nil {
				return nil, fmt.Errorf("rule %q when: %w", r.Name, err)
			}
			cr.when = p
		}
		switch v := r.Score.(type) {
		case int64:
			cr.konst = float64(v)
		case float64:
			cr.konst = v
		case string:
			p, err := expr.Compile(v, expr.Env(Env{}), expr.AsFloat64())
			if err != nil {
				return nil, fmt.Errorf("rule %q score: %w", r.Name, err)
			}
			cr.score = p
		case nil:
			return nil, fmt.Errorf("rule %q: missing score", r.Name)
		default:
			return nil, fmt.Errorf("rule %q: score must be number or expression string, got %T", r.Name, v)
		}
		s.rules = append(s.rules, cr)
	}
	return s, nil
}

func (s *Scorer) env(c *Context, a *Assessment) Env {
	it := a.Item
	author := c.Dir.Lookup(it.Author)
	e := Env{
		Me: c.Dir.Me(), Repo: it.Repo, Kind: string(it.Kind), Number: it.Number,
		Title: it.Title, Body: it.Body, Labels: it.Labels, Files: it.FilePaths(),
		Author: it.Author.Login, AuthorName: author.Name, AuthorClass: author.Class.String(),
		AuthorTeams: author.Teams, Draft: it.Draft, Open: it.IsOpen(), State: it.State,
		Mine: a.Mine, Involved: a.Involved, TeamReview: len(a.TeamReview) > 0, DirectReview: a.DirectReview,
		Additions: it.Additions, Deletions: it.Deletions, ChangedFiles: it.ChangedFiles,
		AgeDays: c.Now.Sub(it.CreatedAt).Hours() / 24,
	}
	for _, ev := range it.AllEvents() {
		if ev.Type == model.EvComment || ev.Type == model.EvReview || ev.Type == model.EvThreadComment {
			if !slices.Contains(e.Commenters, ev.Actor.Login) {
				e.Commenters = append(e.Commenters, ev.Actor.Login)
			}
		}
	}
	if s.fam != nil {
		e.fam = s.fam[it.Repo]
	}
	return e
}

// Score evaluates all rules for an assessment.
func (s *Scorer) Score(c *Context, a *Assessment) (float64, []ScorePart) {
	if s == nil {
		return 0, nil
	}
	env := s.env(c, a)
	var hits []string
	env.hits = &hits
	var total float64
	var parts []ScorePart
	for _, r := range s.rules {
		hits = hits[:0]
		if r.when != nil {
			out, err := expr.Run(r.when, env)
			if err != nil {
				parts = append(parts, ScorePart{Rule: r.cfg.Name, Note: r.cfg.Note, Err: err.Error()})
				continue
			}
			if b, _ := out.(bool); !b {
				continue
			}
		}
		d := r.konst
		if r.score != nil {
			out, err := expr.Run(r.score, env)
			if err != nil {
				parts = append(parts, ScorePart{Rule: r.cfg.Name, Note: r.cfg.Note, Err: err.Error()})
				continue
			}
			d, _ = out.(float64)
		}
		if d == 0 {
			continue
		}
		total += d
		parts = append(parts, ScorePart{Rule: r.cfg.Name, Note: r.cfg.Note, Delta: d, Matches: slices.Clone(hits)})
	}
	return total, parts
}

func (s *Scorer) bucketFor(score float64) Bucket {
	area, maybe := 50.0, 20.0
	if s != nil {
		area, maybe = s.buckets.Area, s.buckets.Maybe
	}
	switch {
	case score >= area:
		return BArea
	case score >= maybe:
		return BMaybe
	default:
		return BLow
	}
}

// FamiliarityWeight is the contribution of one commit of age d.
func FamiliarityWeight(age time.Duration) float64 {
	const halfLife = 365 * 24 * time.Hour
	return math.Exp2(-float64(age) / float64(halfLife))
}
