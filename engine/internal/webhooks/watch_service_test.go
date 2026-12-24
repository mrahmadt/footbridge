package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

func fileSourceHarness(t *testing.T, interval time.Duration) (*harness, map[identity.Integration]string) {
	t.Helper()
	home := t.TempDir()
	paths := map[identity.Integration]string{
		identity.Messages: filepath.Join(home, "Library", "Messages", "chat.db"),
		identity.Mail:     filepath.Join(home, "Library", "Mail", "V10", "MailData", "Envelope Index"),
		identity.WhatsApp: filepath.Join(whatsappContainer(home), "ChatStorage.sqlite"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"", "-wal"} {
			if err := os.WriteFile(path+suffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("HOME", home)
	h := newHarness(t)
	if err := h.svc.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	h.svc, err = New(Options{
		Dir: h.dir, Identity: h.auth, Sealer: h.sealer, Bridge: h.src,
		Now: time.Now, Resolver: h.dns, PollInterval: interval,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h, paths
}

func appendSourceFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.Write([]byte("change\n"))
	closeErr := f.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func awaitCondition(t *testing.T, description string, predicate func() bool) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !predicate() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", description)
		case <-tick.C:
		}
	}
}

func awaitSourceReady(t *testing.T, h *harness, integration identity.Integration, started time.Time) {
	t.Helper()
	awaitCondition(t, "initial source reconciliation", func() bool {
		h.svc.mu.Lock()
		defer h.svc.mu.Unlock()
		rt := h.svc.sources[integration]
		return rt.fingerprint != "" && rt.monitoring && rt.lastSuccess != nil && !rt.lastSuccess.Before(started)
	})
}

func sourceCalls(h *harness, integration identity.Integration) int {
	h.src.mu.Lock()
	defer h.src.mu.Unlock()
	return h.src.calls[string(integration)+".since"]
}

func TestFileEventsWakeDetection(t *testing.T) {
	for _, integration := range sourceIntegrations {
		t.Run(string(integration), func(t *testing.T) {
			// A long fallback interval proves this delivery came from the file event.
			h, paths := fileSourceHarness(t, time.Hour)
			r := newReceiver(t)
			sub, secret := h.subscribe(integration, r.srv.URL, nil)
			baselined(t, h, integration)
			started := time.Now()
			if err := h.svc.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer h.svc.Close()
			awaitSourceReady(t, h, integration, started)

			now := time.Now()
			switch integration {
			case identity.Mail:
				h.src.addMail(inboxMail(now, "sender@example.invalid", "New", "fixture-mail"))
			case identity.WhatsApp:
				h.src.addWhatsApp(waMessage("15550100001@s.whatsapp.net", "Sam Rivera", "fixture-stanza", now, "text", "New"))
			default:
				h.src.addMessage(wireMessage{messageItem: messageItem{
					RowID: 1, MessageID: str("fixture-message"), ChatID: str("fixture-chat"), Date: stamp(now),
				}})
			}
			appendSourceFile(t, paths[integration]+"-wal")
			select {
			case <-r.arrived:
			case <-time.After(2 * time.Second):
				t.Fatal("a WAL change did not deliver before the polling fallback")
			}
			requests := r.got()
			if len(requests) != 1 {
				t.Fatalf("want one delivery, got %d", len(requests))
			}
			req := requests[0]
			ts, err := strconv.ParseInt(req.header.Get("webhook-timestamp"), 10, 64)
			if err != nil || !Verify(secret, req.header.Get("webhook-id"), ts, req.body, req.header.Get("webhook-signature")) {
				t.Fatal("file-triggered delivery was not correctly signed")
			}
			var payload Payload
			if err := json.Unmarshal(req.body, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.EventType != eventType(integration) || payload.SubscriptionID != sub.ID {
				t.Fatalf("unexpected payload: %+v", payload)
			}
		})
	}
}

func startMessagesMonitor(t *testing.T) (*harness, *receiver, string) {
	t.Helper()
	h, paths := fileSourceHarness(t, time.Hour)
	r := newReceiver(t)
	h.subscribe(identity.Messages, r.srv.URL, nil)
	baselined(t, h, identity.Messages)
	started := time.Now()
	if err := h.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.svc.Close() })
	awaitSourceReady(t, h, identity.Messages, started)
	return h, r, paths[identity.Messages]
}

func TestFileEventBurstsAreCoalescedAndUnrelatedFilesIgnored(t *testing.T) {
	h, r, path := startMessagesMonitor(t)
	before := sourceCalls(h, identity.Messages)
	for _, unrelated := range []string{path + "-shm", filepath.Join(filepath.Dir(path), "unrelated")} {
		if err := os.WriteFile(unrelated, []byte("not a message"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * fileEventDebounce)
	if sourceCalls(h, identity.Messages) != before {
		t.Fatal("an unrelated file or shared-memory change triggered a native read")
	}
	const count = 8
	for i := 1; i <= count; i++ {
		h.src.addMessage(wireMessage{messageItem: messageItem{
			RowID: int64(i), MessageID: str(strconv.Itoa(i)), ChatID: str("chat"), Date: stamp(time.Now()),
		}})
		appendSourceFile(t, path+"-wal")
	}
	awaitCondition(t, "the event burst to be delivered", func() bool { return len(r.got()) == count })
	if reads := sourceCalls(h, identity.Messages) - before; reads > 2 {
		t.Fatalf("the burst caused %d native reads instead of being coalesced", reads)
	}
	before = sourceCalls(h, identity.Messages)
	appendSourceFile(t, path+"-wal")
	awaitCondition(t, "duplicate notification reconciliation", func() bool {
		return sourceCalls(h, identity.Messages) > before
	})
	if len(h.deliveries("")) != count {
		t.Fatal("a duplicate file notification created duplicate deliveries")
	}
}

func TestContinuousFileEventsDoNotStarveDetection(t *testing.T) {
	h, r, path := startMessagesMonitor(t)
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("continuous"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-tick.C:
			appendSourceFile(t, path+"-wal")
		case <-r.arrived:
			return
		case <-deadline.C:
			t.Fatal("continuous writes postponed detection beyond the bounded debounce window")
		}
	}
}

func TestUnavailableMonitorFallsBackToPolling(t *testing.T) {
	h, paths := fileSourceHarness(t, 30*time.Millisecond)
	h.svc.newMonitor = func(string) (*fileMonitor, error) {
		return nil, errors.New("synthetic monitor setup failure")
	}
	r := newReceiver(t)
	h.subscribe(identity.Messages, r.srv.URL, nil)
	baselined(t, h, identity.Messages)
	if err := h.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer h.svc.Close()
	awaitCondition(t, "visible polling fallback", func() bool {
		status := h.svc.Status().Sources["messages"]
		return !status.Monitoring && status.Warning == "file_monitor_unavailable:watch_failed"
	})
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("fallback"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	appendSourceFile(t, paths[identity.Messages]+"-wal")
	select {
	case <-r.arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor setup failure stopped the polling fallback")
	}
}

func TestWatcherFailureReconcilesAndRestarts(t *testing.T) {
	h, _ := fileSourceHarness(t, 30*time.Millisecond)
	created := make(chan *fileMonitor, 2)
	h.svc.newMonitor = func(home string) (*fileMonitor, error) {
		m, err := newFileMonitor(home)
		if err == nil {
			created <- m
		}
		return m, err
	}
	r := newReceiver(t)
	h.subscribe(identity.Messages, r.srv.URL, nil)
	baselined(t, h, identity.Messages)
	started := time.Now()
	if err := h.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer h.svc.Close()
	awaitSourceReady(t, h, identity.Messages, started)
	m := <-created
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("lost-notification"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	// No file is changed: recovery must bypass the unchanged fingerprint.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("a watcher failure did not immediately reconcile missed notifications")
	}
	awaitCondition(t, "watcher failure warning", func() bool {
		return h.svc.Status().Sources["messages"].Warning == "file_monitor_unavailable:watcher_closed"
	})
	var recovered *fileMonitor
	select {
	case recovered = <-created:
	case <-time.After(7 * time.Second):
		t.Fatal("failed file monitoring was not restarted")
	}
	awaitCondition(t, "monitor recovery status", func() bool {
		status := h.svc.Status().Sources["messages"]
		return status.Monitoring && status.Warning == ""
	})
	if err := h.svc.Close(); err != nil {
		t.Fatal(err)
	}
	// kqueue signals its reader asynchronously when Close returns.
	select {
	case _, open := <-recovered.watcher.Errors:
		if open {
			t.Fatal("monitor error channel remained open after service shutdown")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("service shutdown did not stop the monitor reader")
	}
}

func TestDirectoryReplacementReconcilesBothSources(t *testing.T) {
	h, paths := fileSourceHarness(t, time.Hour)
	r := newReceiver(t)
	for _, integration := range []identity.Integration{identity.Mail, identity.Messages} {
		h.subscribe(integration, r.srv.URL, nil)
		baselined(t, h, integration)
	}
	started := time.Now()
	if err := h.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer h.svc.Close()
	for _, integration := range []identity.Integration{identity.Mail, identity.Messages} {
		awaitSourceReady(t, h, integration, started)
	}
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("during-watch-rebuild"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	// Only Mail emits a file event; rebuilding the shared watcher must also
	// reconcile Messages, whose queued notifications could have been lost.
	dir := filepath.Dir(paths[identity.Mail])
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal"} {
		if err := os.WriteFile(paths[identity.Mail]+suffix, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-r.arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("rebuilding Mail watches did not reconcile the other source")
	}
	deliveries := h.deliveries("")
	if len(deliveries) != 1 || deliveries[0].EventType != TypeMessagesReceived {
		t.Fatal("watcher reconstruction did not preserve the missed message")
	}
}

func TestRevocationStopsWatchingAndRestorationRebaselines(t *testing.T) {
	h, r, path := startMessagesMonitor(t)
	h.auth.deny("c1", identity.ErrClientRevoked)
	h.svc.AuthorizationChanged()
	awaitCondition(t, "revoked source to stop monitoring", func() bool {
		status := h.svc.Status().Sources["messages"]
		return !status.Active && !status.Monitoring && !status.Baselined
	})
	before := sourceCalls(h, identity.Messages)
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 1, MessageID: str("while-revoked"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	appendSourceFile(t, path+"-wal")
	time.Sleep(2 * fileEventDebounce)
	if sourceCalls(h, identity.Messages) != before || len(r.got()) != 0 {
		t.Fatal("the revoked source was still observed")
	}
	h.auth.deny("c1", nil)
	h.svc.AuthorizationChanged()
	awaitCondition(t, "restored source baseline", func() bool {
		return h.svc.Status().Sources["messages"].Monitoring && h.svc.store.source(identity.Messages).Checkpoint == 1
	})
	h.src.addMessage(wireMessage{messageItem: messageItem{
		RowID: 2, MessageID: str("after-restoration"), ChatID: str("chat"), Date: stamp(time.Now()),
	}})
	appendSourceFile(t, path+"-wal")
	select {
	case <-r.arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("restored monitoring did not deliver a new message")
	}
	deliveries := h.deliveries("")
	if len(deliveries) != 1 || eventData(t, h, deliveries[0])["message_id"] != "after-restoration" {
		t.Fatal("restoring monitoring replayed history from the revoked period")
	}
}
