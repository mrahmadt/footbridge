package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
)

type fileBridge struct{ path string }

func (b *fileBridge) Call(_ context.Context, op string, _ any, out any, _ ...native.Option) error {
	result := map[string]any{}
	if op == "icloud_drive.resolve" {
		info, err := os.Stat(b.path)
		if err != nil {
			return err
		}
		result = map[string]any{"path": b.path, "name": filepath.Base(b.path), "size_bytes": info.Size(), "mime_type": "application/pdf"}
	}
	data, _ := json.Marshal(result)
	return json.Unmarshal(data, out)
}

func issueLink(t *testing.T, endpoint, key string) string {
	t.Helper()
	status, response := mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{
		"name": "icloud_drive_get_download_link", "arguments": map[string]any{"item_id": "opaque-id"},
	})
	result, _ := response["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	link, _ := structured["url"].(string)
	if status != http.StatusOK || link == "" {
		t.Fatalf("issue link: status=%d response=%v", status, response)
	}
	return link
}

func fetch(t *testing.T, link string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

func TestICloudDriveDownloadLinkServesFileOnceToTheIssuingClient(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "report final.pdf")
	if err := os.WriteFile(file, []byte("%PDF fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, control := startDaemon(t, supportDir(t), &fileBridge{path: file})
	endpoint := localURL(t, control)
	control.mustCall("integrations.set", map[string]any{"integration": "icloud_drive", "enabled": true})
	created := control.mustCall("clients.create", map[string]any{
		"name": "drive", "grants": []string{"icloud_drive"}, "icloud_drive_folders": []string{folder},
	})
	key, _ := created["api_key"].(string)
	client, _ := created["client"].(map[string]any)
	id, _ := client["id"].(string)

	link := issueLink(t, endpoint, key)
	if !strings.HasPrefix(link, strings.TrimSuffix(endpoint, "/mcp")+downloadRoute) || strings.Contains(link, folder) {
		t.Fatalf("link = %q", link)
	}
	status, header, body := fetch(t, link)
	if status != http.StatusOK || body != "%PDF fixture" || header.Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(header.Get("Content-Disposition"), "attachment") || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("download: status=%d header=%v body=%q", status, header, body)
	}
	if status, _, _ := fetch(t, link); status != http.StatusUnauthorized {
		t.Fatalf("second use status = %d", status)
	}

	expired := issueLink(t, endpoint, key)
	d.downloads.expireAll(time.Now().Add(-time.Second))
	if status, _, _ := fetch(t, expired); status != http.StatusUnauthorized {
		t.Fatalf("expired link status = %d", status)
	}

	revoked := issueLink(t, endpoint, key)
	control.mustCall("clients.icloud_drive_folders", map[string]any{"id": id, "folders": []string{}})
	if status, _, _ := fetch(t, revoked); status != http.StatusServiceUnavailable {
		t.Fatalf("link after folders were removed status = %d", status)
	}
	control.mustCall("clients.icloud_drive_folders", map[string]any{"id": id, "folders": []string{folder}})
	ungranted := issueLink(t, endpoint, key)
	control.mustCall("clients.grant", map[string]any{"id": id, "integration": "icloud_drive", "enabled": false})
	if status, _, _ := fetch(t, ungranted); status != http.StatusForbidden {
		t.Fatalf("link after the grant was removed status = %d", status)
	}
}

func TestLinkIsRefusedOnAnotherListenerAndConsumed(t *testing.T) {
	var links linkSet[string]
	token, _, err := links.issue(time.Now(), identity.Principal{ClientID: "client"}, "local", "item")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := links.take(time.Now(), token, "remote"); ok {
		t.Fatal("a local link was accepted on the remote listener")
	}
	if _, ok := links.take(time.Now(), token, "local"); ok {
		t.Fatal("a link presented on the wrong listener must be consumed")
	}
}

func TestLinksArePerClientBounded(t *testing.T) {
	var links linkSet[string]
	principal := identity.Principal{ClientID: "client"}
	for i := 0; i < maxLinksPerClient; i++ {
		if _, _, err := links.issue(time.Now(), principal, "local", "item"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := links.issue(time.Now(), principal, "local", "item"); err == nil {
		t.Fatal("a client exceeded the unused-link limit")
	}
	if _, _, err := links.issue(time.Now(), identity.Principal{ClientID: "other"}, "local", "item"); err != nil {
		t.Fatalf("another client was limited: %v", err)
	}
}
