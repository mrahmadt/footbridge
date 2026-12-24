package integrations

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func (f *fakeBridge) opCount(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call.op == op {
			n++
		}
	}
	return n
}

// sendHarness answers whatsapp.send with *result (or *failure) and send_status with *shortcut.
func sendHarness(t *testing.T) (*harness, *WhatsAppSend, *map[string]any, *error, *string) {
	t.Helper()
	var state *WhatsAppSend
	h := newHarness(t, func(d *Deps) {
		state = NewWhatsAppSend(d.Bridge, d.Now)
		d.WhatsAppSend = state
	})
	result := map[string]any{"status": "accepted_locally", "duration_ms": 3000, "recipient": map[string]any{"kind": "group"}}
	var failure error
	shortcut := "installed"
	h.bridge.respond = func(op string, _ map[string]any) (any, error) {
		switch op {
		case "whatsapp.send":
			if failure != nil {
				return nil, failure
			}
			return result, nil
		case "whatsapp.send_status":
			return map[string]any{"shortcut": shortcut, "count": 1}, nil
		}
		return map[string]any{"items": []any{}}, nil
	}
	return h, state, &result, &failure, &shortcut
}

func (h *harness) ok(t *testing.T, tool string, args any) map[string]any {
	t.Helper()
	out, err := h.run(t, tool, args)
	return mustOK(t, out, err)
}

var sendArgs = map[string]any{"group_name": " Family ", "text": "On my way"}

func TestWhatsAppSendValidatesBeforeTheBridge(t *testing.T) {
	h, _, _, _, _ := sendHarness(t)
	for name, args := range map[string]map[string]any{
		"no recipient":    {"text": "Hi"},
		"two recipients":  {"phone": "+15550100001", "group_name": "Family", "text": "Hi"},
		"contact name":    {"contact": "Sam", "text": "Hi"},
		"blank text":      {"phone": "+15550100001", "text": " \n "},
		"text too long":   {"phone": "+15550100001", "text": strings.Repeat("x", 20_001)},
		"phone too long":  {"phone": strings.Repeat("1", 41), "text": "Hi"},
		"chat_id too big": {"chat_id": strings.Repeat("1", 300), "text": "Hi"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.run(t, "whatsapp_send_message", args)
			wantCode(t, err, tools.CodeInvalidInput)
		})
	}
	if h.bridge.count() != 0 {
		t.Fatal("invalid input reached the native bridge")
	}
}

func TestWhatsAppSendCallsTheBridgeOnceAndNeverRetries(t *testing.T) {
	h, _, _, _, _ := sendHarness(t)
	out := h.ok(t, "whatsapp_send_message", sendArgs)
	call := h.bridge.last(t)
	if call.op != "whatsapp.send" || call.params["group_name"] != "Family" || call.params["text"] != "On my way" || len(call.params) != 2 {
		t.Fatalf("send call = %#v", call)
	}
	if !call.opts.NonIdempotent || call.opts.Timeout != 75*time.Second {
		t.Fatalf("send options = %#v", call.opts)
	}
	if out["status"] != "accepted_locally" || !strings.Contains(out["note"].(string), "not confirmed delivery") || out["warning"] != nil {
		t.Fatalf("send result = %v", out)
	}
}

func TestWhatsAppSendIsPacedAndPreSendErrorsDontCount(t *testing.T) {
	h, _, _, failure, _ := sendHarness(t)
	start := h.now
	h.ok(t, "whatsapp_send_message", sendArgs)
	_, err := h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodeRateLimited)
	if err.Details["retry_after_seconds"] != 5 || !err.Retryable {
		t.Fatalf("too-soon refusal = %#v", err)
	}

	// Errors from the bridge mean the shortcut never ran, except outcome_unknown.
	h.now = h.now.Add(5 * time.Second)
	*failure = &tools.Error{Code: tools.CodeNotFound, Message: "no such group"}
	for range 2 {
		_, err = h.run(t, "whatsapp_send_message", sendArgs)
		wantCode(t, err, tools.CodeNotFound)
	}
	*failure = &tools.Error{Code: tools.CodeOutcomeUnknown, Message: "the bridge stopped"}
	_, err = h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodeOutcomeUnknown)
	_, err = h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodeRateLimited)

	// 30 an hour: two so far at 0 and 5 seconds, then 28 more a minute apart.
	*failure = nil
	for i := 1; i <= 28; i++ {
		h.now = start.Add(time.Duration(i) * time.Minute)
		h.ok(t, "whatsapp_send_message", sendArgs)
	}
	h.now = start.Add(29 * time.Minute)
	_, err = h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodeRateLimited)
	if err.Details["retry_after_seconds"] != 31*60 {
		t.Fatalf("hourly refusal = %#v", err)
	}
	h.now = start.Add(time.Hour + 5*time.Second)
	h.ok(t, "whatsapp_send_message", sendArgs)
	if sends := h.bridge.opCount("whatsapp.send"); sends != 33 {
		t.Fatalf("bridge sends = %d", sends)
	}
}

func TestWhatsAppSendsOneAtATime(t *testing.T) {
	h, _, _, _, _ := sendHarness(t)
	started, release := make(chan struct{}, 2), make(chan struct{})
	respond := h.bridge.respond
	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		if op == "whatsapp.send" {
			started <- struct{}{}
			<-release
		}
		return respond(op, params)
	}
	done := make(chan *tools.Error, 1)
	go func() {
		_, err := h.run(t, "whatsapp_send_message", sendArgs)
		done <- err
	}()
	<-started
	_, err := h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodeRateLimited)
	if !strings.Contains(err.Message, "Another WhatsApp message is being sent") {
		t.Fatalf("busy refusal = %s", err.Message)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first send failed: %s", err.Message)
	}
}

func TestWhatsAppSendTimeoutHoldsSendsUntilTheOwnerTests(t *testing.T) {
	h, state, result, _, _ := sendHarness(t)
	*result = map[string]any{"status": "unknown", "reason": "timeout", "duration_ms": 30000, "recorded_locally": false}
	out := h.ok(t, "whatsapp_send_message", sendArgs)
	if !strings.Contains(out["warning"].(string), "Always Allow") {
		t.Fatalf("timeout result = %v", out)
	}

	h.now = h.now.Add(time.Minute)
	_, err := h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, err, tools.CodePermissionRequired)
	if err.Details["reason"] != "needs_approval" || h.bridge.opCount("whatsapp.send") != 1 {
		t.Fatalf("held send = %#v after %d sends", err, h.bridge.opCount("whatsapp.send"))
	}
	read := h.ok(t, "whatsapp_get_unread", map[string]any{})
	if read["can_send"] != false || read["send_blocked"] != "needs_approval" {
		t.Fatalf("read while held = %v", read)
	}
	if status := state.Status(); status["needs_approval"] != true {
		t.Fatalf("status = %v", status)
	}

	// The owner's test send waits long enough for the prompt and clears the hold once WhatsApp accepts it.
	*result = map[string]any{"status": "accepted_locally", "duration_ms": 40000}
	tested, testErr := state.Test(context.Background(), " +15550100077 ")
	if testErr != nil {
		t.Fatal(testErr)
	}
	call := h.bridge.last(t)
	if call.params["phone"] != "+15550100077" || call.params["text"] != WhatsAppTestText || call.params["timeout_seconds"] != float64(120) ||
		call.opts.Timeout != 150*time.Second || !call.opts.NonIdempotent {
		t.Fatalf("test call = %#v", call)
	}
	if !strings.Contains(string(tested["warning"]), "took 40 seconds") {
		t.Fatalf("slow test result = %v", tested)
	}
	h.now = h.now.Add(5 * time.Second)
	h.ok(t, "whatsapp_send_message", sendArgs)
	if state.Status()["needs_approval"] != false {
		t.Fatal("a successful test send did not clear needs_approval")
	}
	if _, err := state.Test(context.Background(), ""); err == nil {
		t.Fatal("a test send without a phone number was accepted")
	}
}

func TestWhatsAppReadsSayWhetherTheCallerCanSend(t *testing.T) {
	h, state, _, failure, shortcut := sendHarness(t)
	readOnlyID, readOnly := h.addClient(t, "Reader", identity.WhatsApp)
	if err := h.store.SetAccess(readOnlyID, identity.WhatsApp, identity.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	out, err := h.runAs(t, readOnly, "whatsapp_search_chats", map[string]any{})
	mustOK(t, out, err)
	if out["can_send"] != false || out["send_blocked"] != "read_only_access" || h.bridge.opCount("whatsapp.send_status") != 0 {
		t.Fatalf("read-only result = %v", out)
	}

	for tool, args := range map[string]map[string]any{
		"whatsapp_search_chats": {}, "whatsapp_get_chat": {"chat_id": "120363000000000001@g.us"}, "whatsapp_search_messages": {}, "whatsapp_get_unread": {},
	} {
		out := h.ok(t, tool, args)
		if out["can_send"] != true || out["send_blocked"] != nil {
			t.Fatalf("%s result = %v", tool, out)
		}
		if h.bridge.last(t).op == "whatsapp.send_status" {
			t.Fatalf("%s: the read was not the last bridge call", tool)
		}
	}
	if checks := h.bridge.opCount("whatsapp.send_status"); checks != 1 {
		t.Fatalf("shortcut checked %d times within a minute", checks)
	}

	*shortcut = "duplicates"
	h.now = h.now.Add(61 * time.Second)
	if out := h.ok(t, "whatsapp_get_unread", map[string]any{}); out["send_blocked"] != "duplicate_shortcuts" {
		t.Fatalf("duplicates result = %v", out)
	}

	// A send that finds no shortcut is remembered without another check.
	*failure = &tools.Error{Code: tools.CodeSourceUnavailable, Message: "not set up", Details: map[string]any{"reason": "shortcut_not_set_up"}}
	_, sendErr := h.run(t, "whatsapp_send_message", sendArgs)
	wantCode(t, sendErr, tools.CodeSourceUnavailable)
	if out := h.ok(t, "whatsapp_get_unread", map[string]any{}); out["send_blocked"] != "shortcut_not_set_up" {
		t.Fatalf("missing-shortcut result = %v", out)
	}
	*shortcut = "installed"
	if status := state.Refresh(context.Background()); status["shortcut"] != "installed" {
		t.Fatalf("refreshed status = %v", status)
	}
	if out := h.ok(t, "whatsapp_get_unread", map[string]any{}); out["can_send"] != true {
		t.Fatalf("after refresh = %v", out)
	}
}
