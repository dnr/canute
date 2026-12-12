// Package config loads canute's configuration from
// $XDG_CONFIG_HOME/canute/config.toml (default ~/.config/canute/config.toml).
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Config struct {
	// Me is your GitHub login. If empty, it's taken from the token's viewer.
	Me string `toml:"me"`
	// Org is the organization whose members count as "insiders".
	Org string `toml:"org"`
	// StateDir holds the database. Default $XDG_STATE_HOME/canute.
	StateDir string `toml:"state_dir"`
	// Teams ("org/slug") whose review requests and @-mentions count as being
	// for you. If empty, all your teams count (which is noisy for big teams).
	Teams []string `toml:"teams"`

	Sync    Sync              `toml:"sync"`
	Repos   []Repo            `toml:"repo"`
	People  map[string]Person `toml:"people"`
	Buckets Buckets           `toml:"buckets"`
	Rules   []Rule            `toml:"rule"`
	Notify  Notify            `toml:"notify"`
	Launch  Launch            `toml:"launch"`

	// Path the config was loaded from.
	Path string `toml:"-"`
}

type Sync struct {
	// Interval between background syncs in the TUI.
	Interval Duration `toml:"interval"`
	// BackfillDays: on first sync of a polled repo, fetch items updated in this
	// many days.
	BackfillDays int `toml:"backfill_days"`
	// Searches are GitHub search queries whose results are always tracked
	// (in addition to polled repos and notifications). "@me" works.
	Searches []string `toml:"searches"`
	// Notifications enables pulling the notifications API.
	Notifications *bool `toml:"notifications"`
}

type Repo struct {
	Name string `toml:"name"`
	// Poll: track every issue/PR in this repo, not just ones that notify you.
	Poll bool `toml:"poll"`
	// Local is a path to a local clone, used for familiarity scoring.
	Local string `toml:"local"`
}

type Person struct {
	Name string `toml:"name,omitempty"`
	// Member overrides org membership (e.g. former employees: true).
	Member *bool `toml:"member,omitempty"`
	Bot    bool  `toml:"bot,omitempty"`
	// Teams you consider this person part of (free-form labels, usable in rules).
	Teams []string `toml:"teams,omitempty"`
}

func (p Person) empty() bool { return p.Name == "" && p.Member == nil && !p.Bot && len(p.Teams) == 0 }

type Buckets struct {
	// Score thresholds for the "area" and "maybe" buckets; below maybe is "low".
	Area  float64 `toml:"area"`
	Maybe float64 `toml:"maybe"`
}

// Rule is a scoring rule. See docs/scoring.md.
type Rule struct {
	Name string `toml:"name"`
	// When is an expr boolean expression; empty means always.
	When string `toml:"when"`
	// Score is a number or an expr numeric expression.
	Score any `toml:"score"`
	// Note is a free-form description shown in explanations.
	Note string `toml:"note"`
}

type Notify struct {
	// Command run for new action items; default notify-send. Empty list disables.
	Command []string `toml:"command"`
}

type Launch struct {
	// ReviewLanes are tlane lane names to use for reviews, tried in order.
	ReviewLanes []string `toml:"review_lanes"`
	// LaneRoot is where lanes live (default ~).
	LaneRoot string `toml:"lane_root"`
}

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	d.Duration = v
	return err
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func DefaultPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home(), ".config")
	}
	return filepath.Join(dir, "canute", "config.toml")
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// Expand expands a leading ~.
func Expand(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// Load reads the config at path (DefaultPath if empty). A missing file yields
// defaults.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	c := &Config{Path: path}
	if _, err := os.Stat(path); err == nil {
		md, err := toml.DecodeFile(path, c)
		if err != nil {
			return nil, fmt.Errorf("loading %s: %w", path, err)
		}
		if und := md.Undecoded(); len(und) > 0 {
			return nil, fmt.Errorf("loading %s: unknown keys: %v", path, und)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	c.applyDefaults()
	if err := c.loadPeople(); err != nil {
		return nil, err
	}
	return c, nil
}

// PeoplePath is people.toml next to the config file. canute writes aliases
// there (the A key); it's also fine to edit by hand. Entries override
// [people] in config.toml field by field.
func PeoplePath(c *Config) string {
	return filepath.Join(filepath.Dir(c.Path), "people.toml")
}

func readPeople(path string) (map[string]Person, error) {
	out := map[string]Person{}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return out, nil
	}
	if _, err := toml.DecodeFile(path, &out); err != nil {
		return nil, fmt.Errorf("loading %s: %w", path, err)
	}
	return out, nil
}

func (c *Config) loadPeople() error {
	ps, err := readPeople(PeoplePath(c))
	if err != nil {
		return err
	}
	if c.People == nil {
		c.People = map[string]Person{}
	}
	for login, p := range ps {
		base := c.People[login]
		if p.Name != "" {
			base.Name = p.Name
		}
		if p.Member != nil {
			base.Member = p.Member
		}
		if p.Bot {
			base.Bot = true
		}
		if len(p.Teams) > 0 {
			base.Teams = p.Teams
		}
		c.People[login] = base
	}
	return nil
}

// SetAlias sets (or with name "", clears) the display name for login in
// people.toml, and updates c.People.
func SetAlias(c *Config, login, name string) error {
	path := PeoplePath(c)
	ps, err := readPeople(path)
	if err != nil {
		return err
	}
	p := ps[login]
	p.Name = name
	if p.empty() {
		delete(ps, login)
	} else {
		ps[login] = p
	}
	var buf bytes.Buffer
	buf.WriteString("# People: display-name aliases etc. Written by canute (A in the list);\n")
	buf.WriteString("# fine to edit by hand. Same fields as [people.<login>] in config.toml.\n\n")
	if err := toml.NewEncoder(&buf).Encode(ps); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if c.People == nil {
		c.People = map[string]Person{}
	}
	cp := c.People[login]
	cp.Name = name
	c.People[login] = cp
	return nil
}

// ApplyDefaults fills unset fields (Load does this; tests building a Config
// by hand should call it).
func (c *Config) ApplyDefaults() { c.applyDefaults() }

func (c *Config) applyDefaults() {
	if c.StateDir == "" {
		dir := os.Getenv("XDG_STATE_HOME")
		if dir == "" {
			dir = filepath.Join(home(), ".local", "state")
		}
		c.StateDir = filepath.Join(dir, "canute")
	}
	c.StateDir = Expand(c.StateDir)
	if c.Sync.Interval.Duration == 0 {
		c.Sync.Interval.Duration = 5 * time.Minute
	}
	if c.Sync.BackfillDays == 0 {
		c.Sync.BackfillDays = 21
	}
	if c.Sync.Notifications == nil {
		t := true
		c.Sync.Notifications = &t
	}
	if c.Buckets.Area == 0 {
		c.Buckets.Area = 50
	}
	if c.Buckets.Maybe == 0 {
		c.Buckets.Maybe = 20
	}
	if c.Notify.Command == nil {
		c.Notify.Command = []string{"notify-send", "-a", "canute"}
	}
	if c.Launch.LaneRoot == "" {
		c.Launch.LaneRoot = "~"
	}
	c.Launch.LaneRoot = Expand(c.Launch.LaneRoot)
	for i := range c.Repos {
		c.Repos[i].Local = Expand(c.Repos[i].Local)
	}
}

func (c *Config) DBPath() string { return filepath.Join(c.StateDir, "canute.db") }

func (c *Config) Repo(name string) *Repo {
	for i := range c.Repos {
		if c.Repos[i].Name == name {
			return &c.Repos[i]
		}
	}
	return nil
}
