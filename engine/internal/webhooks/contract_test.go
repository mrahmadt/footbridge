package webhooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// The public webhook contract lives in docs/webhooks. These tests keep its
// examples and schema in step with the payloads the engine sends. Run with
// FOOTBRIDGE_UPDATE_EXAMPLES=1 to regenerate the examples after a deliberate change.

var contractDir = filepath.Join("..", "..", "..", "docs", "webhooks")

func TestPublishedExamplesMatchDeliveredPayloads(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	mailSub, _ := h.subscribe(identity.Mail, rcv.srv.URL, nil)
	msgSub, _ := h.subscribe(identity.Messages, rcv.srv.URL, map[string]any{"include_body": true})
	waSub, _ := h.subscribe(identity.WhatsApp, rcv.srv.URL, map[string]any{"include_body": true})
	baselined(t, h, identity.Mail)
	baselined(t, h, identity.Messages)
	baselined(t, h, identity.WhatsApp)

	h.clock.Advance(3 * time.Second)
	received := h.clock.Now().Add(-2 * time.Second)
	mail := inboxMail(received, "dana@example.org", "Venue options for the March offsite", "<CAF7d1e2@mail.example.org>")
	mail.From.Name = str("Dana Reyes")
	mail.To = []Person{{Address: "owner@example.com", Name: str("Sam Owner")}}
	mail.Cc = []Person{{Address: "events@example.org"}}
	mail.DateSent = stamp(received.Add(-40 * time.Second))
	mail.ConversationID = func(v int64) *int64 { return &v }(5120)
	mail.AttachmentNames = &[]string{"floorplan.pdf"}
	h.src.addMail(mail)
	h.poll(identity.Mail)
	h.deliver()

	h.clock.Advance(4 * time.Second)
	sent := h.clock.Now().Add(-time.Second)
	msg := wireMessage{
		messageItem: messageItem{
			RowID: 48213, MessageID: str("5D1A7C3E-2B9F-4E61-A0C8-93F2B6D4E017"), ChatID: str("iMessage;-;+15555550123"),
			Date: stamp(sent), Service: str("iMessage"),
		},
		Text: "Running ten minutes late, start without me.",
	}
	msg.Sender = &struct {
		Handle *string `json:"handle"`
		Name   *string `json:"name"`
	}{Handle: str("+15555550123"), Name: str("Jordan Lee")}
	h.src.addMessage(msg)
	h.poll(identity.Messages)
	h.deliver()

	h.clock.Advance(time.Minute)
	if _, err := h.call(h.svc.opTest, map[string]any{"id": mailSub.ID}); err != nil {
		t.Fatal(err)
	}
	h.deliver()

	h.clock.Advance(5 * time.Second)
	wa := waMessage("120363012345678901@g.us", "Weekend hikers", "3EB0C431D5A2F1B8E4", h.clock.Now().Add(-time.Second), "text",
		"Trailhead parking is full, meet at the north lot.")
	wa.RowID, wa.MessageID = 91734, "91734"
	wa.Sender = &WhatsAppSender{Name: str("Jordan Lee"), Phone: str("+15555550123")}
	h.src.addWhatsApp(wa)
	h.poll(identity.WhatsApp)
	h.deliver()

	reqs := rcv.got()
	if len(reqs) != 4 {
		t.Fatalf("want 4 deliveries, got %d", len(reqs))
	}
	placeholders := map[string]string{
		mailSub.ID: "019cae0a-1f00-7a52-9c1e-5b0d2f7c3a41",
		msgSub.ID:  "019cae0a-1f00-7b13-8d4f-2e6a9c1b7d58",
		waSub.ID:   "019cae0a-1f00-7c6e-a3b9-4d8f1e2c6a90",
	}
	for i, name := range []string{"mail.message.received", "messages.message.received", "webhook.test", "whatsapp.message.received"} {
		got := normalizeExample(t, reqs[i].body, placeholders, i)
		path := filepath.Join(contractDir, "examples", name+".json")
		if os.Getenv("FOOTBRIDGE_UPDATE_EXAMPLES") == "1" {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date; rerun with FOOTBRIDGE_UPDATE_EXAMPLES=1 after reviewing the change.\ngot:\n%s", path, got)
		}
	}
}

// normalizeExample replaces random identifiers with fixed values so the
// examples are stable.
func normalizeExample(t *testing.T, body []byte, subs map[string]string, index int) []byte {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	eventIDs := []string{"019cae0a-2a40-7c3d-b1e8-4f6a0d9e2c15", "019cae0a-2e28-7f81-a9d2-6c3b5e1f8a07", "019cae0b-0ce0-7e46-8b5a-1d9f3c7e2b60", "019cae0b-1068-7a24-9e5c-3b7d1f0a8c42"}
	payload["event_id"] = eventIDs[index]
	payload["subscription_id"] = subs[payload["subscription_id"].(string)]
	payload["source"].(map[string]any)["instance_id"] = "4f0c2a9e-7d31-4b8e-a6f5-91c3e2d07b84"
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestSchemaListsEveryPayloadField(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(contractDir, "schema", "event-v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
		Defs       map[string]struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	var source struct {
		Required []string `json:"required"`
	}
	_ = json.Unmarshal(schema.Properties["source"], &source)
	var waSender struct {
		OneOf []struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal(schema.Defs["whatsappData"].Properties["sender"], &waSender); err != nil || len(waSender.OneOf) == 0 {
		t.Fatalf("whatsappData sender schema: %v", err)
	}
	for name, check := range map[string]struct {
		required []string
		props    []string
		typ      any
	}{
		"payload":         {schema.Required, keys(schema.Properties), Payload{}},
		"source":          {source.Required, source.Required, Source{}},
		"mail":            {schema.Defs["mailData"].Required, keys(schema.Defs["mailData"].Properties), MailData{}},
		"messages":        {schema.Defs["messagesData"].Required, keys(schema.Defs["messagesData"].Properties), MessagesData{}},
		"whatsapp":        {schema.Defs["whatsappData"].Required, keys(schema.Defs["whatsappData"].Properties), WhatsAppData{}},
		"whatsapp sender": {waSender.OneOf[0].Required, keys(waSender.OneOf[0].Properties), WhatsAppSender{}},
		"test":            {schema.Defs["testData"].Required, keys(schema.Defs["testData"].Properties), TestData{}},
		"person":          {schema.Defs["person"].Required, keys(schema.Defs["person"].Properties), Person{}},
		"body":            {schema.Defs["body"].Required, keys(schema.Defs["body"].Properties), Body{}},
	} {
		fields := jsonFields(check.typ)
		slices.Sort(check.required)
		slices.Sort(check.props)
		if !slices.Equal(fields, check.required) || !slices.Equal(fields, check.props) {
			t.Errorf("%s: Go fields %v, schema required %v, schema properties %v", name, fields, check.required, check.props)
		}
	}
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func jsonFields(v any) []string {
	var out []string
	typ := reflect.TypeOf(v)
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}
