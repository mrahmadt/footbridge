package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func baselined(t *testing.T, h *harness, integration identity.Integration) {
	t.Helper()
	h.poll(integration)
	if !h.svc.store.source(integration).Baselined {
		t.Fatalf("%s was not baselined", integration)
	}
}

func eventData(t *testing.T, h *harness, d Delivery) map[string]any {
	t.Helper()
	e, err := h.svc.store.event(d.EventID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := h.sealer.Open(e.Sealed, eventPurpose(e.ID))
	if err != nil {
		t.Fatal(err)
	}
	var detail eventDetail
	if err := json.Unmarshal(plain, &detail); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(detail.Data, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFirstEnableDoesNotReplayHistory(t *testing.T) {
	h := newHarness(t)
	h.src.addMail(inboxMail(testStart.Add(-time.Hour), "a@example.org", "Old", "<old@example.org>"))
	h.src.addMail(inboxMail(testStart.Add(-time.Minute), "b@example.org", "Recent", "<recent@example.org>"))
	sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)

	baselined(t, h, identity.Mail)
	h.clock.Advance(5 * time.Second)
	h.poll(identity.Mail)
	if got := h.deliveries(""); len(got) != 0 {
		t.Fatalf("existing mail was queued on first enable: %d deliveries", len(got))
	}

	h.clock.Advance(5 * time.Second)
	h.src.addMail(inboxMail(h.clock.Now(), "c@example.org", "New", "<new@example.org>"))
	h.poll(identity.Mail)
	got := h.deliveries(sub.ID)
	if len(got) != 1 {
		t.Fatalf("want 1 delivery for the new message, got %d", len(got))
	}
	data := eventData(t, h, got[0])
	if data["subject"] != "New" || data["body_state"] != BodyNotRequested {
		t.Fatalf("unexpected event data %v", data)
	}
	if got[0].EventType != TypeMailReceived || got[0].State != StatePending {
		t.Fatalf("unexpected delivery %+v", got[0])
	}
}

func TestMailSkipsOwnSentDeletedAndHistoricalMessages(t *testing.T) {
	h := newHarness(t)
	h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)
	h.clock.Advance(5 * time.Second)
	now := h.clock.Now()

	own := inboxMail(now, "Owner@Example.com", "From me", "<own@example.com>")
	sent := inboxMail(now, "x@example.org", "Sent copy", "<sent@example.org>")
	sent.Mailbox = str("Sent Messages")
	deleted := inboxMail(now, "y@example.org", "Gone", "<gone@example.org>")
	deleted.Deleted = true
	imported := inboxMail(now.Add(-48*time.Hour), "z@example.org", "Imported archive", "<archive@example.org>")
	fresh := inboxMail(now, "w@example.org", "Fresh", "<fresh@example.org>")
	for _, m := range []mailItem{own, sent, deleted, imported, fresh} {
		h.src.addMail(m)
	}
	h.poll(identity.Mail)

	got := h.deliveries("")
	if len(got) != 1 || eventData(t, h, got[0])["subject"] != "Fresh" {
		t.Fatalf("want only the fresh message, got %d deliveries", len(got))
	}
	skipped := h.svc.Status().Sources["mail"].Skipped
	want := map[string]int{skipFromMe: 1, skipMailbox: 1, skipDeleted: 1, skipHistorical: 1}
	for reason, n := range want {
		if skipped[reason] != n {
			t.Errorf("skipped[%s] = %d, want %d (all: %v)", reason, skipped[reason], n, skipped)
		}
	}
}

func TestMailDuplicateObservationsDeliverOnce(t *testing.T) {
	h := newHarness(t)
	sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)
	h.clock.Advance(5 * time.Second)

	archived := inboxMail(h.clock.Now(), "a@example.org", "Hello", "<dup@example.org>")
	archived.Mailbox = str("[Gmail]/All Mail")
	h.src.addMail(archived)
	h.src.addMail(inboxMail(h.clock.Now(), "a@example.org", "Hello", "<dup@example.org>"))
	h.poll(identity.Mail)

	got := h.deliveries(sub.ID)
	if len(got) != 1 {
		t.Fatalf("want 1 delivery, got %d", len(got))
	}

	if mailbox := eventData(t, h, got[0])["mailbox"]; mailbox != "INBOX" {
		t.Fatalf("the specific mailbox should win over All Mail, got %v", mailbox)
	}

	// The same message moved to another mailbox later is not new.
	h.clock.Advance(time.Minute)
	moved := inboxMail(h.clock.Now(), "a@example.org", "Hello", "<dup@example.org>")
	moved.Mailbox = str("Archive")
	h.src.addMail(moved)
	h.poll(identity.Mail)
	if got := h.deliveries(sub.ID); len(got) != 1 {
		t.Fatalf("a moved message was delivered again: %d deliveries", len(got))
	}
}

func TestMailWaitsForOwnAddressesBeforeAdvancing(t *testing.T) {
	for _, mode := range []string{"denied", "empty"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
			baselined(t, h, identity.Mail)
			before := h.svc.store.source(identity.Mail).Checkpoint
			h.src.addMail(inboxMail(h.clock.Now(), "owner@example.com", "From me", "<me@example.com>"))
			h.src.addMail(inboxMail(h.clock.Now(), "sender@example.org", "Incoming", "<in@example.org>"))
			h.src.addresses = []string{" "}
			if mode == "denied" {
				h.src.addressErr = &tools.Error{Code: tools.CodeAutomationDenied}
			}
			h.poll(identity.Mail)
			if len(h.deliveries(sub.ID)) != 0 || h.svc.store.source(identity.Mail).Checkpoint != before {
				t.Fatal("classified mail while the owner's addresses were unknown")
			}
			if !strings.HasPrefix(h.svc.Status().Sources["mail"].Warning, "own_addresses_unavailable:") {
				t.Fatal("missing diagnostic for paused Mail detection")
			}
			h.src.addressErr = nil
			h.src.addresses = []string{"owner@example.com"}
			h.clock.Advance(maxPollBackoff)
			h.poll(identity.Mail)
			got := h.deliveries(sub.ID)
			if len(got) != 1 || eventData(t, h, got[0])["subject"] != "Incoming" || h.svc.Status().Sources["mail"].Warning != "" {
				t.Fatal("did not recover from the last checkpoint or leaked an outgoing message")
			}
		})
	}
}

func TestIncompleteRowsAreHeldThenCaptured(t *testing.T) {
	h := newHarness(t)
	sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)
	start := h.svc.store.source(identity.Mail).Checkpoint
	h.clock.Advance(5 * time.Second)

	partial := inboxMail(h.clock.Now(), "", "", "<late@example.org>")
	partial.From = nil
	h.src.addMail(partial)
	later := inboxMail(h.clock.Now(), "b@example.org", "After", "<after@example.org>")
	h.src.addMail(later)
	h.poll(identity.Mail)

	got := h.deliveries(sub.ID)
	if len(got) != 1 || eventData(t, h, got[0])["subject"] != "After" {
		t.Fatalf("want only the complete row captured, got %d", len(got))
	}
	if cp := h.svc.store.source(identity.Mail).Checkpoint; cp < start || cp >= partial.MessageID {
		t.Fatalf("checkpoint %d must stay below the held row %d", cp, partial.MessageID)
	}

	// The source finishes writing the row.
	h.src.mu.Lock()
	for i := range h.src.mail {
		if h.src.mail[i].MessageID == partial.MessageID {
			h.src.mail[i].From = &Person{Address: "a@example.org"}
			h.src.mail[i].Subject = str("Late headers")
		}
	}
	h.src.mu.Unlock()
	h.clock.Advance(10 * time.Second)
	h.poll(identity.Mail)

	got = h.deliveries(sub.ID)
	if len(got) != 2 {
		t.Fatalf("want the completed row captured once and the other not repeated, got %d", len(got))
	}
	if cp := h.svc.store.source(identity.Mail).Checkpoint; cp < later.MessageID {
		t.Fatalf("checkpoint did not advance after the hold resolved: %d", cp)
	}
}

func TestIncompleteRowIsCapturedAfterHoldLimit(t *testing.T) {
	h := newHarness(t)
	h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Messages)
	h.clock.Advance(5 * time.Second)

	h.src.addMessage(wireMessage{messageItem: messageItem{RowID: 50, Date: stamp(h.clock.Now())}})
	h.poll(identity.Messages)
	if n := len(h.deliveries("")); n != 0 {
		t.Fatalf("incomplete row captured immediately: %d", n)
	}
	h.clock.Advance(holdLimit + time.Second)
	h.poll(identity.Messages)
	if n := len(h.deliveries("")); n != 1 {
		t.Fatalf("incomplete row not captured after the hold limit: %d", n)
	}
}

func TestMessagesFromMeAreNotNewlyReceived(t *testing.T) {
	h := newHarness(t)
	sub, _ := h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Messages)
	h.clock.Advance(5 * time.Second)
	now := h.clock.Now()

	h.src.addMessage(wireMessage{messageItem: messageItem{RowID: 10, MessageID: str("GUID-OUT"), ChatID: str("chat-1"), Date: stamp(now), IsFromMe: true}})
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 11, MessageID: str("GUID-IN"), ChatID: str("chat-1"), Date: stamp(now), Service: str("SMS"),
		Sender: &struct {
			Handle *string `json:"handle"`
			Name   *string `json:"name"`
		}{Handle: str("+15555550100")},
	}})
	h.poll(identity.Messages)

	got := h.deliveries(sub.ID)
	if len(got) != 1 {
		t.Fatalf("want 1 delivery, got %d", len(got))
	}
	data := eventData(t, h, got[0])
	if data["message_id"] != "GUID-IN" || data["service"] != "sms" {
		t.Fatalf("unexpected data %v", data)
	}
	if got[0].EventType != TypeMessagesReceived {
		t.Fatalf("event type %s", got[0].EventType)
	}
}

func TestFiltersSelectMailboxesAndChats(t *testing.T) {
	h := newHarness(t)
	all, _ := h.subscribe(identity.Mail, "https://hooks.example.net/all", nil)
	inbox, _ := h.subscribe(identity.Mail, "https://hooks.example.net/inbox", map[string]any{"filter": map[string]any{"mailboxes": []string{"inbox"}}})
	chat, _ := h.subscribe(identity.Messages, "https://hooks.example.net/chat", map[string]any{"filter": map[string]any{"chat_ids": []string{"chat-2"}}})
	baselined(t, h, identity.Mail)
	baselined(t, h, identity.Messages)
	h.clock.Advance(5 * time.Second)
	now := h.clock.Now()

	receipts := inboxMail(now, "shop@example.org", "Receipt", "<receipt@example.org>")
	receipts.Mailbox = str("Receipts")
	h.src.addMail(receipts)
	h.src.addMail(inboxMail(now, "friend@example.org", "Hi", "<hi@example.org>"))
	for i, c := range []string{"chat-1", "chat-2"} {
		h.src.addMessage(wireMessage{messageItem: messageItem{RowID: int64(20 + i), MessageID: str("G-" + c), ChatID: str(c), Date: stamp(now)}})
	}
	h.poll(identity.Mail)
	h.poll(identity.Messages)

	if n := len(h.deliveries(all.ID)); n != 2 {
		t.Errorf("unfiltered subscription got %d, want 2", n)
	}
	if got := h.deliveries(inbox.ID); len(got) != 1 || eventData(t, h, got[0])["subject"] != "Hi" {
		t.Errorf("mailbox filter matched %d deliveries", len(got))
	}
	if got := h.deliveries(chat.ID); len(got) != 1 || eventData(t, h, got[0])["chat_id"] != "chat-2" {
		t.Errorf("chat filter matched %d deliveries", len(got))
	}
}

func TestSourceResetAndLongAbsenceRebaseline(t *testing.T) {
	h := newHarness(t)
	h.src.addMail(inboxMail(testStart, "a@example.org", "One", "<one@example.org>"))
	h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)

	// The Mail database is rebuilt and row IDs restart lower.
	h.src.mu.Lock()
	h.src.mail = []mailItem{{MessageID: 3, Subject: str("Rebuilt"), From: &Person{Address: "a@example.org"}, DateReceived: stamp(testStart), Mailbox: str("INBOX")}}
	h.src.mu.Unlock()
	h.clock.Advance(5 * time.Second)
	h.poll(identity.Mail)
	state := h.svc.store.source(identity.Mail)
	if state.Checkpoint != 3 || len(state.Gaps) != 1 || state.Gaps[0].Reason != "source_reset" {
		t.Fatalf("unexpected state after reset: checkpoint %d gaps %v", state.Checkpoint, state.Gaps)
	}

	// Away longer than the catch-up window: rebaseline and record a gap
	// instead of replaying a week of mail.
	h.clock.Advance(catchUpWindow + time.Hour)
	h.src.addMail(inboxMail(h.clock.Now().Add(-time.Hour), "b@example.org", "While away", "<away@example.org>"))
	h.poll(identity.Mail)
	state = h.svc.store.source(identity.Mail)
	if len(state.Gaps) != 2 || state.Gaps[1].Reason != "catch_up_window_exceeded" {
		t.Fatalf("missing catch-up gap: %v", state.Gaps)
	}
	if n := len(h.deliveries("")); n != 0 {
		t.Fatalf("history replayed after a long absence: %d", n)
	}
}

func TestCatchUpAfterShortAbsence(t *testing.T) {
	h := newHarness(t)
	sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)

	// The Mac slept for 10 hours; mail that arrived meanwhile syncs on wake.
	h.clock.Advance(10 * time.Hour)
	h.src.addMail(inboxMail(testStart.Add(3*time.Hour), "a@example.org", "Overnight", "<night@example.org>"))
	h.poll(identity.Mail)
	if n := len(h.deliveries(sub.ID)); n != 1 {
		t.Fatalf("mail received during sleep was not captured: %d", n)
	}
}

func TestUnauthorizedClientsAreNotObserved(t *testing.T) {
	h := newHarness(t)
	h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Mail)
	h.auth.deny("c1", identity.ErrIntegrationDenied)
	h.clock.Advance(5 * time.Second)
	h.src.addMail(inboxMail(h.clock.Now(), "a@example.org", "Hidden", "<hidden@example.org>"))
	h.poll(identity.Mail)

	if n := len(h.deliveries("")); n != 0 {
		t.Fatalf("captured for a client without access: %d", n)
	}
	if h.svc.store.source(identity.Mail).Baselined {
		t.Fatal("detection should reset while no client may receive the integration")
	}
	// Restoring access starts from a fresh baseline, not the missed message.
	h.auth.deny("c1", nil)
	h.poll(identity.Mail)
	h.clock.Advance(5 * time.Second)
	h.poll(identity.Mail)
	if n := len(h.deliveries("")); n != 0 {
		t.Fatalf("messages from the denied period were replayed: %d", n)
	}
}

func TestSourceErrorsBackOffAndReport(t *testing.T) {
	h := newHarness(t)
	h.subscribe(identity.Mail, "https://hooks.example.net/in", nil)
	h.src.err = &tools.Error{Code: tools.CodeFullDiskAccess, Message: "Full Disk Access is required"}
	h.poll(identity.Mail)
	status := h.svc.Status().Sources["mail"]
	if status.LastError != string(tools.CodeFullDiskAccess) {
		t.Fatalf("last error %q", status.LastError)
	}
	calls := h.src.calls["mail.since"]
	h.poll(identity.Mail)
	if h.src.calls["mail.since"] != calls {
		t.Fatal("polled again before the backoff elapsed")
	}
	h.src.err = nil
	h.clock.Advance(maxPollBackoff)
	h.poll(identity.Mail)
	if status := h.svc.Status().Sources["mail"]; status.LastError != "" || !status.Baselined {
		t.Fatalf("did not recover: %+v", status)
	}
	if h.src.calls["mail.since"] == calls {
		t.Fatal("did not poll after the backoff")
	}
}

func TestFileEventForcesScanButHonorsSourceBackoff(t *testing.T) {
	h := newHarness(t)
	h.svc.probe = func(identity.Integration) (string, bool) { return "unchanged", true }
	h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Messages)
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("new"), ChatID: str("chat"), Date: stamp(h.clock.Now()),
	}})
	h.poll(identity.Messages)
	if h.svc.store.pendingCount() != 0 {
		t.Fatal("fixture did not exercise the unchanged-file optimization")
	}
	h.svc.pollSource(context.Background(), identity.Messages, true)
	if h.svc.store.pendingCount() != 1 {
		t.Fatal("a file notification did not bypass the fingerprint optimization")
	}

	h.src.err = &tools.Error{Code: tools.CodeFullDiskAccess}
	h.svc.pollSource(context.Background(), identity.Messages, true)
	calls := h.src.calls["messages.since"]
	for range 5 {
		h.svc.pollSource(context.Background(), identity.Messages, true)
	}
	if h.src.calls["messages.since"] != calls {
		t.Fatal("file notifications bypassed source-error backoff")
	}
	h.src.err = nil
	h.clock.Advance(maxPollBackoff)
	h.svc.pollSource(context.Background(), identity.Messages, true)
	if h.src.calls["messages.since"] == calls || h.svc.Status().Sources["messages"].LastError != "" {
		t.Fatal("source detection did not recover after backoff")
	}
}

func TestPendingRowsDoNotNeedAnotherFileChange(t *testing.T) {
	t.Run("incomplete row", func(t *testing.T) {
		h := newHarness(t)
		h.svc.probe = func(identity.Integration) (string, bool) { return "unchanged", true }
		h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
		baselined(t, h, identity.Messages)
		h.src.addMessage(wireMessage{messageItem: messageItem{RowID: 1, Date: stamp(h.clock.Now())}})
		h.svc.pollSource(context.Background(), identity.Messages, true)
		if h.svc.store.pendingCount() != 0 {
			t.Fatal("incomplete row was captured before it was ready")
		}
		h.src.messages[0].MessageID = str("completed")
		h.src.messages[0].ChatID = str("chat")
		h.clock.Advance(5 * time.Second)
		h.poll(identity.Messages)
		if h.svc.store.pendingCount() != 1 {
			t.Fatal("the held row required another file event to be captured")
		}
	})
	t.Run("page limit", func(t *testing.T) {
		h := newHarness(t)
		h.svc.probe = func(identity.Integration) (string, bool) { return "unchanged", true }
		h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
		baselined(t, h, identity.Messages)
		total := pageSize*maxPagesPerTick + 1
		for i := 1; i <= total; i++ {
			h.src.addMessage(wireMessage{messageItem: messageItem{
				RowID: int64(i), MessageID: str(fmt.Sprintf("message-%d", i)), ChatID: str("chat"), Date: stamp(h.clock.Now()),
			}})
		}
		h.svc.pollSource(context.Background(), identity.Messages, true)
		if h.svc.store.pendingCount() != total-1 {
			t.Fatal("the first scan did not stop at the page bound")
		}
		h.clock.Advance(5 * time.Second)
		h.poll(identity.Messages)
		if h.svc.store.pendingCount() != total {
			t.Fatal("the remaining page required another file event")
		}
	})
}

func TestUnchangedFilesAreReconciledAfterSixtySeconds(t *testing.T) {
	h := newHarness(t)
	h.svc.probe = func(identity.Integration) (string, bool) { return "unchanged", true }
	h.subscribe(identity.Messages, "https://hooks.example.net/in", nil)
	baselined(t, h, identity.Messages)
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("missed-event"), ChatID: str("chat"), Date: stamp(h.clock.Now()),
	}})
	h.clock.Advance(59 * time.Second)
	h.poll(identity.Messages)
	if h.svc.store.pendingCount() != 0 {
		t.Fatal("unchanged files were reconciled before the safety interval")
	}
	h.clock.Advance(time.Second)
	h.poll(identity.Messages)
	if h.svc.store.pendingCount() != 1 {
		t.Fatal("periodic reconciliation did not recover a missing file notification")
	}
}

func TestFilterOptionsOfferValuesDetectionMatches(t *testing.T) {
	h := newHarness(t)
	h.src.boxes = []map[string]any{
		{"account_id": "account-1", "mailbox": "INBOX"},
		{"account_id": "ACCOUNT-2", "mailbox": "INBOX"},
		{"account_id": "ACCOUNT-1", "mailbox": "Receipts"},
		{"account_id": "ACCOUNT-1", "mailbox": "Sent Messages"},
		{"account_id": "ACCOUNT-1", "mailbox": "[Gmail]/Trash"},
	}
	h.src.accounts = []map[string]any{{"account_id": "account-1", "name": "Work", "email_addresses": []string{"me@example.com"}}}
	h.src.chats = []map[string]any{
		{"chat_id": "chat-1", "display_name": "Team", "is_group": true, "service": "iMessage"},
		{"chat_id": "chat-2", "participants": []map[string]any{{"handle": "+15550100", "name": "Sam"}}},
	}

	raw, _ := json.Marshal(map[string]any{"integration": "mail"})
	out, err := h.svc.opFilterOptions(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	mail := out.(FilterOptions)
	if len(mail.Accounts) != 2 || mail.Accounts[1].ID != "ACCOUNT-1" || optionLabel(mail.Accounts[1]) != "Work" {
		t.Fatalf("accounts = %+v", mail.Accounts)
	}
	var boxes []string
	for _, b := range mail.Mailboxes {
		boxes = append(boxes, b.ID)
	}
	if strings.Join(boxes, ",") != "INBOX,Receipts" {
		t.Fatalf("mailboxes = %v, want INBOX and Receipts without sent or trash", boxes)
	}

	raw, _ = json.Marshal(map[string]any{"integration": "messages"})
	out, err = h.svc.opFilterOptions(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	chats := out.(FilterOptions).Chats
	if len(chats) != 2 || optionLabel(chats[0]) != "Team" || chats[0].Detail != "Group · iMessage" || optionLabel(chats[1]) != "Sam" {
		t.Fatalf("chats = %+v", chats)
	}

	sub, _ := h.subscribe(identity.Mail, "https://hooks.example.net/receipts", map[string]any{"filter": map[string]any{
		"account_ids": []string{mail.Accounts[1].ID}, "mailboxes": []string{mail.Mailboxes[1].ID},
	}})
	baselined(t, h, identity.Mail)
	h.clock.Advance(5 * time.Second)
	receipt := inboxMail(h.clock.Now(), "shop@example.org", "Receipt", "<r@example.org>")
	receipt.Mailbox = str("Receipts")
	h.src.addMail(receipt)
	h.poll(identity.Mail)
	if n := len(h.deliveries(sub.ID)); n != 1 {
		t.Fatalf("selected options matched %d deliveries, want 1", n)
	}

	raw, _ = json.Marshal(map[string]any{"integration": "calendar"})
	if _, err := h.svc.opFilterOptions(context.Background(), raw); err == nil {
		t.Fatal("calendar filter options should be rejected")
	}
}
