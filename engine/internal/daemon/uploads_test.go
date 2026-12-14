package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// uploadBridge records what the engine hands to the native bridge for
// icloud_drive.create_file and reads the temporary source file like the
// real bridge does before moving it.
type uploadBridge struct {
	mu      sync.Mutex
	content string
	source  string
	params  map[string]any
	fail    error
}

type accessChangingBody struct {
	io.Reader
	change func()
}

func (b *accessChangingBody) Read(p []byte) (int, error) {
	if b.change != nil {
		b.change()
		b.change = nil
	}
	return b.Reader.Read(p)
}

func TestUploadRechecksAccessAfterReceivingBody(t *testing.T) {
	bridge := &uploadBridge{}
	d, control, _, endpoint, key, id := uploadFixture(t, bridge)
	link := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "a.bin"})
	body := &accessChangingBody{Reader: strings.NewReader("bytes"), change: func() {
		control.mustCall("clients.access", map[string]any{"id": id, "integration": "icloud_drive", "access": "read_only"})
	}}
	req := httptest.NewRequest(http.MethodPut, link, body)
	req = req.WithContext(mcpserver.WithEndpoint(req.Context(), mcpserver.Endpoint{Via: "local", Scheme: "http"}))
	response := httptest.NewRecorder()
	d.serveUpload(response, req)
	if response.Code != http.StatusForbidden || bridge.source != "" {
		t.Fatalf("downgraded upload reached native write: status=%d source=%q", response.Code, bridge.source)
	}
}

func (b *uploadBridge) Call(_ context.Context, op string, params any, out any, _ ...native.Option) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	result := map[string]any{}
	if op == "icloud_drive.create_file" {
		if b.fail != nil {
			return b.fail
		}
		values, _ := params.(map[string]any)
		b.params = values
		b.source, _ = values["source_path"].(string)
		data, err := os.ReadFile(b.source)
		if err != nil {
			return err
		}
		b.content = string(data)
		result = map[string]any{"item_id": "new-item", "name": values["name"], "kind": "file"}
	}
	data, _ := json.Marshal(result)
	return json.Unmarshal(data, out)
}

func uploadLink(t *testing.T, endpoint, key string, arguments map[string]any) string {
	t.Helper()
	status, response := mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{
		"name": "icloud_drive_get_upload_link", "arguments": arguments,
	})
	result, _ := response["result"].(map[string]any)
	structured, _ := result["structuredContent"].(map[string]any)
	link, _ := structured["url"].(string)
	if status != http.StatusOK || link == "" {
		t.Fatalf("issue upload link: status=%d response=%v", status, response)
	}
	return link
}

func put(t *testing.T, link, body string) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, link, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func uploadFixture(t *testing.T, bridge *uploadBridge) (d *Daemon, control *controlClient, dir, endpoint, key, id string) {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = supportDir(t)
	d, control = startDaemon(t, dir, bridge)
	endpoint = localURL(t, control)
	control.mustCall("integrations.set", map[string]any{"integration": "icloud_drive", "enabled": true})
	created := control.mustCall("clients.create", map[string]any{
		"name": "drive", "grants": []string{"icloud_drive"},
		"icloud_drive_folders": []string{folder}, "icloud_drive_write": true,
	})
	key, _ = created["api_key"].(string)
	client, _ := created["client"].(map[string]any)
	id, _ = client["id"].(string)
	return d, control, dir, endpoint, key, id
}

func TestICloudDriveUploadLinkStoresTheBodyOnceAndCleansUp(t *testing.T) {
	bridge := &uploadBridge{}
	d, _, dir, endpoint, key, _ := uploadFixture(t, bridge)

	link := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "movie.bin", "on_conflict": "keep_both"})
	if !strings.HasPrefix(link, strings.TrimSuffix(endpoint, "/mcp")+uploadRoute) || !strings.HasSuffix(link, "/movie.bin") {
		t.Fatalf("link = %q", link)
	}
	if status, header := put(t, link, "payload bytes"); status != http.StatusCreated || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("upload: status=%d header=%v", status, header)
	}
	if bridge.content != "payload bytes" || bridge.params["parent_id"] != "folder-id" || bridge.params["name"] != "movie.bin" || bridge.params["on_conflict"] != "keep_both" {
		t.Fatalf("bridge saw content=%q params=%v", bridge.content, bridge.params)
	}
	if !strings.HasPrefix(bridge.source, filepath.Join(dir, uploadDirName)+string(filepath.Separator)) {
		t.Fatalf("source = %q", bridge.source)
	}
	if _, err := os.Stat(bridge.source); !os.IsNotExist(err) {
		t.Fatalf("the temporary upload file was left behind: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dir, uploadDirName)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("upload directory = %v, %v", info, err)
	}
	if status, _ := put(t, link, "again"); status != http.StatusUnauthorized {
		t.Fatalf("second use status = %d", status)
	}

	expired := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "late.bin"})
	d.uploads.expireAll(time.Now().Add(-time.Second))
	if status, _ := put(t, expired, "late"); status != http.StatusUnauthorized {
		t.Fatalf("expired link status = %d", status)
	}
}

func TestICloudDriveUploadLinkRefusesWrongMethodsAndSizes(t *testing.T) {
	bridge := &uploadBridge{}
	d, _, _, endpoint, key, _ := uploadFixture(t, bridge)

	link := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "a.bin"})
	resp, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPut {
		t.Fatalf("GET status = %d allow = %q", resp.StatusCode, resp.Header.Get("Allow"))
	}

	// Declared sizes above the limit are refused before the link is spent.
	oversize := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, strings.TrimPrefix(link, strings.TrimSuffix(endpoint, "/mcp")), strings.NewReader(""))
	request.ContentLength = integrations.MaxUploadLinkBytes + 1
	d.serveUpload(oversize, request)
	if oversize.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status = %d", oversize.Code)
	}
	if status, _ := put(t, link, "fits"); status != http.StatusCreated {
		t.Fatalf("the link must survive a refused request; status = %d", status)
	}
}

func TestICloudDriveUploadLinkIsRecheckedWhenUsed(t *testing.T) {
	bridge := &uploadBridge{}
	_, control, _, endpoint, key, id := uploadFixture(t, bridge)

	revoked := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "a.bin"})
	control.mustCall("clients.icloud_drive_write", map[string]any{"id": id, "enabled": false})
	if status, _ := put(t, revoked, "x"); status != http.StatusForbidden {
		t.Fatalf("link after Allow changes was switched off status = %d", status)
	}
	if bridge.source != "" {
		t.Fatal("a revoked upload reached the native bridge")
	}

	control.mustCall("clients.icloud_drive_write", map[string]any{"id": id, "enabled": true})
	ungranted := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "b.bin"})
	control.mustCall("clients.grant", map[string]any{"id": id, "integration": "icloud_drive", "enabled": false})
	if status, _ := put(t, ungranted, "x"); status != http.StatusForbidden {
		t.Fatalf("link after the grant was removed status = %d", status)
	}
}

func TestICloudDriveUploadLinkReportsRefusalsAndLimitsConcurrency(t *testing.T) {
	bridge := &uploadBridge{}
	d, _, dir, endpoint, key, _ := uploadFixture(t, bridge)

	busy := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "busy.bin"})
	d.activeUploads.Store(maxConcurrentUploads)
	status, header := put(t, busy, "x")
	if status != http.StatusServiceUnavailable || header.Get("Retry-After") == "" {
		t.Fatalf("busy status = %d header = %v", status, header)
	}
	d.activeUploads.Store(0)
	if status, _ := put(t, busy, "x"); status != http.StatusCreated {
		t.Fatalf("a link refused for load must stay usable; status = %d", status)
	}

	bridge.fail = &tools.Error{Code: tools.CodeConflict, Message: "an item named \"c.bin\" already exists in that folder"}
	conflict := uploadLink(t, endpoint, key, map[string]any{"parent_id": "folder-id", "name": "c.bin"})
	if status, _ := put(t, conflict, "x"); status != http.StatusConflict {
		t.Fatalf("conflict status = %d", status)
	}
	leftovers, _ := os.ReadDir(filepath.Join(dir, uploadDirName))
	if len(leftovers) != 0 {
		t.Fatalf("temporary uploads left behind: %d", len(leftovers))
	}
	if d.activeUploads.Load() != 0 {
		t.Fatalf("active uploads = %d", d.activeUploads.Load())
	}
}

func TestStaleUploadsAreRemovedAtStartup(t *testing.T) {
	dir := supportDir(t)
	stale := filepath.Join(dir, uploadDirName, "upload-stale")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("left by a crashed engine"), 0o600); err != nil {
		t.Fatal(err)
	}
	startDaemon(t, dir, &uploadBridge{})
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale upload survived startup: %v", err)
	}
}
