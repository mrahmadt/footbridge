package webhooks

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// Synthetic chats; every name and number is made up.
const (
	waDirect = "15550100001@s.whatsapp.net"
	waGroup  = "120363000000000001@g.us"
)

var nextWhatsAppRow int64 = 5000

func waMessage(chatID, chatName, stanza string, at time.Time, kind, text string) wireWhatsApp {
	nextWhatsAppRow++
	item := wireWhatsApp{whatsappItem: whatsappItem{
		RowID: nextWhatsAppRow, MessageID: strconv.FormatInt(nextWhatsAppRow, 10), StanzaID: str(stanza),
		ChatID: str(chatID), ChatName: str(chatName), IsGroup: strings.HasSuffix(chatID, "@g.us"), Date: stamp(at), Kind: kind,
		Sender: &WhatsAppSender{Name: str("Sam Rivera"), Phone: str("+15550100001")},
	}}
	if text != "" {
		item.Text = str(text)
	}
	return item
}

func payloads(t *testing.T, reqs []recorded) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, req := range reqs {
		var payload map[string]any
		if err := json.Unmarshal(req.body, &payload); err != nil {
			t.Fatal(err)
		}
		data := payload["data"].(map[string]any)
		out[data["chat_id"].(string)] = payload
	}
	return out
}

func TestWhatsAppMessagesAreDeliveredWithTheirText(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	sub, _ := h.subscribe(identity.WhatsApp, rcv.srv.URL, map[string]any{"include_body": true})
	h.src.addWhatsApp(waMessage(waDirect, "Sam Rivera", "OLD", testStart.Add(-time.Minute), "text", "Before the subscription"))
	baselined(t, h, identity.WhatsApp)

	h.clock.Advance(5 * time.Second)
	now := h.clock.Now()
	// Stanza IDs repeat across chats, so the same one in two chats is two messages.
	h.src.addWhatsApp(waMessage(waDirect, "Sam Rivera", "3EB0A1", now, "text", "Running late"))
	h.src.addWhatsApp(waMessage(waGroup, "Family", "3EB0A1", now, "voice", "🎤 [Voice message, 0:07, not transcribed]"))
	// History WhatsApp syncs after linking arrives with new rows and old dates.
	h.src.addWhatsApp(waMessage(waGroup, "Family", "SYNCED", now.Add(-30*24*time.Hour), "text", "Old history"))
	h.poll(identity.WhatsApp)
	h.poll(identity.WhatsApp)

	got := h.deliveries(sub.ID)
	if len(got) != 2 {
		t.Fatalf("want 2 deliveries, got %d", len(got))
	}
	for _, d := range got {
		if d.EventType != TypeWhatsAppReceived {
			t.Fatalf("event type %s", d.EventType)
		}
	}
	h.deliver()
	byChat := payloads(t, rcv.got())
	direct, group := byChat[waDirect], byChat[waGroup]
	if direct == nil || group == nil {
		t.Fatalf("deliveries = %v", byChat)
	}
	if direct["event_type"] != TypeWhatsAppReceived || direct["source"].(map[string]any)["integration"] != "whatsapp" {
		t.Fatalf("direct payload = %v", direct)
	}
	data := direct["data"].(map[string]any)
	if data["chat_name"] != "Sam Rivera" || data["is_group"] != false || data["kind"] != "text" || data["body_state"] != "available" {
		t.Fatalf("direct data = %v", data)
	}
	if body := data["body"].(map[string]any); body["text"] != "Running late" {
		t.Fatalf("direct body = %v", body)
	}
	if sender := data["sender"].(map[string]any); sender["name"] != "Sam Rivera" || sender["phone"] != "+15550100001" {
		t.Fatalf("sender = %v", sender)
	}
	data = group["data"].(map[string]any)
	if data["is_group"] != true || data["kind"] != "voice" {
		t.Fatalf("group data = %v", data)
	}
	if body := data["body"].(map[string]any); !strings.HasPrefix(body["text"].(string), "🎤 ") {
		t.Fatalf("voice body = %v", body)
	}
	if n := h.svc.Status().Sources["whatsapp"].Skipped[skipHistorical]; n != 1 {
		t.Fatalf("historical skips = %d, want 1", n)
	}
}

func TestWhatsAppBodyIsWithheldOnceTheChatIsHidden(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	h.subscribe(identity.WhatsApp, rcv.srv.URL, map[string]any{"include_body": true})
	baselined(t, h, identity.WhatsApp)
	h.clock.Advance(5 * time.Second)
	msg := waMessage(waDirect, "Sam Rivera", "3EB0B2", h.clock.Now(), "text", "Private")
	h.src.addWhatsApp(msg)
	h.poll(identity.WhatsApp)

	// The owner locks the chat before the delivery is sent.
	h.src.hideWhatsApp(msg.RowID)
	h.deliver()
	reqs := rcv.got()
	if len(reqs) != 1 {
		t.Fatalf("want 1 delivery, got %d", len(reqs))
	}
	data := payloads(t, reqs)[waDirect]["data"].(map[string]any)
	if data["body_state"] != "unavailable" || data["body"] != nil {
		t.Fatalf("data = %v", data)
	}
}

func TestWhatsAppChatFiltersAndOptions(t *testing.T) {
	h := newHarness(t)
	h.src.waChats = []map[string]any{
		{"chat_id": waGroup, "name": "Family", "kind": "group"},
		{"chat_id": waDirect, "name": "Sam Rivera", "kind": "direct", "phone": "+15550100001", "archived": true},
	}
	raw, _ := json.Marshal(map[string]any{"integration": "whatsapp"})
	out, err := h.svc.opFilterOptions(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	chats := out.(FilterOptions).Chats
	if len(chats) != 2 || chats[0].ID != waGroup || chats[0].Detail != "Group" || chats[1].Detail != "+15550100001 · Archived" {
		t.Fatalf("chats = %+v", chats)
	}

	if _, err := h.call(h.svc.opCreate, map[string]any{
		"client_id": "c1", "integration": "whatsapp", "name": "Bad", "url": "https://hooks.example.net/in",
		"filter": map[string]any{"mailboxes": []string{"INBOX"}},
	}); err == nil {
		t.Fatal("a Mail filter was accepted for WhatsApp")
	}
	sub, _ := h.subscribe(identity.WhatsApp, "https://hooks.example.net/family", map[string]any{"filter": map[string]any{"chat_ids": []string{chats[0].ID}}})
	baselined(t, h, identity.WhatsApp)
	h.clock.Advance(5 * time.Second)
	h.src.addWhatsApp(waMessage(waDirect, "Sam Rivera", "A1", h.clock.Now(), "text", ""))
	h.src.addWhatsApp(waMessage(waGroup, "Family", "A2", h.clock.Now(), "text", ""))
	h.poll(identity.WhatsApp)
	if got := h.deliveries(sub.ID); len(got) != 1 || eventData(t, h, got[0])["chat_id"] != waGroup {
		t.Fatalf("chat filter matched %d deliveries", len(got))
	}
}
