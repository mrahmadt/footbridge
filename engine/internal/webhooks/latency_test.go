package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// Opt in because both experiments use a real clock and 100 synthetic events.
func TestLocalDeliveryLatency(t *testing.T) {
	if os.Getenv("FOOTBRIDGE_MEASURE_WEBHOOKS") != "1" {
		t.Skip("set FOOTBRIDGE_MEASURE_WEBHOOKS=1 for the real-clock synthetic load test")
	}
	t.Run("polling", func(t *testing.T) { measureLocalDeliveryLatency(t, false) })
	t.Run("file_events", func(t *testing.T) { measureLocalDeliveryLatency(t, true) })
}

func measureLocalDeliveryLatency(t *testing.T, fileEvents bool) {
	const pairs = 50
	type receipt struct {
		payload Payload
		arrived time.Time
	}
	got := make(chan receipt, pairs*2)
	secrets := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrival := time.Now()
		body, err := io.ReadAll(r.Body)
		var p Payload
		ts, parseErr := strconv.ParseInt(r.Header.Get("webhook-timestamp"), 10, 64)
		if err != nil || parseErr != nil || json.Unmarshal(body, &p) != nil ||
			!Verify(secrets[p.SubscriptionID], r.Header.Get("webhook-id"), ts, body, r.Header.Get("webhook-signature")) {
			t.Error("receiver could not authenticate delivery")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case got <- receipt{p, arrival}:
		default:
			t.Error("unexpected extra delivery")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	var h *harness
	var paths map[identity.Integration]string
	if fileEvents {
		h, paths = fileSourceHarness(t, defaultPollInterval)
	} else {
		h = newHarness(t)
	}
	h.svc.now = time.Now
	for _, app := range []identity.Integration{identity.Mail, identity.Messages} {
		sub, secret := h.subscribe(app, server.URL, nil)
		secrets[sub.ID] = secret
		baselined(t, h, app)
	}
	started := time.Now()
	if err := h.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer h.svc.Close()
	if fileEvents {
		for _, app := range []identity.Integration{identity.Mail, identity.Messages} {
			awaitSourceReady(t, h, app, started)
		}
	}

	available := map[string]time.Time{}
	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()
	for i := 1; i <= pairs; i++ {
		<-tick.C
		now := time.Now()
		key := fmt.Sprintf("fixture-%d", i)
		available["mail"+key] = now
		h.src.addMail(inboxMail(now, "test@example.invalid", key, key))
		if fileEvents {
			appendSourceFile(t, paths[identity.Mail]+"-wal")
		}
		now = time.Now()
		available["messages"+key] = now
		h.src.addMessage(wireMessage{messageItem: messageItem{
			RowID: int64(i), MessageID: &key, ChatID: str("test-chat"), Date: stamp(now),
		}})
		if fileEvents {
			appendSourceFile(t, paths[identity.Messages]+"-wal")
		}
	}
	var detection, delivery, total []time.Duration
	deadline := time.After(35 * time.Second)
	for len(available) > 0 {
		select {
		case r := <-got:
			var data struct {
				Subject string `json:"subject"`
				ID      any    `json:"message_id"`
			}
			if err := json.Unmarshal(r.payload.Data, &data); err != nil {
				t.Fatal(err)
			}
			key := data.Subject
			if r.payload.EventType == TypeMessagesReceived {
				key, _ = data.ID.(string)
			}
			id := r.payload.Source.Integration + key
			start, ok := available[id]
			if !ok {
				t.Fatalf("unexpected or duplicate fixture %q", id)
			}
			delete(available, id)
			detection = append(detection, r.payload.ObservedAt.Sub(start))
			delivery = append(delivery, r.arrived.Sub(r.payload.ObservedAt))
			total = append(total, r.arrived.Sub(start))
		case <-deadline:
			t.Fatalf("%d fixtures never reached the receiver", len(available))
		}
	}
	for _, metric := range []struct {
		name string
		data []time.Duration
	}{{"available to observed", detection}, {"observed to receiver", delivery}, {"available to receiver", total}} {
		slices.Sort(metric.data)
		t.Logf("%s (n=100): p50=%v p95=%v p99=%v", metric.name, metric.data[49], metric.data[94], metric.data[98])
	}
	if total[49] >= 10*time.Second || total[94] >= 30*time.Second {
		t.Error("synthetic loopback delivery exceeded the proposed latency targets")
	}
	if fileEvents && (detection[94] >= time.Second || total[94] >= 2*time.Second) {
		t.Error("file-event detection p95 exceeded 1s or delivery p95 exceeded 2s")
	}
	st, err := os.Stat(filepath.Join(h.dir, "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("webhook store after delivery: %d bytes", st.Size())
}
