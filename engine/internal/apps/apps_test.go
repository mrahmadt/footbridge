package apps

import (
	"regexp"
	"strings"
	"testing"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func TestEveryLinkedToolResolvesToItsIntegration(t *testing.T) {
	catalog := New()
	registry := tools.NewRegistry()
	integrations.Register(registry, integrations.Deps{})
	linked := 0
	for _, tool := range registry.All() {
		if tool.UIResource == "" {
			continue
		}
		linked++
		res, ok := catalog.Lookup(tool.UIResource)
		if !ok {
			t.Errorf("%s links %s, which is not bundled", tool.Name, tool.UIResource)
			continue
		}
		if res.Integration != tool.Integration {
			t.Errorf("%s (%s) links a %s view", tool.Name, tool.Integration, res.Integration)
		}
	}
	if linked == 0 {
		t.Fatal("no tool links an MCP Apps view")
	}
}

func TestLookupRejectsUnknownURIs(t *testing.T) {
	catalog := New()
	for _, uri := range []string{"", "ui://footbridge/contacts.html", "ui://footbridge/../mail.html", "ui://other/mail.html"} {
		if _, ok := catalog.Lookup(uri); ok {
			t.Errorf("Lookup(%q) succeeded", uri)
		}
	}
	if res, ok := catalog.Lookup("ui://footbridge/mail.html"); !ok || res.Integration != identity.Mail {
		t.Fatalf("mail view = %+v, %v", res, ok)
	}
}

var (
	remoteRef = regexp.MustCompile(`(?i)(src|href|action)\s*=\s*["']?\s*(https?:)?//`)
	cssImport = regexp.MustCompile(`(?i)@import|url\(\s*["']?\s*(https?:)?//`)
	sinks     = regexp.MustCompile(`\.(innerHTML|outerHTML)\s*=|insertAdjacentHTML|document\.write|\beval\(|new Function\(`)
)

func TestViewsAreSelfContainedAndRestricted(t *testing.T) {
	catalog := New()
	for _, uri := range catalog.URIs() {
		res, _ := catalog.Lookup(uri)
		html := res.HTML
		if !strings.Contains(html, `http-equiv="Content-Security-Policy" content="default-src 'none';`) {
			t.Errorf("%s lacks the restrictive CSP", uri)
		}
		if strings.Contains(html, "{{") {
			t.Errorf("%s has an unfilled placeholder", uri)
		}
		if m := remoteRef.FindString(html); m != "" {
			t.Errorf("%s references a remote resource: %s", uri, m)
		}
		if m := cssImport.FindString(html); m != "" {
			t.Errorf("%s imports remote CSS: %s", uri, m)
		}
		if m := sinks.FindString(html); m != "" {
			t.Errorf("%s uses an HTML/script injection sink: %s", uri, m)
		}
		if n := strings.Count(strings.ToLower(html), "</script>"); n != 2 {
			t.Errorf("%s has %d script terminators, want 2", uri, n)
		}
	}
}
