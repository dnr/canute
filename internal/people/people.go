// Package people maps GitHub logins to display names and classifies them as
// org insiders, outsiders, or bots.
package people

import (
	"fmt"
	"strings"

	"github.com/dnr/canute/internal/config"
	"github.com/dnr/canute/internal/model"
	"github.com/dnr/canute/internal/store"
)

type Class int

const (
	Outsider Class = iota
	Insider
	Bot
	Me
)

func (c Class) String() string {
	return [...]string{"outsider", "insider", "bot", "me"}[c]
}

type Person struct {
	Login string
	Name  string // display name; falls back to login
	Class Class
	Teams []string
}

type Directory struct {
	me     string
	byName map[string]*Person
}

// knownBots are logins that act like bots even if GitHub types them as users.
var knownBots = map[string]bool{
	"dependabot": true, "github-actions": true, "codecov": true, "renovate": true,
	"temporal-cicd": true, "temporal-data": true, "CLAassistant": true, "copilot-pull-request-reviewer": true,
	"Copilot": true, "cursor": true, "coderabbitai": true, "sonarqubecloud": true,
}

func New(me string, rows map[string]store.PersonRow, cfg map[string]config.Person) *Directory {
	d := &Directory{me: me, byName: map[string]*Person{}}
	for login, r := range rows {
		p := &Person{Login: login, Name: r.Name}
		if r.Member {
			p.Class = Insider
		}
		d.byName[strings.ToLower(login)] = p
	}
	for login, c := range cfg {
		p := d.byName[strings.ToLower(login)]
		if p == nil {
			p = &Person{Login: login}
			d.byName[strings.ToLower(login)] = p
		}
		if c.Name != "" {
			p.Name = c.Name
		}
		if c.Member != nil {
			if *c.Member {
				p.Class = Insider
			} else {
				p.Class = Outsider
			}
		}
		if c.Bot {
			p.Class = Bot
		}
		p.Teams = c.Teams
	}
	return d
}

func (d *Directory) Me() string { return d.me }

// SetName sets (or with "" clears) a display-name override.
func (d *Directory) SetName(login, name string) {
	p := d.byName[strings.ToLower(login)]
	if p == nil {
		p = &Person{Login: login}
		d.byName[strings.ToLower(login)] = p
	}
	p.Name = name
}

// Lookup returns info for an actor, combining stored data with what the actor
// itself says (bot flag, author association).
func (d *Directory) Lookup(a model.Actor) Person {
	login := a.Login
	if login == "" {
		login = "ghost"
	}
	var p Person
	if x := d.byName[strings.ToLower(login)]; x != nil {
		p = *x
	} else {
		p = Person{Login: login}
		// Fall back on GitHub's association when we haven't loaded members.
		if a.Assoc == "MEMBER" || a.Assoc == "OWNER" {
			p.Class = Insider
		}
	}
	if a.Bot || knownBots[login] || strings.HasSuffix(login, "[bot]") || strings.HasSuffix(login, "-bot") {
		p.Class = Bot
	}
	if strings.EqualFold(login, d.me) {
		p.Class = Me
	}
	if p.Name == "" {
		p.Name = login
	}
	return p
}

func (d *Directory) LookupLogin(login string) Person { return d.Lookup(model.Actor{Login: login}) }

func (d *Directory) IsMe(a model.Actor) bool { return strings.EqualFold(a.Login, d.me) }

func (d *Directory) IsBot(a model.Actor) bool { return d.Lookup(a).Class == Bot }

// Plain renders a person for non-color output: insiders by name, outsiders
// with a marker and login.
func (p Person) Plain() string {
	switch p.Class {
	case Outsider:
		if p.Name != p.Login {
			return fmt.Sprintf("⊕%s (@%s)", p.Name, p.Login)
		}
		return "⊕@" + p.Login
	case Bot:
		return "⚙" + p.Login
	case Me:
		return "me"
	}
	return p.Name
}
