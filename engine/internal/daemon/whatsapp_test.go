package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
)

// whatsappBridge reports whether WhatsApp for Mac is installed and records data reads.
type whatsappBridge struct {
	installed atomic.Bool
	mu        sync.Mutex
	reads     []string
}

func (b *whatsappBridge) Call(_ context.Context, op string, _ any, out any, _ ...native.Option) error {
	if op == "whatsapp.status" {
		return json.Unmarshal([]byte(fmt.Sprintf(`{"installed":%t}`, b.installed.Load())), out)
	}
	b.mu.Lock()
	b.reads = append(b.reads, op)
	b.mu.Unlock()
	return json.Unmarshal([]byte(`{"items":[],"has_more":false}`), out)
}

func (b *whatsappBridge) readCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.reads)
}

func TestWhatsAppFollowsWhetherTheAppIsInstalled(t *testing.T) {
	bridge := &whatsappBridge{}
	d, control := startDaemon(t, supportDir(t), bridge)
	endpoint := localURL(t, control)
	var authChanges atomic.Int32
	d.OnAuthorizationChanged(func() { authChanges.Add(1) })

	_, failure := control.call("integrations.set", map[string]any{"integration": "whatsapp", "enabled": true})
	if failure == nil || failure["code"] != "source_unavailable" {
		t.Fatalf("enabling without WhatsApp installed = %v", failure)
	}
	if enabled, _ := d.store.IntegrationEnabled(identity.WhatsApp); enabled {
		t.Fatal("WhatsApp was turned on while not installed")
	}

	bridge.installed.Store(true)
	control.mustCall("integrations.set", map[string]any{"integration": "whatsapp", "enabled": true})
	control.mustCall("integrations.set", map[string]any{"integration": "contacts", "enabled": true})
	created := control.mustCall("clients.create", map[string]any{"name": "Assistant", "grants": []string{"whatsapp", "contacts"}})
	key, _ := created["api_key"].(string)
	if access := d.store.Clients()[0].Access(identity.WhatsApp); access != identity.AccessReadOnly {
		t.Fatalf("new WhatsApp grant access = %s, want read_only", access)
	}
	_, response := mcpPost(t, http.DefaultClient, endpoint, key, "tools/list", map[string]any{})
	if names := toolNames(response); !contains(names, "whatsapp_get_unread") || !contains(names, "contacts_search") {
		t.Fatalf("installed tools = %v", names)
	}
	mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{"name": "whatsapp_get_unread", "arguments": map[string]any{}})
	if bridge.readCount() != 1 {
		t.Fatalf("installed WhatsApp reads = %d", bridge.readCount())
	}

	// WhatsApp is removed; the cached answer expires.
	changesBefore := authChanges.Load()
	bridge.installed.Store(false)
	d.apps.mu.Lock()
	d.apps.checkedAt = time.Time{}
	d.apps.mu.Unlock()
	_, response = mcpPost(t, http.DefaultClient, endpoint, key, "tools/call", map[string]any{"name": "whatsapp_get_unread", "arguments": map[string]any{}})
	result, _ := response["result"].(map[string]any)
	if result["isError"] != true || !jsonContains(result, "WhatsApp for Mac isn't installed") {
		t.Fatalf("call after removal = %v", response)
	}
	if bridge.readCount() != 1 {
		t.Fatal("WhatsApp data was read after the app was removed")
	}
	if enabled, _ := d.store.IntegrationEnabled(identity.WhatsApp); enabled {
		t.Fatal("WhatsApp stayed on after the app was removed")
	}
	// Turning it off automatically has the same follow-up as the owner doing
	// it, so webhook deliveries queued for WhatsApp are cancelled.
	for deadline := time.Now().Add(3 * time.Second); authChanges.Load() == changesBefore; {
		if time.Now().After(deadline) {
			t.Fatal("authorization listeners were not told WhatsApp was turned off")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, response = mcpPost(t, http.DefaultClient, endpoint, key, "tools/list", map[string]any{})
	if names := toolNames(response); contains(names, "whatsapp_get_unread") || !contains(names, "contacts_search") {
		t.Fatalf("tools after removal = %v", names)
	}
}

func jsonContains(value any, text string) bool {
	raw, _ := json.Marshal(value)
	return strings.Contains(string(raw), text)
}

// sendBridge answers the WhatsApp send ops and records what it was asked to send.
type sendBridge struct {
	mu   sync.Mutex
	sent []map[string]any
}

func (b *sendBridge) Call(_ context.Context, op string, params any, out any, _ ...native.Option) error {
	switch op {
	case "whatsapp.send":
		b.mu.Lock()
		b.sent = append(b.sent, params.(map[string]any))
		b.mu.Unlock()
		return json.Unmarshal([]byte(`{"status":"accepted_locally","duration_ms":3000,"recorded_locally":true}`), out)
	case "whatsapp.send_status":
		return json.Unmarshal([]byte(`{"shortcut":"installed","count":1}`), out)
	}
	return json.Unmarshal([]byte(`{}`), out)
}

func TestWhatsAppSendControlOps(t *testing.T) {
	bridge := &sendBridge{}
	_, control := startDaemon(t, supportDir(t), bridge)
	status := control.mustCall("status", nil)
	send, _ := status["services"].(map[string]any)["whatsapp_send"].(map[string]any)
	if send["shortcut"] != "unknown" || send["needs_approval"] != false {
		t.Fatalf("initial send status = %v", send)
	}
	if refreshed := control.mustCall("whatsapp.send_status", map[string]any{"refresh": true}); refreshed["shortcut"] != "installed" {
		t.Fatalf("refreshed = %v", refreshed)
	}
	if result := control.mustCall("whatsapp.send_test", map[string]any{"phone": "+15550100077"}); result["status"] != "accepted_locally" {
		t.Fatalf("test send = %v", result)
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if len(bridge.sent) != 1 || bridge.sent[0]["phone"] != "+15550100077" || !strings.HasPrefix(bridge.sent[0]["text"].(string), "Footbridge test message") {
		t.Fatalf("sent = %v", bridge.sent)
	}
	if _, failure := control.call("whatsapp.send_test", map[string]any{"phone": "+15550100077"}); failure == nil || failure["code"] != "rate_limited" {
		t.Fatalf("second test send = %v", failure)
	}
}
