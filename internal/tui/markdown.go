package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"

	"github.com/dnr/canute/internal/people"
)

var (
	htmlCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)
	detailsRE     = regexp.MustCompile(`(?is)<details>\s*(?:<summary>(.*?)</summary>)?(.*?)</details>`)
	imgRE         = regexp.MustCompile(`(?i)<img[^>]*src="([^"]+)"[^>]*>`)
	mdImgRE       = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]+)\)`)
	htmlTagRE     = regexp.MustCompile(`(?i)</?(?:sub|sup|br|p|div|span|b|i|em|strong|picture|source)[^>]*>`)
	headingRE     = regexp.MustCompile(`(?m)^#{1,6}\s+.*$`)
	uncheckedRE   = regexp.MustCompile(`(?m)^\s*[-*] \[ \] .*\n?`)
	mentionRE     = regexp.MustCompile(`(^|[^A-Za-z0-9_/` + "`" + `])@([A-Za-z0-9](?:[A-Za-z0-9-]{0,38}))\b`)
	blankRunRE    = regexp.MustCompile(`\n{3,}`)
)

// cleanMarkdown strips GitHub template noise: HTML comments, unchecked
// checklist items, empty sections; flattens <details> and images.
func cleanMarkdown(s string, dir *people.Directory) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = htmlCommentRE.ReplaceAllString(s, "")
	s = detailsRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := detailsRE.FindStringSubmatch(m)
		summary := strings.TrimSpace(sub[1])
		if summary == "" {
			summary = "details"
		}
		body := strings.TrimSpace(sub[2])
		if len(body) > 1500 {
			body = body[:1500] + "\n…"
		}
		return "▸ **" + summary + "**\n\n" + body + "\n"
	})
	s = imgRE.ReplaceAllString(s, "[image]($1)")
	s = mdImgRE.ReplaceAllString(s, "[image: $1]($2)")
	s = htmlTagRE.ReplaceAllString(s, "")
	s = uncheckedRE.ReplaceAllString(s, "")
	s = dropEmptySections(s)
	if dir != nil {
		s = replaceMentions(s, dir)
	}
	s = blankRunRE.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// dropEmptySections removes headings followed only by whitespace before the
// next heading or end.
func dropEmptySections(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		if headingRE.MatchString(lines[i]) {
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
				j++
			}
			if j == len(lines) || headingRE.MatchString(lines[j]) {
				continue
			}
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func replaceMentions(s string, dir *people.Directory) string {
	// Avoid touching code spans/blocks: split on backticks and only replace in
	// even segments.
	parts := strings.Split(s, "`")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = mentionRE.ReplaceAllStringFunc(parts[i], func(m string) string {
			sub := mentionRE.FindStringSubmatch(m)
			p := dir.LookupLogin(sub[2])
			switch p.Class {
			case people.Me:
				return sub[1] + "**@me**"
			case people.Insider:
				if p.Name != p.Login {
					return sub[1] + "@" + p.Name
				}
			case people.Outsider:
				if p.Name != p.Login {
					return sub[1] + "⊕" + p.Name + " (@" + p.Login + ")"
				}
				return sub[1] + "⊕@" + p.Login
			}
			return m
		})
	}
	return strings.Join(parts, "`")
}

// brightStyle is glamour's dark style with near-white body text.
func brightStyle() ansi.StyleConfig {
	cfg := styles.DarkStyleConfig
	white := "255"
	cfg.Document.Color = &white
	cfg.Paragraph.Color = &white
	cfg.Item.Color = &white
	return cfg
}

// highlight marks case-insensitive occurrences of terms in rendered text
// with reverse video. Matches that glamour split with escape codes are
// missed.
func highlight(s string, terms []string) string {
	for _, t := range terms {
		if len(strings.TrimSpace(t)) < 3 {
			continue
		}
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(t))
		if err != nil {
			continue
		}
		s = re.ReplaceAllStringFunc(s, func(m string) string { return "\x1b[7m" + m + "\x1b[27m" })
	}
	return s
}

type mdRenderer struct {
	width int
	r     *glamour.TermRenderer
}

func (m *mdRenderer) render(s string, width int) string {
	if width < 20 {
		width = 20
	}
	if m.r == nil || m.width != width {
		r, err := glamour.NewTermRenderer(
			glamour.WithStyles(brightStyle()),
			glamour.WithWordWrap(width),
			glamour.WithPreservedNewLines(),
		)
		if err != nil {
			return s
		}
		m.r, m.width = r, width
	}
	out, err := m.r.Render(s)
	if err != nil {
		return s
	}
	return strings.Trim(out, "\n")
}
