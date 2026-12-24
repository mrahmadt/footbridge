package daemon

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
)

type countingBridge struct{ calls atomic.Int64 }

func (b *countingBridge) Call(_ context.Context, op string, _ any, out any, _ ...native.Option) error {
	b.calls.Add(1)
	return json.Unmarshal([]byte(`{"items":[],"has_more":false}`), out)
}

func TestClientAccessControlValidatesAndAppliesLevels(t *testing.T) {
	d, control := startDaemon(t, supportDir(t), &countingBridge{})
	var changes atomic.Int32
	d.OnAuthorizationChanged(func() { changes.Add(1) })
	for _, access := range []map[string]string{{"mail": "write"}, {"unknown": "full"}, {"shortcuts": "read_only"}} {
		if _, failure := control.call("clients.create", map[string]any{"name": "Invalid", "access": access}); failure == nil || failure["code"] != "invalid" {
			t.Fatalf("invalid access accepted: %v", failure)
		}
	}
	if len(d.store.Clients()) != 0 {
		t.Fatal("invalid access created a client")
	}
	created := control.mustCall("clients.create", map[string]any{
		"name": "Mixed", "access": map[string]string{"mail": "read_only", "calendar": "full", "icloud_drive": "full"},
		"icloud_drive_share": true,
	})
	id := created["client"].(map[string]any)["id"].(string)
	client := d.store.Clients()[0]
	if client.Access(identity.Mail) != identity.AccessReadOnly || client.Access(identity.Calendar) != identity.AccessFull ||
		client.Access(identity.ICloudDrive) != identity.AccessFull || !client.ICloudDriveShare {
		t.Fatalf("created access = %+v", client)
	}
	control.mustCall("clients.access", map[string]any{"id": id, "integration": "icloud_drive", "access": "read_only"})
	if got := d.store.Clients()[0]; got.Access(identity.ICloudDrive) != identity.AccessReadOnly || !got.ICloudDriveShare {
		t.Fatalf("downgrade changed sharing: %+v", got)
	}
	control.mustCall("clients.access", map[string]any{"id": id, "integration": "mail", "access": "off"})
	if changes.Load() != 2 || d.store.Clients()[0].Access(identity.Mail) != identity.AccessOff {
		t.Fatal("access update did not notify background authorization checks")
	}
}

type controlClient struct {
	t       *testing.T
	writer  *io.PipeWriter
	mu      sync.Mutex
	next    int
	waiting map[string]chan map[string]any
	events  chan map[string]any
	done    chan error
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func supportDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "support")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startDaemon(t *testing.T, dir string, bridge native.Caller) (*Daemon, *controlClient) {
	t.Helper()
	config := defaultConfig()
	config.LocalPort = freePort(t)
	if _, err := os.Stat(filepath.Join(dir, "config.json")); os.IsNotExist(err) {
		if err := writePrivateJSON(filepath.Join(dir, "config.json"), config); err != nil {
			t.Fatal(err)
		}
	}
	d, err := Open(Options{SupportDir: dir, Bridge: bridge, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		d.Close()
		t.Fatal(err)
	}
	requestReader, requestWriter := io.Pipe()
	responseReader, responseWriter := io.Pipe()
	client := &controlClient{t: t, writer: requestWriter, waiting: map[string]chan map[string]any{}, events: make(chan map[string]any, 64), done: make(chan error, 1)}
	go func() {
		client.done <- d.ServeControl(context.Background(), requestReader, responseWriter)
		responseWriter.Close()
	}()
	go func() {
		scanner := bufio.NewScanner(responseReader)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var message map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
				continue
			}
			if _, ok := message["event"]; ok {
				select {
				case client.events <- message:
				default:
				}
				continue
			}
			id := fmt.Sprint(message["id"])
			client.mu.Lock()
			waiter := client.waiting[id]
			delete(client.waiting, id)
			client.mu.Unlock()
			if waiter != nil {
				waiter <- message
			}
		}
	}()
	t.Cleanup(func() {
		requestWriter.Close()
		d.Close()
	})
	return d, client
}

func (c *controlClient) call(op string, params any) (map[string]any, map[string]any) {
	c.t.Helper()
	c.mu.Lock()
	c.next++
	id := fmt.Sprint(c.next)
	waiter := make(chan map[string]any, 1)
	c.waiting[id] = waiter
	c.mu.Unlock()
	line, _ := json.Marshal(map[string]any{"id": c.next, "op": op, "params": params})
	if _, err := c.writer.Write(append(line, '\n')); err != nil {
		c.t.Fatal(err)
	}
	select {
	case response := <-waiter:
		if response["ok"] == true {
			result, _ := response["result"].(map[string]any)
			return result, nil
		}
		failure, _ := response["error"].(map[string]any)
		return nil, failure
	case <-time.After(10 * time.Second):
		c.t.Fatalf("control op %s timed out", op)
		return nil, nil
	}
}

func (c *controlClient) mustCall(op string, params any) map[string]any {
	c.t.Helper()
	result, failure := c.call(op, params)
	if failure != nil {
		c.t.Fatalf("%s failed: %v", op, failure)
	}
	return result
}

func mcpPost(t *testing.T, client *http.Client, endpoint, key, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded
}

func toolNames(response map[string]any) []string {
	result, _ := response["result"].(map[string]any)
	list, _ := result["tools"].([]any)
	names := []string{}
	for _, item := range list {
		if tool, ok := item.(map[string]any); ok {
			names = append(names, fmt.Sprint(tool["name"]))
		}
	}
	return names
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func localURL(t *testing.T, control *controlClient) string {
	t.Helper()
	status := control.mustCall("status", nil)
	local, _ := status["local"].(map[string]any)
	url, _ := local["url"].(string)
	if url == "" {
		t.Fatalf("no local URL in status: %v", status)
	}
	return url
}

func TestControlChannelManagesClientsAndGrantsEndToEnd(t *testing.T) {
	bridge := &countingBridge{}
	dir := supportDir(t)
	_, control := startDaemon(t, dir, bridge)
	endpoint := localURL(t, control)

	control.mustCall("integrations.set", map[string]any{"integration": "contacts", "enabled": true})
	created := control.mustCall("clients.create", map[string]any{"name": "Desk assistant", "grants": []string{"contacts"}})
	key, _ := created["api_key"].(string)
	client, _ := created["client"].(map[string]any)
	id, _ := client["id"].(string)
	if key == "" || id == "" {
		t.Fatalf("create returned %v", created)
	}
	listed := control.mustCall("clients.list", nil)
	raw, _ := json.Marshal(listed)
	if strings.Contains(string(raw), key) {
		t.Fatal("clients.list must never return a key")
	}
	clientsFile, _ := os.ReadFile(filepath.Join(dir, "clients.json"))
	if strings.Contains(string(clientsFile), key) {
		t.Fatal("the store must not contain the key")
	}

	status, response := mcpPost(t, http.DefaultClient, endpoint, key, "tools/list", map[string]any{})
	names := toolNames(response)
	if status != http.StatusOK || !contains(names, "contacts_search") || contains(names, "mail_search_messages") {
		t.Fatalf("tools/list status=%d names=%v", status, names)
	}
	status, _ = mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{"name": "contacts_search", "arguments": map[string]any{"query": "Fixture"}})
	if status != http.StatusOK || bridge.calls.Load() != 1 {
		t.Fatalf("allowed call status=%d bridge=%d", status, bridge.calls.Load())
	}
	listed = control.mustCall("clients.list", nil)
	items, _ := listed["items"].([]any)
	first, _ := items[0].(map[string]any)
	if first["last_used_at"] == nil || first["last_via"] != "local" {
		t.Fatalf("last use not recorded: %v", first)
	}

	control.mustCall("clients.grant", map[string]any{"id": id, "integration": "contacts", "enabled": false})
	_, response = mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{"name": "contacts_search", "arguments": map[string]any{"query": "Fixture"}})
	if bridge.calls.Load() != 1 {
		t.Fatal("a revoked grant reached the bridge")
	}
	result, _ := response["result"].(map[string]any)
	if result["isError"] != true && response["error"] == nil {
		t.Fatalf("revoked grant did not error: %v", response)
	}

	control.mustCall("clients.grant", map[string]any{"id": id, "integration": "contacts", "enabled": true})
	control.mustCall("integrations.set", map[string]any{"integration": "contacts", "enabled": false})
	_, response = mcpPost(t, http.DefaultClient, endpoint, key, "tools/list", map[string]any{})
	if contains(toolNames(response), "contacts_search") {
		t.Fatal("global disable must hide the tools")
	}
	control.mustCall("integrations.set", map[string]any{"integration": "contacts", "enabled": true})

	rotated := control.mustCall("clients.rotate", map[string]any{"id": id})
	newKey, _ := rotated["api_key"].(string)
	if status, _ := mcpPost(t, http.DefaultClient, endpoint, key, "tools/list", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("old key after rotation: %d", status)
	}
	if status, _ := mcpPost(t, http.DefaultClient, endpoint, newKey, "tools/list", map[string]any{}); status != http.StatusOK {
		t.Fatalf("new key after rotation: %d", status)
	}
	control.mustCall("clients.revoke", map[string]any{"id": id})
	if status, _ := mcpPost(t, http.DefaultClient, endpoint, newKey, "tools/list", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("revoked key: %d", status)
	}

	activity := control.mustCall("activity.recent", map[string]any{"limit": 10})
	entries, _ := activity["items"].([]any)
	if len(entries) < 2 {
		t.Fatalf("audit entries = %v", entries)
	}
	auditRaw, _ := json.Marshal(entries)
	if strings.Contains(string(auditRaw), "Fixture") {
		t.Fatal("audit metadata must not contain arguments")
	}

	control.mustCall("clients.delete", map[string]any{"id": id})
	if _, failure := control.call("clients.rotate", map[string]any{"id": id}); failure == nil || failure["code"] != "not_found" {
		t.Fatalf("rotate deleted client: %v", failure)
	}
}

func TestControlRejectsMalformedAndUnknownRequests(t *testing.T) {
	_, control := startDaemon(t, supportDir(t), &countingBridge{})
	if _, failure := control.call("no.such.op", nil); failure == nil || failure["code"] != "unknown_op" {
		t.Fatalf("unknown op: %v", failure)
	}
	if _, failure := control.call("clients.create", map[string]any{"name": "x", "surprise": true}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("unknown field: %v", failure)
	}
	if _, failure := control.call("clients.create", map[string]any{"name": "x", "grants": []string{"not_an_integration"}}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("unknown integration: %v", failure)
	}
	if _, failure := control.call("settings.update", map[string]any{"local_port": 80}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("privileged port: %v", failure)
	}
	if _, failure := control.call("settings.update", map[string]any{"network": map[string]any{"enabled": true, "address": "0.0.0.0", "port": 40000, "allowlist": []string{"10.0.0.0/8"}}}); failure == nil {
		t.Fatal("wildcard network address must be rejected")
	}
	if _, failure := control.call("settings.update", map[string]any{"interactive_ui_default": false, "whatsapp_voice_language": "Arabic"}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("voice language: %v", failure)
	}
	if settings := control.mustCall("settings.get", nil); settings["interactive_ui_default"] != true {
		t.Fatalf("a rejected update changed settings: %v", settings)
	}
	if settings := control.mustCall("settings.update", map[string]any{"whatsapp_voice_language": " ar-SA "}); settings["whatsapp_voice_language"] != "ar-SA" {
		t.Fatalf("voice language not saved: %v", settings)
	}
	if settings := control.mustCall("settings.update", map[string]any{"whatsapp_voice_language": ""}); settings["whatsapp_voice_language"] != "" {
		t.Fatalf("voice language not cleared: %v", settings)
	}
}

func TestClientICloudDriveFoldersPersistAndRejectFiles(t *testing.T) {
	dir := supportDir(t)
	_, control := startDaemon(t, dir, &countingBridge{})
	approved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created := control.mustCall("clients.create", map[string]any{
		"name": "drive", "grants": []string{"icloud_drive"}, "icloud_drive_folders": []string{approved},
	})
	client, _ := created["client"].(map[string]any)
	id, _ := client["id"].(string)
	if folders, ok := client["icloud_drive_folders"].([]any); !ok || len(folders) != 1 || folders[0] != approved {
		t.Fatalf("created folders = %#v", client["icloud_drive_folders"])
	}
	other := control.mustCall("clients.create", map[string]any{"name": "other", "grants": []string{"icloud_drive"}})
	if otherClient, _ := other["client"].(map[string]any); otherClient["icloud_drive_folders"] != nil {
		t.Fatalf("another client inherited folders: %#v", otherClient["icloud_drive_folders"])
	}

	file := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, failure := control.call("clients.icloud_drive_folders", map[string]any{"id": id, "folders": []string{file}}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("file approval must be refused: %v", failure)
	}
	updated := control.mustCall("clients.icloud_drive_folders", map[string]any{"id": id, "folders": []string{}})
	if updated["icloud_drive_folders"] != nil {
		t.Fatalf("removed folders = %#v", updated["icloud_drive_folders"])
	}
}

func TestClientICloudDriveWriteIsOptInAndSwitchable(t *testing.T) {
	_, control := startDaemon(t, supportDir(t), &countingBridge{})
	plain := control.mustCall("clients.create", map[string]any{"name": "reader", "grants": []string{"icloud_drive"}})
	if client, _ := plain["client"].(map[string]any); client["icloud_drive_write"] != nil {
		t.Fatalf("a new client may change files: %#v", client["icloud_drive_write"])
	}
	created := control.mustCall("clients.create", map[string]any{"name": "writer", "grants": []string{"icloud_drive"}, "icloud_drive_write": true})
	client, _ := created["client"].(map[string]any)
	id, _ := client["id"].(string)
	if client["icloud_drive_write"] != true {
		t.Fatalf("created client = %#v", client)
	}
	off := control.mustCall("clients.icloud_drive_write", map[string]any{"id": id, "enabled": false})
	if off["icloud_drive_write"] != nil {
		t.Fatalf("after switching off = %#v", off["icloud_drive_write"])
	}
	on := control.mustCall("clients.icloud_drive_write", map[string]any{"id": id, "enabled": true})
	if on["icloud_drive_write"] != true {
		t.Fatalf("after switching on = %#v", on["icloud_drive_write"])
	}
	if _, failure := control.call("clients.icloud_drive_write", map[string]any{"id": "missing", "enabled": true}); failure == nil || failure["code"] != "not_found" {
		t.Fatalf("unknown client: %v", failure)
	}
}

func TestClientICloudDriveShareIsOptInAndSwitchable(t *testing.T) {
	_, control := startDaemon(t, supportDir(t), &countingBridge{})
	plain := control.mustCall("clients.create", map[string]any{"name": "reader", "grants": []string{"icloud_drive"}, "icloud_drive_write": true})
	if client, _ := plain["client"].(map[string]any); client["icloud_drive_share"] != nil {
		t.Fatalf("changes imply public sharing: %#v", client["icloud_drive_share"])
	}
	created := control.mustCall("clients.create", map[string]any{"name": "sharer", "grants": []string{"icloud_drive"}, "icloud_drive_share": true})
	client, _ := created["client"].(map[string]any)
	id, _ := client["id"].(string)
	if client["icloud_drive_share"] != true || client["icloud_drive_write"] != nil {
		t.Fatalf("created client = %#v", client)
	}
	off := control.mustCall("clients.icloud_drive_share", map[string]any{"id": id, "enabled": false})
	if off["icloud_drive_share"] != nil {
		t.Fatalf("after switching off = %#v", off["icloud_drive_share"])
	}
	on := control.mustCall("clients.icloud_drive_share", map[string]any{"id": id, "enabled": true})
	if on["icloud_drive_share"] != true {
		t.Fatalf("after switching on = %#v", on["icloud_drive_share"])
	}
	if _, failure := control.call("clients.icloud_drive_share", map[string]any{"id": "missing", "enabled": true}); failure == nil || failure["code"] != "not_found" {
		t.Fatalf("unknown client: %v", failure)
	}
}

func TestSecondEngineCannotOpenTheSameSupportDirectory(t *testing.T) {
	dir := supportDir(t)
	startDaemon(t, dir, &countingBridge{})
	if _, err := Open(Options{SupportDir: dir, Bridge: &countingBridge{}}); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second open: %v", err)
	}
}

func TestSupportDirectoryMustBePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Options{SupportDir: dir, Bridge: &countingBridge{}}); err == nil {
		t.Fatal("a shared support directory must be refused")
	}
}

func TestLocalPortChangeAppliesLiveAndUpdatesRuntimeFile(t *testing.T) {
	dir := supportDir(t)
	_, control := startDaemon(t, dir, &countingBridge{})
	created := control.mustCall("clients.create", map[string]any{"name": "a"})
	key, _ := created["api_key"].(string)
	oldURL := localURL(t, control)
	port := freePort(t)
	control.mustCall("settings.update", map[string]any{"local_port": port})
	newURL := localURL(t, control)
	if !strings.Contains(newURL, fmt.Sprintf(":%d/", port)) {
		t.Fatalf("new URL %s", newURL)
	}
	if status, _ := mcpPost(t, http.DefaultClient, newURL, key, "tools/list", map[string]any{}); status != http.StatusOK {
		t.Fatalf("new port: %d", status)
	}
	if _, err := http.Post(oldURL, "application/json", strings.NewReader("{}")); err == nil {
		t.Fatal("old port still accepts connections")
	}
	var runtime runtimeInfo
	data, _ := os.ReadFile(filepath.Join(dir, "runtime.json"))
	if err := json.Unmarshal(data, &runtime); err != nil || runtime.LocalURL != newURL {
		t.Fatalf("runtime.json = %s", data)
	}
	if config, err := loadConfig(filepath.Join(dir, "config.json")); err != nil || config.LocalPort != port {
		t.Fatalf("persisted port = %d (%v)", config.LocalPort, err)
	}

	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	busy := blocker.Addr().(*net.TCPAddr).Port
	if _, failure := control.call("settings.update", map[string]any{"local_port": busy}); failure == nil || failure["code"] != "port_unavailable" {
		t.Fatalf("busy port: %v", failure)
	}
	if status, _ := mcpPost(t, http.DefaultClient, newURL, key, "tools/list", map[string]any{}); status != http.StatusOK {
		t.Fatalf("listener not restored after failed rebind: %d", status)
	}
}

// lanAddress returns a non-loopback address assigned to this machine.
func lanAddress(t *testing.T) netip.Addr {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, candidate := range addrs {
		prefix, err := netip.ParsePrefix(candidate.String())
		if err != nil {
			continue
		}
		addr := prefix.Addr()
		if addr.Is4() && !addr.IsLoopback() && !addr.IsLinkLocalUnicast() {
			return addr
		}
	}
	t.Skip("no non-loopback IPv4 address on this machine")
	return netip.Addr{}
}

func TestPrivateNetworkListenerEnforcesAllowlistTLSAndAuth(t *testing.T) {
	address := lanAddress(t)
	_, control := startDaemon(t, supportDir(t), &countingBridge{})
	control.mustCall("integrations.set", map[string]any{"integration": "contacts", "enabled": true})
	created := control.mustCall("clients.create", map[string]any{"name": "lan", "grants": []string{"contacts"}})
	key, _ := created["api_key"].(string)
	port := freePort(t)
	network := map[string]any{"enabled": true, "address": address.String(), "port": port, "allowlist": []string{"203.0.113.0/24"}}
	control.mustCall("settings.update", map[string]any{"network": network})
	status := control.mustCall("status", nil)
	listener, _ := status["network"].(map[string]any)
	endpoint, _ := listener["url"].(string)
	fingerprint, _ := listener["certificate_sha256"].(string)
	if !strings.HasPrefix(endpoint, "https://") || fingerprint == "" {
		t.Fatalf("network status = %v", listener)
	}
	insecure := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if code, _ := mcpPost(t, insecure, endpoint, key, "tools/list", map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("source outside allowlist: %d", code)
	}

	network["allowlist"] = []string{address.String() + "/32"}
	control.mustCall("settings.update", map[string]any{"network": network})
	if code, _ := mcpPost(t, insecure, endpoint, "", "tools/list", map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("allowlisted source without key: %d", code)
	}
	code, response := mcpPost(t, insecure, endpoint, key, "tools/list", map[string]any{})
	if code != http.StatusOK || !contains(toolNames(response), "contacts_search") {
		t.Fatalf("allowlisted source with key: %d", code)
	}
	plain := strings.Replace(endpoint, "https://", "http://", 1)
	if resp, err := http.Post(plain, "application/json", strings.NewReader("{}")); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("plain HTTP must not be served on the TLS listener")
		}
	}

	network["enabled"] = false
	control.mustCall("settings.update", map[string]any{"network": network})
	if _, err := insecure.Post(endpoint, "application/json", strings.NewReader("{}")); err == nil {
		t.Fatal("network listener still running after disable")
	}
}
