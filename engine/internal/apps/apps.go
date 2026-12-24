// Package apps bundles the MCP Apps views rendered for interactive clients.
package apps

import (
	"embed"
	"fmt"
	"strings"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
)

//go:embed views/*
var views embed.FS

type page struct {
	uri         string
	file        string
	title       string
	description string
	integration identity.Integration
}

var pages = []page{
	{"ui://footbridge/mail.html", "mail.js", "Mail", "Messages and conversations from Mail, with read state and Open in Mail.", identity.Mail},
	{"ui://footbridge/calendar.html", "calendar.js", "Calendar", "Events from Calendar grouped by day, with Open in Calendar.", identity.Calendar},
	{"ui://footbridge/notes.html", "notes.js", "Notes", "Notes search results and note contents, with Open in Notes.", identity.Notes},
	{"ui://footbridge/reminders.html", "reminders.js", "Reminders", "Reminders grouped by list, with completion toggles and Open in Reminders.", identity.Reminders},
	{"ui://footbridge/whatsapp.html", "whatsapp.js", "WhatsApp", "WhatsApp chats and conversations, with photos, voice message transcripts and replies.", identity.WhatsApp},
}

// Catalog resolves bundled views by resource URI.
type Catalog struct {
	byURI map[string]mcpserver.UIResource
}

// New assembles every bundled view. It panics if the embedded assets are
// malformed, which can only happen when the source tree itself is broken.
func New() *Catalog {
	c, err := build()
	if err != nil {
		panic(err)
	}
	return c
}

// Lookup implements mcpserver.UICatalog.
func (c *Catalog) Lookup(uri string) (mcpserver.UIResource, bool) {
	r, ok := c.byURI[uri]
	return r, ok
}

// URIs returns the resource URIs in a stable order.
func (c *Catalog) URIs() []string {
	out := make([]string, 0, len(pages))
	for _, p := range pages {
		out = append(out, p.uri)
	}
	return out
}

func build() (*Catalog, error) {
	shell, err := read("shell.html")
	if err != nil {
		return nil, err
	}
	style, err := read("base.css")
	if err != nil {
		return nil, err
	}
	runtime, err := read("runtime.js")
	if err != nil {
		return nil, err
	}
	if err := inert("base.css", style, "</style"); err != nil {
		return nil, err
	}
	if err := inert("runtime.js", runtime, "</script"); err != nil {
		return nil, err
	}
	c := &Catalog{byURI: make(map[string]mcpserver.UIResource, len(pages))}
	for _, p := range pages {
		view, err := read(p.file)
		if err != nil {
			return nil, err
		}
		if err := inert(p.file, view, "</script"); err != nil {
			return nil, err
		}
		html := strings.NewReplacer(
			"{{TITLE}}", p.title,
			"{{VIEW_NAME}}", strings.ToLower(p.title),
			"{{STYLE}}", style,
			"{{RUNTIME}}", runtime,
			"{{VIEW}}", view,
		).Replace(shell)
		if strings.Contains(html, "{{") {
			return nil, fmt.Errorf("apps: unfilled placeholder in %s", p.uri)
		}
		c.byURI[p.uri] = mcpserver.UIResource{
			URI:         p.uri,
			Name:        p.title,
			Description: p.description,
			Integration: p.integration,
			HTML:        html,
		}
	}
	return c, nil
}

func read(name string) (string, error) {
	b, err := views.ReadFile("views/" + name)
	if err != nil {
		return "", fmt.Errorf("apps: %w", err)
	}
	return string(b), nil
}

// inert rejects assets containing a sequence that would end their enclosing
// element early once inlined.
func inert(name, content, closer string) error {
	if strings.Contains(strings.ToLower(content), closer) {
		return fmt.Errorf("apps: %s contains %q", name, closer)
	}
	return nil
}
