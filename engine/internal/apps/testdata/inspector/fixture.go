//go:build ignore

// Build explicitly for a host test. Run in an empty private work directory.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/apps"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type obj = map[string]any

type source struct {
	mu        sync.Mutex
	read      bool
	completed bool
}

const (
	groupID  = "120363000000000001@g.us"
	friendID = "15550000001@s.whatsapp.net"
)

// whatsapp answers the WhatsApp operations with synthetic chats. Nothing here reads or sends real messages.
func whatsapp(op string, p map[string]any, result obj) bool {
	group := obj{"chat_id": groupID, "name": "Synthetic group", "kind": "group", "last_message_at": "2026-12-10T09:21:00Z", "unread_count": 3, "marked_unread": false, "archived": false, "has_photo": false, "is_member": true}
	friend := obj{"chat_id": friendID, "name": "Synthetic friend", "kind": "direct", "phone": "+15550000001", "last_message_at": "2026-12-09T18:00:00Z", "unread_count": 0, "marked_unread": true, "archived": false, "has_photo": true}
	member := obj{"name": "Fixture member", "phone": "+15550000002"}
	unread := []obj{
		{"message_id": "9003", "chat_id": groupID, "date": "2026-12-10T09:21:00Z", "is_from_me": false, "sender": member, "kind": "voice", "text": "🎤 Synthetic voice transcript", "text_truncated": false, "duration_seconds": 18, "transcript_status": "ok", "transcript_language": "en-US", "media": obj{"mime_type": "audio/ogg", "size_bytes": 9000, "downloaded": true}},
		{"message_id": "9002", "chat_id": groupID, "date": "2026-12-10T09:20:00Z", "is_from_me": false, "sender": member, "kind": "image", "text": "Synthetic caption", "text_truncated": false, "media": obj{"mime_type": "image/jpeg", "size_bytes": 50000, "downloaded": true}},
		{"message_id": "9001", "chat_id": groupID, "date": "2026-12-10T09:12:00Z", "is_from_me": false, "sender": member, "kind": "text", "text": "Synthetic unread text", "text_truncated": false},
	}
	history := []obj{
		{"message_id": "8003", "chat_id": friendID, "date": "2026-12-09T18:00:00Z", "is_from_me": false, "kind": "text", "text": "Synthetic newer text", "text_truncated": false},
		{"message_id": "8002", "chat_id": friendID, "date": "2026-12-09T17:30:00Z", "is_from_me": true, "kind": "text", "text": "Synthetic middle text", "text_truncated": false},
		{"message_id": "8001", "chat_id": friendID, "date": "2026-12-08T08:00:00Z", "is_from_me": false, "kind": "text", "text": "Synthetic older text", "text_truncated": false},
	}
	switch {
	case op == "whatsapp.send_status":
		result["shortcut"] = "installed"
	case op == "whatsapp.get_unread":
		group["messages"], group["unread_returned"] = unread, 3
		friend["messages"], friend["unread_returned"], friend["latest_message"] = []obj{}, 0, history[0]
		result["items"], result["has_more"], result["unread_chats"] = []obj{group, friend}, false, 2
	case op == "whatsapp.search_chats":
		result["items"], result["has_more"] = []obj{group, friend}, false
	case op == "whatsapp.get_chat" && p["chat_id"] == friendID:
		items := history
		if before, ok := p["before"].(string); ok {
			cut, err := time.Parse(time.RFC3339, before)
			if err != nil {
				return false
			}
			items = nil
			for _, m := range history {
				if at, _ := time.Parse(time.RFC3339, m["date"].(string)); at.Before(cut) {
					items = append(items, m)
				}
			}
		}
		offset, limit := p["offset"].(int), p["limit"].(int)
		end := min(len(items), offset+limit)
		result["chat"], result["order"] = friend, "newest_first"
		result["items"], result["has_more"] = items[min(offset, end):end], len(items) > end
	case op == "whatsapp.get_attachment" && (p["message_id"] == "9002" || p["avatar_of"] == friendID):
		result["kind"], result["mime_type"], result["base64"] = "image", "image/png", picture()
	case op == "whatsapp.send" && p["chat_id"] == friendID && p["text"] == "Synthetic reply":
		result["status"], result["recorded_locally"], result["message_id"], result["known_recipient"] = "accepted_locally", true, "8004", true
		result["recipient"], result["duration_ms"] = obj{"kind": "direct", "chat_id": friendID, "name": "Synthetic friend", "phone": "+15550000001"}, 800
	default:
		return false
	}
	return true
}

// picture is a small generated PNG, so the photo path is exercised without a real image.
func picture() string {
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for x := range 64 {
		for y := range 48 {
			img.Set(x, y, color.RGBA{uint8(40 + 3*x), uint8(90 + 2*y), 150, 255})
		}
	}
	var buf bytes.Buffer
	must(png.Encode(&buf, img))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (s *source) Call(_ context.Context, op string, input, output any, _ ...native.Option) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := input.(map[string]any)
	ids, _ := p["message_ids"].([]int64)
	targetMessage := slices.Equal(ids, []int64{41})
	msg := obj{"message_id": 41, "subject": "Synthetic dispatch", "snippet": "Mail preview", "from": obj{"name": "Fixture sender"}, "read": s.read}
	event := obj{"title": "Synthetic appointment", "event_id": "event-41", "start": "2026-12-10T12:00:00Z", "end": "2026-12-10T13:00:00Z", "is_recurring": true, "occurrence_start": "2026-12-10T12:00:00Z", "calendar_title": "Fixture calendar", "location": "Fixture room"}
	note := obj{"title": "Synthetic notebook", "note_id": "note-41", "folder": "Fixture folder", "snippet": "Note preview"}
	r := obj{"title": "Synthetic errand", "reminder_id": "reminder-41", "list_title": "Fixture inbox", "completed": s.completed}
	result := obj{}
	switch {
	case op == "mail.search":
		result["items"] = []obj{msg}
	case op == "mail.get" && targetMessage:
		msg["source"] = "Subject: Synthetic dispatch\r\nContent-Type: text/plain\r\n\r\nMail body from fixture"
		result["items"] = []obj{msg}
	case op == "mail.mutate" && p["action"] == "read" && targetMessage:
		// The attempted reversal simulates a per-item native failure.
		status := "failed"
		if p["value"] == true {
			s.read, status = true, "ok"
		}
		result["items"] = []obj{{"message_id": 41, "status": status}}
	case op == "mail.open" && p["message_id"] == int64(41):
		result["opened"] = true
	case op == "calendar.search_events":
		result["items"] = []obj{event}
	case op == "calendar.open_event" && p["event_id"] == event["event_id"] && p["occurrence_start"] == event["occurrence_start"]:
		result["opened"] = true
	case op == "notes.search":
		result["items"] = []obj{note}
	case op == "notes.read" && p["note_id"] == note["note_id"]:
		note["plaintext"] = "Note body from fixture"
		result["note"] = note
	case op == "notes.open" && p["note_id"] == note["note_id"]:
		result["opened"] = true
	case op == "reminders.search":
		items := []obj{r}
		if p["status"] == "all" {
			items = append(items, obj{"title": "Finished sample", "list_title": "Filed", "reminder_id": "reminder-42", "completed": true})
		}
		result["items"] = items
	case op == "reminders.complete" && p["reminder_id"] == r["reminder_id"]:
		s.completed = p["completed"].(bool)
		r["completed"] = s.completed
		result["reminder"] = r
	case op == "reminders.open" && p["reminder_id"] == r["reminder_id"]:
		result["opened"] = true
	case whatsapp(op, p, result):
	default:
		return fmt.Errorf("operation or target is not in the synthetic fixture: %s", op)
	}
	fmt.Println(op)
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, output)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	st, err := os.Stat(".")
	must(err)
	entries, err := os.ReadDir(".")
	must(err)
	if st.Mode().Perm()&0077 != 0 || len(entries) != 0 {
		panic("fixture requires an empty private work directory")
	}
	store, err := identity.OpenStore("clients.json")
	must(err)
	reg := tools.NewRegistry()
	integrations.Register(reg, integrations.Deps{Bridge: &source{}})
	srv := &mcpserver.Server{Store: store, Executor: &tools.Executor{Registry: reg, Store: store}, UI: apps.New()}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	httpServer := &http.Server{Handler: srv.HTTPHandler(mcpserver.HTTPOptions{Auth: mcpserver.StoreAuth{Store: store}, Via: "local"})}
	go httpServer.Serve(listener)
	defer httpServer.Close()
	grants := []identity.Integration{identity.Mail, identity.Calendar, identity.Notes, identity.Reminders, identity.WhatsApp}
	for _, grant := range grants {
		must(store.SetIntegrationEnabled(grant, true))
	}
	for _, mode := range []identity.InteractiveUIPreference{identity.InteractiveUIOn, identity.InteractiveUIOff} {
		client, key, err := store.CreateClient("Synthetic " + string(mode))
		must(err)
		must(store.SetClientPreferences(client.ID, mode, false))
		for _, grant := range grants {
			must(store.SetAccess(client.ID, grant, identity.AccessFull))
		}
		conf := obj{"mcpServers": obj{"Synthetic": obj{"type": "http", "url": "http://" + listener.Addr().String() + "/mcp", "headers": obj{"Authorization": "Bearer " + key}}}}
		b, err := json.Marshal(conf)
		must(err)
		must(os.WriteFile(string(mode)+".json", b, 0600))
	}
	fmt.Println("ready")
	io.Copy(io.Discard, os.Stdin)
}
