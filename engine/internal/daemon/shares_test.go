package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/integrations"
)

type shareFixture struct {
	d        *Daemon
	control  *controlClient
	dir      string
	folder   string
	file     string
	local    string // local MCP endpoint
	remote   *httptest.Server
	key      string
	clientID string
}

// remoteServer serves the engine's routes the way the public listener does.
func remoteServer(t *testing.T, d *Daemon) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(d.ListenerHandler(viaRemote, "https", nil))
	t.Cleanup(server.Close)
	return server
}

func newShareFixture(t *testing.T) *shareFixture {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "plan <final>.html")
	if err := os.WriteFile(file, []byte("<html>0123456789</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &shareFixture{dir: supportDir(t), folder: folder, file: file}
	f.d, f.control = startDaemon(t, f.dir, &fileBridge{path: file})
	f.local = localURL(t, f.control)
	f.remote = remoteServer(t, f.d)
	f.control.mustCall("integrations.set", map[string]any{"integration": "icloud_drive", "enabled": true})
	created := f.control.mustCall("clients.create", map[string]any{
		"name": "sharer", "grants": []string{"icloud_drive"}, "icloud_drive_folders": []string{folder}, "icloud_drive_share": true,
	})
	f.key, _ = created["api_key"].(string)
	client, _ := created["client"].(map[string]any)
	f.clientID, _ = client["id"].(string)
	return f
}

// callTool calls a tool and returns its structured result and whether it failed.
func callTool(t *testing.T, endpoint, key, tool string, arguments map[string]any) (map[string]any, bool) {
	t.Helper()
	status, response := mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{"name": tool, "arguments": arguments})
	if status != http.StatusOK {
		t.Fatalf("%s: status %d", tool, status)
	}
	result, _ := response["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	failed, _ := result["isError"].(bool)
	return structured, failed
}

func errorCode(result map[string]any) string {
	inner, _ := result["error"].(map[string]any)
	code, _ := inner["code"].(string)
	return code
}

// share issues a link through the public listener and returns it with its
// scheme rewritten so the plain-HTTP test server can serve it.
func (f *shareFixture) share(t *testing.T, minutes int) (string, map[string]any) {
	t.Helper()
	arguments := map[string]any{"item_id": "opaque-id"}
	if minutes != 0 {
		arguments["expires_in_minutes"] = minutes
	}
	result, failed := callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_share_file", arguments)
	link, _ := result["url"].(string)
	if failed || link == "" {
		t.Fatalf("share: %v", result)
	}
	return strings.Replace(link, "https://", "http://", 1), result
}

func get(t *testing.T, method, link string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

func sharePath(link string) string { return link[strings.Index(link, shareRoute):] }

func TestShareLinkIsPublicReusableAndOnlyOnTheRemoteAddress(t *testing.T) {
	f := newShareFixture(t)

	// A link made over the local address would be useless to other people.
	refused, failed := callTool(t, f.local, f.key, "icloud_drive_share_file", map[string]any{"item_id": "opaque-id"})
	if !failed || errorCode(refused) != "unsupported_operation" {
		t.Fatalf("local share: %v", refused)
	}

	link, result := f.share(t, 0)
	if result["expires_in_minutes"] != float64(30) || result["public"] != true {
		t.Fatalf("result = %v", result)
	}
	expires, err := time.Parse(time.RFC3339, result["expires_at"].(string))
	if err != nil || time.Until(expires) < 29*time.Minute || time.Until(expires) > 31*time.Minute {
		t.Fatalf("expires_at = %v (%v)", result["expires_at"], err)
	}
	if strings.Contains(link, f.folder) {
		t.Fatalf("link exposes the local path: %q", link)
	}

	// No credentials, and as many times as the holder likes.
	for i := 0; i < 3; i++ {
		status, header, body := get(t, http.MethodGet, link, nil)
		if status != http.StatusOK || body != "<html>0123456789</html>" {
			t.Fatalf("download %d: status=%d body=%q", i, status, body)
		}
		if !strings.HasPrefix(header.Get("Content-Disposition"), "attachment") || header.Get("X-Content-Type-Options") != "nosniff" ||
			header.Get("Content-Security-Policy") != "sandbox" || !strings.Contains(header.Get("X-Robots-Tag"), "noindex") ||
			header.Get("Cache-Control") != "no-store" || header.Get("Last-Modified") != "" {
			t.Fatalf("headers = %v", header)
		}
	}
	if status, _, body := get(t, http.MethodGet, link, map[string]string{"Range": "bytes=6-11"}); status != http.StatusPartialContent || body != "012345" {
		t.Fatalf("range: status=%d body=%q", status, body)
	}
	if status, header, body := get(t, http.MethodHead, link, nil); status != http.StatusOK || body != "" || header.Get("Content-Length") != "23" {
		t.Fatalf("head: status=%d length=%q body=%q", status, header.Get("Content-Length"), body)
	}
	if status, header, _ := get(t, http.MethodPost, link, nil); status != http.StatusMethodNotAllowed || header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST: status=%d allow=%q", status, header.Get("Allow"))
	}

	// The same token is not honoured on the local listener.
	onLocal := strings.TrimSuffix(f.local, "/mcp") + sharePath(link)
	if status, _, _ := get(t, http.MethodGet, onLocal, nil); status != http.StatusUnauthorized {
		t.Fatalf("local listener status = %d", status)
	}
	if status, _, _ := get(t, http.MethodGet, f.remote.URL+shareRoute+"not-a-token/file", nil); status != http.StatusUnauthorized {
		t.Fatalf("unknown token status = %d", status)
	}
}

func TestShareLinkExpiryIsChosenPerLinkUpToSevenDays(t *testing.T) {
	f := newShareFixture(t)
	for minutes, want := range map[int]time.Duration{1: time.Minute, 60: time.Hour, 10080: 7 * 24 * time.Hour} {
		_, result := f.share(t, minutes)
		expires, _ := time.Parse(time.RFC3339, result["expires_at"].(string))
		if got := time.Until(expires); got < want-time.Minute || got > want+time.Minute {
			t.Fatalf("%d minutes: expires in %v", minutes, got)
		}
	}
	for _, minutes := range []int{-5, 10081} {
		result, failed := callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_share_file", map[string]any{"item_id": "opaque-id", "expires_in_minutes": minutes})
		if !failed || errorCode(result) != "invalid_input" {
			t.Fatalf("%d minutes: %v", minutes, result)
		}
	}

	link, _ := f.share(t, 5)
	f.d.shares.mu.Lock()
	for key, record := range f.d.shares.items {
		record.Expires = time.Now().Add(-time.Second)
		f.d.shares.items[key] = record
	}
	f.d.shares.mu.Unlock()
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusUnauthorized {
		t.Fatalf("expired link status = %d", status)
	}
}

func TestShareLinksSurviveARestartAndTheFileHoldsNoUsableLink(t *testing.T) {
	f := newShareFixture(t)
	link, _ := f.share(t, 120)
	token := strings.Split(sharePath(link)[len(shareRoute):], "/")[0]

	path := filepath.Join(f.dir, shareFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) {
		t.Fatal("the saved file contains a usable share token")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %v, %v", info, err)
	}

	f.remote.Close()
	if err := f.d.Close(); err != nil {
		t.Fatal(err)
	}
	d, _ := startDaemon(t, f.dir, &fileBridge{path: f.file})
	reopened := remoteServer(t, d)
	if status, _, body := get(t, http.MethodGet, reopened.URL+sharePath(link), nil); status != http.StatusOK || body != "<html>0123456789</html>" {
		t.Fatalf("after restart: status=%d body=%q", status, body)
	}

	// A damaged file fails closed instead of stopping the engine.
	d.Close()
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	damaged, _ := startDaemon(t, f.dir, &fileBridge{path: f.file})
	if status, _, _ := get(t, http.MethodGet, remoteServer(t, damaged).URL+sharePath(link), nil); status != http.StatusUnauthorized {
		t.Fatalf("damaged store status = %d", status)
	}
}

func TestShareLinkStopsWhenWithdrawnOrAccessChanges(t *testing.T) {
	f := newShareFixture(t)
	link, _ := f.share(t, 60)
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}

	// Another client cannot withdraw this client's link.
	other := f.control.mustCall("clients.create", map[string]any{"name": "other", "grants": []string{"icloud_drive"}, "icloud_drive_share": true})
	otherKey, _ := other["api_key"].(string)
	result, failed := callTool(t, f.remote.URL+"/mcp", otherKey, "icloud_drive_stop_sharing", map[string]any{"url": link})
	if failed || result["revoked"] != false {
		t.Fatalf("another client withdrew the link: %v", result)
	}
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusOK {
		t.Fatalf("link after another client's attempt: %d", status)
	}

	// Turning Allow sharing off blocks the link at once and turning it on restores it.
	f.control.mustCall("clients.icloud_drive_share", map[string]any{"id": f.clientID, "enabled": false})
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusForbidden {
		t.Fatalf("after Allow sharing was switched off: %d", status)
	}
	f.control.mustCall("clients.icloud_drive_share", map[string]any{"id": f.clientID, "enabled": true})
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusOK {
		t.Fatalf("after Allow sharing was switched back on: %d", status)
	}

	f.control.mustCall("clients.icloud_drive_folders", map[string]any{"id": f.clientID, "folders": []string{}})
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("after the folders were removed: %d", status)
	}
	f.control.mustCall("clients.icloud_drive_folders", map[string]any{"id": f.clientID, "folders": []string{f.folder}})
	f.control.mustCall("clients.grant", map[string]any{"id": f.clientID, "integration": "icloud_drive", "enabled": false})
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusForbidden {
		t.Fatalf("after iCloud Drive was no longer granted: %d", status)
	}
	f.control.mustCall("clients.grant", map[string]any{"id": f.clientID, "integration": "icloud_drive", "enabled": true})

	result, failed = callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_stop_sharing", map[string]any{"url": link})
	if failed || result["revoked"] != true {
		t.Fatalf("stop sharing: %v", result)
	}
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusUnauthorized {
		t.Fatalf("after the link was withdrawn: %d", status)
	}
	result, _ = callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_stop_sharing", map[string]any{"url": link})
	if result["revoked"] != false {
		t.Fatalf("withdrawing twice: %v", result)
	}
	if _, failed := callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_stop_sharing", map[string]any{"url": "https://example.com/other"}); !failed {
		t.Fatal("a URL that is not a share link was accepted")
	}
}

func TestShareLinksAreBounded(t *testing.T) {
	f := newShareFixture(t)
	link, _ := f.share(t, 10)

	f.d.activeShares.Store(maxConcurrentShares)
	status, header, _ := get(t, http.MethodGet, link, nil)
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" {
		t.Fatalf("busy: status=%d header=%v", status, header)
	}
	f.d.activeShares.Store(0)
	if status, _, _ := get(t, http.MethodGet, link, nil); status != http.StatusOK {
		t.Fatalf("a link refused for load must stay usable: %d", status)
	}
	if f.d.activeShares.Load() != 0 {
		t.Fatalf("active downloads = %d", f.d.activeShares.Load())
	}

	for i := 1; i < maxSharesPerClient; i++ {
		f.share(t, 10)
	}
	result, failed := callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_share_file", map[string]any{"item_id": "opaque-id"})
	if !failed || errorCode(result) != "rate_limited" {
		t.Fatalf("link number %d: %v", maxSharesPerClient+1, result)
	}
}

func TestShareLinkAllowsUpToOneGigabyte(t *testing.T) {
	f := newShareFixture(t)
	link, _ := f.share(t, 10)

	// Sparse files stand in for large ones; only the last bytes are fetched.
	if err := os.Truncate(f.file, integrations.MaxShareBytes); err != nil {
		t.Fatal(err)
	}
	if status, _, body := get(t, http.MethodGet, link, map[string]string{"Range": "bytes=-4"}); status != http.StatusPartialContent || body != "\x00\x00\x00\x00" {
		t.Fatalf("a file of exactly the maximum size: status=%d body=%q", status, body)
	}
	if err := os.Truncate(f.file, integrations.MaxShareBytes+1); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := get(t, http.MethodGet, link, map[string]string{"Range": "bytes=-4"}); status < 400 {
		t.Fatalf("a file over the maximum size: status=%d", status)
	}
	result, failed := callTool(t, f.remote.URL+"/mcp", f.key, "icloud_drive_share_file", map[string]any{"item_id": "opaque-id"})
	if !failed {
		t.Fatalf("sharing a file over the maximum size succeeded: %v", result)
	}
}

// The server's own write timeout is meant for small MCP responses. A share
// download must outlast it for as long as the receiver keeps reading.
func TestShareDownloadOutlastsTheServersWriteTimeout(t *testing.T) {
	f := newShareFixture(t)
	if err := os.Truncate(f.file, 32<<20); err != nil {
		t.Fatal(err)
	}
	slow := httptest.NewUnstartedServer(f.d.ListenerHandler(viaRemote, "https", nil))
	slow.Config.WriteTimeout = 300 * time.Millisecond
	slow.Start()
	t.Cleanup(slow.Close)
	link, _ := f.share(t, 10)

	resp, err := http.Get(slow.URL + sharePath(link))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(900 * time.Millisecond)
	rest, err := io.Copy(io.Discard, resp.Body)
	if err != nil || rest != 32<<20-1024 {
		t.Fatalf("slow download: read %d of %d bytes, err=%v", rest, 32<<20-1024, err)
	}
}
