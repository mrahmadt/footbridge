//go:build ignore

// Build explicitly for a host test. Run in an empty private work directory.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"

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
	grants := []identity.Integration{identity.Mail, identity.Calendar, identity.Notes, identity.Reminders}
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
