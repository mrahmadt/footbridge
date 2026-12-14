package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type echoInput struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

type fakeUI map[string]UIResource

func (f fakeUI) Lookup(uri string) (UIResource, bool) {
	r, ok := f[uri]
	return r, ok
}

type harness struct {
	store    *identity.Store
	endpoint string
	calls    map[string]int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "support")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := identity.OpenStore(filepath.Join(dir, "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{store: store, calls: map[string]int{}}
	registry := tools.NewRegistry()
	for _, spec := range []tools.Spec{
		{Name: "contacts_search", Integration: identity.Contacts, Title: "Search contacts", Description: "Search contacts", ReadOnly: true},
		{Name: "mail_search_messages", Integration: identity.Mail, Title: "Search mail", Description: "Search mail", ReadOnly: true, UIResource: "ui://footbridge/mail.html"},
		{Name: "mail_update_read_state", Integration: identity.Mail, Title: "Mark mail read", Description: "Change read state"},
	} {
		name := spec.Name
		registry.Register(tools.New(spec, func(_ context.Context, call tools.Call, in echoInput) (any, error) {
			h.calls[name]++
			return map[string]any{"query": in.Query, "client": call.Client.ID}, nil
		}))
	}
	for _, integration := range []identity.Integration{identity.Contacts, identity.Mail} {
		if err := store.SetIntegrationEnabled(integration, true); err != nil {
			t.Fatal(err)
		}
	}
	server := &Server{
		Store:    store,
		Executor: &tools.Executor{Registry: registry, Store: store},
		UI: fakeUI{"ui://footbridge/mail.html": {
			URI: "ui://footbridge/mail.html", Name: "mail", Integration: identity.Mail, HTML: "<!doctype html><title>m</title>",
		}},
	}
	httpServer := httptest.NewServer(server.HTTPHandler(HTTPOptions{Auth: StoreAuth{store}, Via: "local"}))
	t.Cleanup(httpServer.Close)
	h.endpoint = httpServer.URL
	return h
}

func TestAccessLevelsFilterDiscoveryAndEnforceDirectAndDispatchedWrites(t *testing.T) {
	for _, lowContext := range []bool{false, true} {
		t.Run(fmt.Sprint(lowContext), func(t *testing.T) {
			h := newHarness(t)
			client, key := h.client(t, identity.Mail)
			if err := h.store.SetClientPreferences(client.ID, identity.InteractiveUIInherit, lowContext); err != nil {
				t.Fatal(err)
			}
			call := func(name string) map[string]any {
				params := map[string]any{"name": name, "arguments": map[string]any{"query": "message"}}
				if lowContext {
					params = map[string]any{"name": dispatchToolName, "arguments": map[string]any{"tool": name, "arguments": params["arguments"]}}
				}
				_, resp := rpc(t, h.endpoint, key, "tools/call", params)
				return resp
			}
			for _, access := range []identity.AccessLevel{identity.AccessReadOnly, identity.AccessFull, identity.AccessReadOnly, identity.AccessOff} {
				if err := h.store.SetAccess(client.ID, identity.Mail, access); err != nil {
					t.Fatal(err)
				}
				var names []string
				if lowContext {
					_, resp := rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": discoverToolName, "arguments": map[string]any{}})
					_, structured := callResult(t, resp)
					for _, item := range structured["tools"].([]any) {
						names = append(names, item.(map[string]any)["name"].(string))
					}
				} else {
					_, resp := rpc(t, h.endpoint, key, "tools/list", map[string]any{})
					names = toolNames(t, resp)
				}
				if slices.Contains(names, "mail_update_read_state") != (access == identity.AccessFull) ||
					slices.Contains(names, "mail_search_messages") != (access != identity.AccessOff) {
					t.Fatalf("%s discovery = %v", access, names)
				}
				isErr, structured := callResult(t, call("mail_update_read_state"))
				want := ""
				if access == identity.AccessReadOnly {
					want = string(tools.CodeReadOnly)
				} else if access == identity.AccessOff {
					want = string(tools.CodeIntegrationDenied)
				}
				if isErr != (want != "") || errorCode(structured) != want {
					t.Fatalf("%s write = %v", access, structured)
				}
				isErr, _ = callResult(t, call("mail_search_messages"))
				if isErr != (access == identity.AccessOff) {
					t.Fatalf("%s read failed = %v", access, isErr)
				}
			}
			if h.calls["mail_update_read_state"] != 1 {
				t.Fatalf("write handler ran %d times", h.calls["mail_update_read_state"])
			}
		})
	}
}

func (h *harness) client(t *testing.T, grants ...identity.Integration) (identity.Client, string) {
	t.Helper()
	client, key, err := h.store.CreateClient("client")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		if err := h.store.SetGrant(client.ID, g, true); err != nil {
			t.Fatal(err)
		}
	}
	return client, key
}

func rpc(t *testing.T, endpoint, key, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded
}

func toolNames(t *testing.T, response map[string]any) []string {
	t.Helper()
	result, _ := response["result"].(map[string]any)
	list, _ := result["tools"].([]any)
	names := []string{}
	for _, item := range list {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	sort.Strings(names)
	return names
}

func callResult(t *testing.T, response map[string]any) (bool, map[string]any) {
	t.Helper()
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result in %v", response)
	}
	isError, _ := result["isError"].(bool)
	structured, _ := result["structuredContent"].(map[string]any)
	return isError, structured
}

func errorCode(structured map[string]any) string {
	e, _ := structured["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func TestDiscoveryAndDirectCallsFollowGrants(t *testing.T) {
	h := newHarness(t)
	_, key := h.client(t, identity.Contacts)

	_, listed := rpc(t, h.endpoint, key, "tools/list", map[string]any{})
	if got := toolNames(t, listed); strings.Join(got, ",") != "contacts_search" {
		t.Fatalf("tools = %v", got)
	}
	_, resp := rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "mail_search_messages", "arguments": map[string]any{"query": "x"}})
	if isErr, structured := callResult(t, resp); !isErr || errorCode(structured) != "integration_disabled" {
		t.Fatalf("hidden tool call must be an explicit denial: %v", resp)
	}
	if h.calls["mail_search_messages"] != 0 {
		t.Fatal("denied tool handler ran")
	}
	_, resp = rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "contacts_search", "arguments": map[string]any{"query": "ada"}})
	if isErr, structured := callResult(t, resp); isErr || structured["query"] != "ada" {
		t.Fatalf("allowed call = %v", resp)
	}
}

func TestGlobalDisableOverridesGrant(t *testing.T) {
	h := newHarness(t)
	_, key := h.client(t, identity.Contacts)
	if err := h.store.SetIntegrationEnabled(identity.Contacts, false); err != nil {
		t.Fatal(err)
	}
	_, listed := rpc(t, h.endpoint, key, "tools/list", map[string]any{})
	if got := toolNames(t, listed); len(got) != 0 {
		t.Fatalf("tools = %v", got)
	}
}

func TestInvalidInputIsStructuredError(t *testing.T) {
	h := newHarness(t)
	_, key := h.client(t, identity.Contacts)
	_, resp := rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "contacts_search", "arguments": map[string]any{"query": "a", "bogus": 1}})
	isErr, structured := callResult(t, resp)
	if !isErr || errorCode(structured) != string(tools.CodeInvalidInput) {
		t.Fatalf("response = %v", resp)
	}
}

func TestLowContextDispatchEnforcesGrants(t *testing.T) {
	h := newHarness(t)
	client, key := h.client(t, identity.Contacts)
	if err := h.store.SetClientPreferences(client.ID, identity.InteractiveUIInherit, true); err != nil {
		t.Fatal(err)
	}
	_, listed := rpc(t, h.endpoint, key, "tools/list", map[string]any{})
	if got := strings.Join(toolNames(t, listed), ","); got != "footbridge_discover,footbridge_dispatch" {
		t.Fatalf("tools = %v", got)
	}
	_, resp := rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "footbridge_discover", "arguments": map[string]any{"names": []string{"*"}}})
	_, structured := callResult(t, resp)
	found, _ := structured["tools"].([]any)
	if len(found) != 1 || found[0].(map[string]any)["name"] != "contacts_search" || found[0].(map[string]any)["input_schema"] == nil {
		t.Fatalf("discover = %v", structured)
	}
	_, resp = rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "footbridge_dispatch", "arguments": map[string]any{"tool": "mail_search_messages", "arguments": map[string]any{"query": "x"}}})
	isErr, structured := callResult(t, resp)
	if !isErr || errorCode(structured) != string(tools.CodeIntegrationDenied) || h.calls["mail_search_messages"] != 0 {
		t.Fatalf("dispatch to denied tool = %v", resp)
	}
	_, resp = rpc(t, h.endpoint, key, "tools/call", map[string]any{"name": "footbridge_dispatch", "arguments": map[string]any{"tool": "contacts_search", "arguments": map[string]any{"query": "ada"}}})
	if isErr, structured := callResult(t, resp); isErr || structured["query"] != "ada" {
		t.Fatalf("dispatch = %v", resp)
	}
}

func TestInteractiveResourcesRequireGrantAndPreference(t *testing.T) {
	h := newHarness(t)
	mailClient, mailKey := h.client(t, identity.Mail)
	_, contactsKey := h.client(t, identity.Contacts)

	_, listed := rpc(t, h.endpoint, mailKey, "tools/list", map[string]any{})
	tools := listed["result"].(map[string]any)["tools"].([]any)
	meta, _ := tools[0].(map[string]any)["_meta"].(map[string]any)
	ui, _ := meta["ui"].(map[string]any)
	if ui["resourceUri"] != "ui://footbridge/mail.html" {
		t.Fatalf("tool meta = %v", tools[0])
	}
	_, read := rpc(t, h.endpoint, mailKey, "resources/read", map[string]any{"uri": "ui://footbridge/mail.html"})
	contents := read["result"].(map[string]any)["contents"].([]any)
	if contents[0].(map[string]any)["mimeType"] != "text/html;profile=mcp-app" {
		t.Fatalf("read = %v", read)
	}
	_, denied := rpc(t, h.endpoint, contactsKey, "resources/read", map[string]any{"uri": "ui://footbridge/mail.html"})
	if denied["error"] == nil {
		t.Fatalf("contacts client read mail UI: %v", denied)
	}
	if err := h.store.SetClientPreferences(mailClient.ID, identity.InteractiveUIOff, false); err != nil {
		t.Fatal(err)
	}
	_, listed = rpc(t, h.endpoint, mailKey, "tools/list", map[string]any{})
	tools = listed["result"].(map[string]any)["tools"].([]any)
	if _, has := tools[0].(map[string]any)["_meta"]; has {
		t.Fatalf("UI meta present with UI off: %v", tools[0])
	}
}

func TestRevokedRotatedAndMissingCredentialsAreRejected(t *testing.T) {
	h := newHarness(t)
	client, key := h.client(t, identity.Contacts)
	if status, _ := rpc(t, h.endpoint, "", "tools/list", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d", status)
	}
	newKey, err := h.store.RotateCredential(client.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := rpc(t, h.endpoint, key, "tools/list", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("rotated key status = %d", status)
	}
	if status, _ := rpc(t, h.endpoint, newKey, "tools/list", map[string]any{}); status != http.StatusOK {
		t.Fatalf("new key status = %d", status)
	}
	if err := h.store.RevokeCredential(client.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := rpc(t, h.endpoint, newKey, "tools/list", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d", status)
	}
}

func TestOriginAndHostGuards(t *testing.T) {
	h := newHarness(t)
	_, key := h.client(t, identity.Contacts)
	req, _ := http.NewRequest(http.MethodPost, h.endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d", resp.StatusCode)
	}
	if HostAllowed("attacker.example:8080", nil) || !HostAllowed("127.0.0.1:9000", nil) || !HostAllowed("[::1]:9000", nil) {
		t.Fatal("host guard misclassified")
	}
	if !HostAllowed("mac.tailnet.ts.net", []string{"mac.tailnet.ts.net"}) {
		t.Fatal("configured host rejected")
	}
}

func TestSplitImageMovesOnlyWebImages(t *testing.T) {
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))
	reduced, image := splitImage(json.RawMessage(`{"name":"chart.png","kind":"image","mime_type":"image/png","base64":"` + png + `"}`))
	if image == nil || image.MIMEType != "image/png" || string(image.Data) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("top-level image not split: %+v", image)
	}
	if strings.Contains(string(reduced), png) || !strings.Contains(string(reduced), "returned as image content") || !strings.Contains(string(reduced), "chart.png") {
		t.Fatalf("reduced = %s", reduced)
	}

	reduced, image = splitImage(json.RawMessage(`{"shortcut":{"id":"s"},"output":{"kind":"image","mime_type":"image/jpeg","base64":"` + png + `"}}`))
	if image == nil || image.MIMEType != "image/jpeg" || strings.Contains(string(reduced), png) || !strings.Contains(string(reduced), `"shortcut"`) {
		t.Fatalf("nested output image not split: %s %+v", reduced, image)
	}

	for _, raw := range []string{
		`{"kind":"image","mime_type":"image/tiff","base64":"` + png + `"}`,
		`{"kind":"image","mime_type":"image/png","base64":"not base64!"}`,
		`{"kind":"text","mime_type":"image/png","base64":"` + png + `"}`,
		`["not","an","object"]`,
	} {
		out, image := splitImage(json.RawMessage(raw))
		if image != nil || string(out) != raw {
			t.Errorf("%s: should be unchanged, got %s %+v", raw, out, image)
		}
	}
}
