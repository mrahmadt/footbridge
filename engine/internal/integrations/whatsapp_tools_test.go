package integrations

import (
	"strings"
	"testing"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func TestWhatsAppToolsValidateLookupsBeforeTheBridge(t *testing.T) {
	h := newHarness(t, nil)
	for name, args := range map[string]map[string]any{
		"no lookup":            {},
		"two lookups":          {"chat_id": "123@g.us", "group_name": "Family"},
		"unread with a date":   {"group_name": "Family", "unread_only": true, "after": "2026-03-01"},
		"oversized group name": {"group_name": strings.Repeat("x", 300)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.run(t, "whatsapp_get_chat", args)
			wantCode(t, err, tools.CodeInvalidInput)
		})
	}
	_, err := h.run(t, "whatsapp_search_messages", map[string]any{"phone": "+15550101234", "contact": "Sam"})
	wantCode(t, err, tools.CodeInvalidInput)
	if h.bridge.count() != 0 {
		t.Fatal("invalid input reached the native bridge")
	}
}

func TestWhatsAppToolsPassBoundedParameters(t *testing.T) {
	h := newHarness(t, nil)
	out, err := h.run(t, "whatsapp_get_chat", map[string]any{"group_name": " Family ", "unread_only": true})
	mustOK(t, out, err)
	call := h.bridge.last(t)
	if call.op != "whatsapp.get_chat" || call.params["group_name"] != "Family" || call.params["unread_only"] != true ||
		call.params["max_text_chars"] != float64(4000) || call.params["limit"] != float64(50) {
		t.Fatalf("get_chat call = %#v", call)
	}

	out, err = h.run(t, "whatsapp_get_unread", map[string]any{"include_groups": false})
	mustOK(t, out, err)
	call = h.bridge.last(t)
	if call.op != "whatsapp.get_unread" || call.params["include_groups"] != false || call.params["per_chat_limit"] != float64(20) ||
		call.params["max_text_chars"] != float64(1000) || call.params["limit"] != float64(20) {
		t.Fatalf("get_unread call = %#v", call)
	}
	_, err = h.run(t, "whatsapp_get_unread", map[string]any{"per_chat_limit": 201})
	wantCode(t, err, tools.CodeInvalidInput)

	out, err = h.run(t, "whatsapp_search_messages", map[string]any{"query": "موعد", "sender": "me"})
	mustOK(t, out, err)
	call = h.bridge.last(t)
	if call.op != "whatsapp.search_messages" || call.params["scan_limit"] != float64(20_000) || call.params["sender"] != "me" {
		t.Fatalf("search_messages call = %#v", call)
	}
}

func TestWhatsAppToolDescriptionsMarkTextAsUntrusted(t *testing.T) {
	h := newHarness(t, nil)
	found := 0
	for _, tool := range h.executor.Registry.All() {
		if tool.Integration != identity.WhatsApp {
			continue
		}
		if !tool.ReadOnly {
			if tool.Name != "whatsapp_send_message" {
				t.Errorf("%s is an unexpected WhatsApp tool that changes data", tool.Name)
			}
			continue
		}
		found++
		if !strings.HasSuffix(tool.Description, whatsappUntrusted) {
			t.Errorf("%s must end with the untrusted-text warning", tool.Name)
		}
	}
	if found != 4 {
		t.Fatalf("found %d WhatsApp read tools", found)
	}
}

func TestUnavailableWhatsAppIsHiddenAndRefusedWhileOthersWork(t *testing.T) {
	h := newHarness(t, nil)
	notInstalled := &tools.Error{Code: tools.CodeSourceUnavailable, Message: "WhatsApp for Mac isn't installed."}
	h.executor.Available = func(integration identity.Integration) error {
		if integration == identity.WhatsApp {
			return notInstalled
		}
		return nil
	}
	allowed, err := h.store.AuthorizedIntegrations(h.principal)
	if err != nil {
		t.Fatal(err)
	}
	client, err := h.store.VerifyPrincipal(h.principal)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range h.executor.Visible(allowed, client) {
		names = append(names, tool.Name)
	}
	listed := strings.Join(names, ",")
	if strings.Contains(listed, "whatsapp_") || !strings.Contains(listed, "messages_search_chats") {
		t.Fatalf("visible tools = %s", listed)
	}

	_, refused := h.run(t, "whatsapp_get_unread", map[string]any{})
	wantCode(t, refused, tools.CodeSourceUnavailable)
	if h.bridge.count() != 0 {
		t.Fatal("an unavailable integration reached the native bridge")
	}
	out, other := h.run(t, "messages_search_chats", map[string]any{})
	mustOK(t, out, other)
}

func TestWhatsAppRequiresTheClientsGrant(t *testing.T) {
	h := newHarness(t, nil)
	_, other := h.addClient(t, "Messages only", identity.Messages)
	_, err := h.runAs(t, other, "whatsapp_get_unread", map[string]any{})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if h.bridge.count() != 0 {
		t.Fatal("a client without the grant reached the native bridge")
	}
}
