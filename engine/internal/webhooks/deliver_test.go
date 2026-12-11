package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

// captureOne subscribes to Mail at url, observes one new message, and
// returns the subscription, its secret, and the queued delivery.
func captureOne(t *testing.T, h *harness, url string, extra map[string]any) (subscriptionView, []byte, Delivery) {
	t.Helper()
	sub, secret := h.subscribe(identity.Mail, url, extra)
	baselined(t, h, identity.Mail)
	h.clock.Advance(5 * time.Second)
	h.src.addMail(inboxMail(h.clock.Now(), "sender@example.org", "Quarterly numbers", "<q@example.org>"))
	h.poll(identity.Mail)
	got := h.deliveries(sub.ID)
	if len(got) != 1 {
		t.Fatalf("want 1 queued delivery, got %d", len(got))
	}
	return sub, secret, got[0]
}

func (h *harness) delivery(id string) Delivery {
	h.t.Helper()
	d, err := h.svc.store.delivery(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return d
}

func TestDeliveryIsSignedJSONWithMetadataOnly(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	sub, secret, queued := captureOne(t, h, rcv.srv.URL+"/hook", nil)
	h.deliver()

	reqs := rcv.got()
	if len(reqs) != 1 {
		t.Fatalf("want 1 request, got %d", len(reqs))
	}
	req := reqs[0]
	if ct := req.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	ts, _ := strconv.ParseInt(req.header.Get("webhook-timestamp"), 10, 64)
	if ts != h.clock.Now().Unix() {
		t.Errorf("timestamp %d, want %d", ts, h.clock.Now().Unix())
	}
	if req.header.Get("webhook-id") != queued.ID || req.header.Get("Footbridge-Event-ID") != queued.EventID || req.header.Get("Footbridge-Attempt") != "1" {
		t.Errorf("unexpected identity headers %v", req.header)
	}
	if !Verify(secret, queued.ID, ts, req.body, req.header.Get("webhook-signature")) {
		t.Fatal("signature does not verify with the subscription secret")
	}
	if Verify(secret, queued.ID, ts, append(bytes.Clone(req.body), ' '), req.header.Get("webhook-signature")) {
		t.Fatal("signature verified over modified bytes")
	}

	var payload struct {
		SchemaVersion  string         `json:"schema_version"`
		EventID        string         `json:"event_id"`
		EventType      string         `json:"event_type"`
		SubscriptionID string         `json:"subscription_id"`
		Source         map[string]any `json:"source"`
		OccurredAt     *time.Time     `json:"occurred_at"`
		ObservedAt     time.Time      `json:"observed_at"`
		Data           map[string]any `json:"data"`
	}
	if err := json.Unmarshal(req.body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SchemaVersion != SchemaVersion || payload.EventID != queued.EventID || payload.EventType != TypeMailReceived || payload.SubscriptionID != sub.ID {
		t.Errorf("unexpected envelope %+v", payload)
	}
	if payload.Source["integration"] != "mail" || payload.Source["account_id"] != "ACCOUNT-1" || payload.Source["instance_id"] == "" {
		t.Errorf("unexpected source %v", payload.Source)
	}
	if payload.OccurredAt == nil || payload.ObservedAt.IsZero() {
		t.Errorf("missing timestamps: occurred %v observed %v", payload.OccurredAt, payload.ObservedAt)
	}
	if payload.Data["body_state"] != BodyNotRequested || payload.Data["body"] != nil || payload.Data["subject"] != "Quarterly numbers" {
		t.Errorf("unexpected data %v", payload.Data)
	}

	d := h.delivery(queued.ID)
	if d.State != StateDelivered || d.DeliveredAt == nil || d.Attempts != 1 || d.LastStatus != http.StatusNoContent {
		t.Fatalf("unexpected delivery state %+v", d)
	}
}

func TestMessageSenderNameFollowsReceivingClientsContactsGrant(t *testing.T) {
	h := newHarness(t)
	store, err := identity.OpenStore(filepath.Join(h.dir, "private", "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	h.svc.identity = store
	for _, app := range []identity.Integration{identity.Messages, identity.Contacts} {
		if err := store.SetIntegrationEnabled(app, true); err != nil {
			t.Fatal(err)
		}
	}
	receivers := []*receiver{newReceiver(t), newReceiver(t)}
	for i, r := range receivers {
		c, _, err := store.CreateClient("fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetGrant(c.ID, identity.Messages, true); err != nil {
			t.Fatal(err)
		}
		if err := store.SetGrant(c.ID, identity.Contacts, i == 0); err != nil {
			t.Fatal(err)
		}
		h.subscribe(identity.Messages, r.srv.URL, map[string]any{"client_id": c.ID, "include_body": i == 1})
	}
	baselined(t, h, identity.Messages)
	msg := wireMessage{messageItem: messageItem{RowID: 1, MessageID: str("fixture"), ChatID: str("chat"), Date: stamp(h.clock.Now())}, Text: "body", TextStatus: "ok"}
	msg.Sender = &struct {
		Handle *string `json:"handle"`
		Name   *string `json:"name"`
	}{str("fixture@example.org"), str("Fixture Contact")}
	h.src.addMessage(msg)
	h.poll(identity.Messages)
	receivers[0].respond(http.StatusServiceUnavailable, map[string]string{"Retry-After": "120"})
	h.deliver()
	check := func(r *receiver, n int, wantName string, wantBody bool) {
		t.Helper()
		got := r.got()
		if len(got) != n {
			t.Fatalf("got %d requests; want %d", len(got), n)
		}
		var payload struct{ Data MessagesData }
		if err := json.Unmarshal(got[n-1].body, &payload); err != nil {
			t.Fatal(err)
		}
		sender := payload.Data.Sender
		if sender == nil || sender.Handle != "fixture@example.org" || deref(sender.Name) != wantName || (payload.Data.Body != nil) != wantBody {
			t.Errorf("incorrect sender or body for receiver (name allowed: %t, body requested: %t)", wantName != "", wantBody)
		}
	}
	check(receivers[0], 1, "Fixture Contact", false)
	check(receivers[1], 1, "", true)
	if err := store.SetIntegrationEnabled(identity.Contacts, false); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(120 * time.Second)
	h.deliver()
	check(receivers[0], 2, "", false)
}

func TestRetryAfterAndStableIdentityAcrossAttempts(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	rcv.respond(http.StatusServiceUnavailable, map[string]string{"Retry-After": "120"})
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)

	h.deliver()
	d := h.delivery(queued.ID)
	if d.State != StatePending || d.Attempts != 1 || d.LastStatus != http.StatusServiceUnavailable {
		t.Fatalf("unexpected state after 503: %+v", d)
	}
	if want := h.clock.Now().Add(120 * time.Second); d.NextAttemptAt == nil || d.NextAttemptAt.Before(want) {
		t.Fatalf("Retry-After ignored: next %v, want >= %v", d.NextAttemptAt, want)
	}
	h.deliver()
	if n := len(rcv.got()); n != 1 {
		t.Fatalf("retried before Retry-After elapsed: %d requests", n)
	}

	rcv.respond(http.StatusOK, nil)
	h.clock.Advance(120 * time.Second)
	h.deliver()
	reqs := rcv.got()
	if len(reqs) != 2 {
		t.Fatalf("want 2 requests, got %d", len(reqs))
	}
	if reqs[0].header.Get("webhook-id") != reqs[1].header.Get("webhook-id") || reqs[1].header.Get("Footbridge-Event-ID") != queued.EventID {
		t.Fatal("event identity changed between attempts")
	}
	if reqs[1].header.Get("Footbridge-Attempt") != "2" {
		t.Fatalf("attempt header %q", reqs[1].header.Get("Footbridge-Attempt"))
	}
	if d := h.delivery(queued.ID); d.State != StateDelivered {
		t.Fatalf("not delivered: %+v", d)
	}
}

func TestNetworkFailuresRetryUntilTheWindowCloses(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)
	rcv.srv.Close()

	h.deliver()
	d := h.delivery(queued.ID)
	if d.State != StatePending || d.LastStatus != 0 || d.LastError == "" {
		t.Fatalf("network failure not retried: %+v", d)
	}
	h.clock.Advance(retryWindow + time.Hour)
	h.deliver()
	if d := h.delivery(queued.ID); d.State != StateFailed || d.Reason != reasonRetryExhausted {
		t.Fatalf("want failed after the retry window, got %+v", d)
	}
}

func TestPermanentFailureIsDeadLetteredAndReplayable(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	rcv.respond(http.StatusGone, nil)
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)

	if _, err := h.call(h.svc.opReplay, map[string]any{"delivery_id": queued.ID}); err == nil {
		t.Fatal("replayed a pending delivery")
	}
	h.deliver()
	d := h.delivery(queued.ID)
	if d.State != StateFailed || d.Reason != reasonRejected {
		t.Fatalf("410 not treated as permanent: %+v", d)
	}
	out, err := h.call(h.svc.opDeliveries, map[string]any{"state": StateFailed})
	if err != nil || len(out["items"].([]Delivery)) != 1 {
		t.Fatalf("dead letter not listed: %v %v", out, err)
	}

	rcv.respond(http.StatusOK, nil)
	out, err = h.call(h.svc.opReplay, map[string]any{"delivery_id": queued.ID})
	if err != nil {
		t.Fatal(err)
	}
	replay := out["delivery"].(Delivery)
	h.deliver()
	reqs := rcv.got()
	if len(reqs) != 2 {
		t.Fatalf("want 2 requests, got %d", len(reqs))
	}
	last := reqs[1]
	if last.header.Get("Footbridge-Replay-Of") != queued.ID || last.header.Get("webhook-id") != replay.ID || last.header.Get("Footbridge-Event-ID") != queued.EventID {
		t.Fatalf("unexpected replay headers %v", last.header)
	}
	var first, second map[string]any
	_ = json.Unmarshal(reqs[0].body, &first)
	_ = json.Unmarshal(last.body, &second)
	if first["event_id"] != second["event_id"] {
		t.Fatal("replay changed the event_id")
	}
	if d := h.delivery(replay.ID); d.State != StateDelivered {
		t.Fatalf("replay not delivered: %+v", d)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	h := newHarness(t)
	elsewhere := newReceiver(t)
	rcv := newReceiver(t)
	rcv.respond(http.StatusFound, map[string]string{"Location": elsewhere.srv.URL})
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)
	h.deliver()

	if n := len(elsewhere.got()); n != 0 {
		t.Fatalf("redirect was followed: %d requests", n)
	}
	if d := h.delivery(queued.ID); d.State != StateFailed || d.Reason != reasonRedirect {
		t.Fatalf("unexpected state %+v", d)
	}
}

func TestAuthorizationIsRecheckedBeforeDelivery(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)

	// The grant is removed without any notification reaching the service.
	h.auth.deny("c1", identity.ErrIntegrationDenied)
	h.deliver()
	if n := len(rcv.got()); n != 0 {
		t.Fatalf("delivered after access was removed: %d", n)
	}
	if d := h.delivery(queued.ID); d.State != StateCancelled || d.Reason != reasonIntegrationDenied {
		t.Fatalf("unexpected state %+v", d)
	}
}

func TestRevocationCancelsQueuedAndInFlightDeliveries(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	block := make(chan struct{})
	rcv.block = block
	t.Cleanup(func() { close(block) })
	sub, _, first := captureOne(t, h, rcv.srv.URL, nil)
	h.clock.Advance(time.Second)
	h.src.addMail(inboxMail(h.clock.Now(), "sender@example.org", "Second", "<second@example.org>"))
	h.poll(identity.Mail)
	if n := len(h.deliveries(sub.ID)); n != 2 {
		t.Fatalf("want 2 deliveries, got %d", n)
	}

	// One subscription is attempted at a time, so the first delivery is in
	// flight while the second waits in the queue.
	h.svc.deliverDue(context.Background())
	select {
	case <-rcv.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the attempt never reached the receiver")
	}
	h.auth.deny("c1", identity.ErrClientRevoked)
	h.svc.AuthorizationChanged()
	waited := make(chan struct{})
	go func() { h.svc.wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("revocation did not cancel the in-flight attempt")
	}

	for _, d := range h.deliveries(sub.ID) {
		if d.State != StateCancelled || d.Reason != reasonClientRevoked {
			t.Fatalf("delivery %s not cancelled: %+v", d.ID, d)
		}
	}
	if d := h.delivery(first.ID); d.Attempts != 1 {
		t.Fatalf("the in-flight attempt should be recorded, got %d attempts", d.Attempts)
	}
	if n := len(rcv.got()); n != 1 {
		t.Fatalf("queued delivery was sent after revocation: %d requests", n)
	}
}

func TestRemovingAClientDeletesItsSubscriptions(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)
	h.auth.deny("c1", identity.ErrClientNotFound)
	h.svc.ClientRemoved("c1")

	out, err := h.call(h.svc.opList, nil)
	if err != nil {
		t.Fatal(err)
	}
	if items := out["items"].([]subscriptionView); len(items) != 0 {
		t.Fatalf("subscriptions survived client removal: %d", len(items))
	}
	if d := h.delivery(queued.ID); d.State != StateCancelled {
		t.Fatalf("pending delivery not cancelled: %+v", d)
	}
}

func TestDisablingASubscriptionCancelsQueuedDeliveries(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	sub, _, queued := captureOne(t, h, rcv.srv.URL, nil)
	if _, err := h.call(h.svc.opUpdate, map[string]any{"id": sub.ID, "enabled": false}); err != nil {
		t.Fatal(err)
	}
	h.deliver()
	if n := len(rcv.got()); n != 0 {
		t.Fatalf("delivered for a disabled subscription: %d", n)
	}
	if d := h.delivery(queued.ID); d.State != StateCancelled || d.Reason != reasonSubscriptionDisabled {
		t.Fatalf("unexpected state %+v", d)
	}
}

func TestLockedSecretsPostponeWithoutConsumingAttempts(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)

	locked := &seal.Sealer{}
	h.restart(locked)
	if !h.svc.Status().Locked {
		t.Fatal("status does not report locked secrets")
	}
	h.deliver()
	d := h.delivery(queued.ID)
	if len(rcv.got()) != 0 || d.Attempts != 0 || d.State != StatePending {
		t.Fatalf("attempted while locked: %+v", d)
	}

	if err := locked.Unlock(testKey); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(lockedDelay)
	h.deliver()
	if d := h.delivery(queued.ID); d.State != StateDelivered || d.Attempts != 1 {
		t.Fatalf("not delivered after unlock: %+v", d)
	}
}

func TestInterruptedAttemptRetriesAfterRestart(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	block := make(chan struct{})
	rcv.block = block
	_, _, queued := captureOne(t, h, rcv.srv.URL, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.svc.attempt(ctx, queued.ID); close(done) }()
	<-rcv.arrived
	cancel() // the engine stops while the request is outstanding
	<-done
	close(block)
	h.restart(h.sealer)

	d := h.delivery(queued.ID)
	if d.State != StatePending || d.Attempts != 1 {
		t.Fatalf("lease not kept across restart: %+v", d)
	}
	h.deliver()
	if n := len(rcv.got()); n != 1 {
		t.Fatalf("retried before the lease expired: %d requests", n)
	}
	rcv.mu.Lock()
	rcv.block = nil
	rcv.mu.Unlock()
	h.clock.Advance(leaseDuration)
	h.deliver()
	reqs := rcv.got()
	if len(reqs) != 2 || reqs[1].header.Get("webhook-id") != queued.ID || reqs[1].header.Get("Footbridge-Attempt") != "2" {
		t.Fatalf("unexpected retry after restart: %d requests", len(reqs))
	}
	if d := h.delivery(queued.ID); d.State != StateDelivered {
		t.Fatalf("not delivered: %+v", d)
	}
}

func TestRotationSignsWithBothSecretsDuringOverlap(t *testing.T) {
	h := newHarness(t)
	rcv := newReceiver(t)
	sub, oldSecret := h.subscribe(identity.Mail, rcv.srv.URL, nil)
	out, err := h.call(h.svc.opRotate, map[string]any{"id": sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	newSecret, err := ParseSecret(out["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}

	verify := func() (oldOK, newOK bool) {
		t.Helper()
		if _, err := h.call(h.svc.opTest, map[string]any{"id": sub.ID}); err != nil {
			t.Fatal(err)
		}
		h.deliver()
		reqs := rcv.got()
		last := reqs[len(reqs)-1]
		ts, _ := strconv.ParseInt(last.header.Get("webhook-timestamp"), 10, 64)
		id, sig := last.header.Get("webhook-id"), last.header.Get("webhook-signature")
		return Verify(oldSecret, id, ts, last.body, sig), Verify(newSecret, id, ts, last.body, sig)
	}
	if oldOK, newOK := verify(); !oldOK || !newOK {
		t.Fatalf("during overlap: old %v new %v", oldOK, newOK)
	}
	h.clock.Advance(rotationOverlap + time.Second)
	if oldOK, newOK := verify(); oldOK || !newOK {
		t.Fatalf("after overlap: old %v new %v", oldOK, newOK)
	}
}

func TestMessageBodiesAreOptIn(t *testing.T) {
	h := newHarness(t)
	plain, withBody := newReceiver(t), newReceiver(t)
	h.subscribe(identity.Messages, plain.srv.URL, nil)
	h.subscribe(identity.Messages, withBody.srv.URL, map[string]any{"include_body": true})
	baselined(t, h, identity.Messages)
	h.clock.Advance(5 * time.Second)
	const text = "The gate code is 4821"
	h.src.addMessage(wireMessage{
		messageItem: messageItem{RowID: 77, MessageID: str("GUID-77"), ChatID: str("chat-1"), Date: stamp(h.clock.Now())},
		Text:        text,
	})
	h.poll(identity.Messages)
	h.deliver()

	if reqs := plain.got(); len(reqs) != 1 || bytes.Contains(reqs[0].body, []byte(text)) {
		t.Fatalf("metadata-only subscription received the body (%d requests)", len(reqs))
	}
	reqs := withBody.got()
	if len(reqs) != 1 {
		t.Fatalf("want 1 request, got %d", len(reqs))
	}
	var payload struct {
		Data MessagesData `json:"data"`
	}
	if err := json.Unmarshal(reqs[0].body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.BodyState != BodyAvailable || payload.Data.Body == nil || payload.Data.Body.Text != text {
		t.Fatalf("unexpected body %+v", payload.Data)
	}
}

func TestDestinationsAreValidatedAndPinned(t *testing.T) {
	h := newHarness(t)
	create := func(url string, approve bool) error {
		_, err := h.call(h.svc.opCreate, map[string]any{
			"client_id": "c1", "integration": "mail", "name": "Dest", "url": url, "approve_private_destination": approve,
		})
		return err
	}
	for _, tc := range []struct {
		url     string
		approve bool
		ok      bool
	}{
		{"https://hooks.example.net/in", false, true},
		{"https://127.0.0.1/hook", false, false},
		{"https://internal.example.net/hook", false, false},
		{"https://internal.example.net/hook", true, true},
		{"http://hooks.example.net/in", false, false},
		{"https://user:pass@hooks.example.net/in", false, false},
		{"https://169.254.169.254/latest/meta-data", true, false},
		{"https://[::ffff:10.0.0.1]/hook", false, false},
		{"ftp://hooks.example.net/in", false, false},
		{"https://hooks.example.net/in#frag", false, false},
	} {
		if err := create(tc.url, tc.approve); (err == nil) != tc.ok {
			t.Errorf("create %s (approve %v): err %v, want ok %v", tc.url, tc.approve, err, tc.ok)
		}
	}

	// DNS rebinding: a name that was public at creation must not reach a
	// private address at delivery time.
	h.dns["rebind.example.net"] = "93.184.216.34"
	sub, _ := h.subscribe(identity.Messages, "https://rebind.example.net/hook", map[string]any{"approve_private_destination": false})
	h.dns["rebind.example.net"] = "127.0.0.1"
	out, err := h.call(h.svc.opTest, map[string]any{"id": sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	h.deliver()
	d := h.delivery(out["delivery"].(Delivery).ID)
	if d.State != StatePending || d.LastError != "destination:destination_private" {
		t.Fatalf("rebinding to a private address was not blocked: %+v", d)
	}
}

func TestPruneKeepsPendingEvents(t *testing.T) {
	h := newHarness(t)
	ok := newReceiver(t)
	down := newReceiver(t)
	down.respond(http.StatusServiceUnavailable, nil)
	_, _, delivered := captureOne(t, h, ok.srv.URL, nil)
	h.deliver()

	pendingSub, _ := h.subscribe(identity.Messages, down.srv.URL, nil)
	out, err := h.call(h.svc.opTest, map[string]any{"id": pendingSub.ID})
	if err != nil {
		t.Fatal(err)
	}
	pending := out["delivery"].(Delivery)
	h.deliver()

	h.clock.Advance(retention + time.Hour)
	if err := h.svc.store.prune(h.clock.Now().Add(-retention)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.store.delivery(delivered.ID); err == nil {
		t.Fatal("old final delivery was not pruned")
	}
	if _, err := h.svc.store.event(delivered.EventID); err == nil {
		t.Fatal("old event without pending deliveries was not pruned")
	}
	if _, err := h.svc.store.event(pending.EventID); err != nil {
		t.Fatalf("event with a pending delivery was pruned: %v", err)
	}
}

func TestStandardWebhooksSignatureVector(t *testing.T) {
	secret, err := ParseSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"test": 2432232314}`)
	const want = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	if got := Sign(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, body); got != want {
		t.Fatalf("Sign = %s, want %s", got, want)
	}
	if !Verify(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, body, "v1,bm90LWl0 "+want) {
		t.Fatal("Verify rejected a valid signature in a multi-signature header")
	}
	if Verify(secret, "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265331, body, want) {
		t.Fatal("Verify accepted a signature for a different timestamp")
	}
	if got, _ := ParseSecret(FormatSecret(secret)); !bytes.Equal(got, secret) {
		t.Fatal("FormatSecret does not round-trip")
	}
}

func TestClassifyAddresses(t *testing.T) {
	for addr, want := range map[string]error{
		"93.184.216.34":       nil,
		"2606:4700::1111":     nil,
		"64:ff9b::5db8:d822":  nil,
		"10.0.0.1":            errPrivate,
		"127.0.0.1":           errPrivate,
		"::1":                 errPrivate,
		"100.64.1.1":          errPrivate,
		"fd00::1":             errPrivate,
		"::ffff:192.168.1.10": errPrivate,
		"64:ff9b::a00:1":      errPrivate,
		"169.254.169.254":     errDenied,
		"fe80::1":             errDenied,
		"0.0.0.0":             errDenied,
		"224.0.0.1":           errDenied,
		"192.0.2.1":           errDenied,
		"2001:db8::1":         errDenied,
		"2002:a00:1::":        errDenied,
		"255.255.255.255":     errDenied,
	} {
		if got := classify(mustAddr(t, addr)); got != want {
			t.Errorf("classify(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestDeliveryConcurrencyIsBounded(t *testing.T) {
	h := newHarness(t)
	var (
		mu       sync.Mutex
		active   int
		maxSeen  int
		requests int
	)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		active++
		requests++
		maxSeen = max(maxSeen, active)
		mu.Unlock()
		<-release
		mu.Lock()
		active--
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	for i := 0; i < maxConcurrentDeliveries+3; i++ {
		sub, _ := h.subscribe(identity.Mail, srv.URL+"/"+strings.Repeat("x", i), nil)
		if _, err := h.call(h.svc.opTest, map[string]any{"id": sub.ID}); err != nil {
			t.Fatal(err)
		}
	}
	h.svc.deliverDue(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := requests
		mu.Unlock()
		if n >= maxConcurrentDeliveries || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	h.svc.wg.Wait()
	if maxSeen > maxConcurrentDeliveries {
		t.Fatalf("%d concurrent deliveries, limit %d", maxSeen, maxConcurrentDeliveries)
	}
	if requests != maxConcurrentDeliveries {
		t.Fatalf("one pass started %d attempts, want %d", requests, maxConcurrentDeliveries)
	}
}

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	addr, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}
