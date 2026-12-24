package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

var testKey = bytes.Repeat([]byte{7}, seal.KeySize)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeAuth struct {
	mu     sync.Mutex
	denied map[string]error
}

func (f *fakeAuth) ClientAllows(clientID string, _ identity.Integration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.denied[clientID]
}

func (f *fakeAuth) deny(clientID string, err error) {
	f.mu.Lock()
	f.denied[clientID] = err
	f.mu.Unlock()
}

type fakeResolver map[string]string

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ip, ok := r[host]; ok {
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
	return nil, fmt.Errorf("no such host %s", host)
}

// wireMessage is a Messages row as the native bridge returns it.
type wireMessage struct {
	messageItem
	Text       string `json:"text"`
	TextStatus string `json:"text_status"`
}

// wireWhatsApp is a WhatsApp row as whatsapp.since returns it.
type wireWhatsApp struct {
	whatsappItem
	Text             *string `json:"text"`
	TranscriptStatus string  `json:"transcript_status,omitempty"`
	VoiceKey         string  `json:"voice_key,omitempty"`
}

// fakeSource answers the native bridge operations used by detection.
type fakeSource struct {
	mu         sync.Mutex
	mail       []mailItem
	messages   []wireMessage
	addresses  []string
	addressErr error
	boxes      []map[string]any
	accounts   []map[string]any
	chats      []map[string]any
	whatsapp   []wireWhatsApp
	waChats    []map[string]any
	waHidden   map[int64]bool
	// transcripts answers whatsapp.transcribe by message ID, after transcribeFailures failed calls.
	transcripts        map[string]string
	transcribeFailures int
	err                error
	calls              map[string]int
}

func (f *fakeSource) Call(_ context.Context, op string, params any, out any, _ ...native.Option) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[op]++
	if f.err != nil {
		return f.err
	}
	p, _ := params.(map[string]any)
	only, _ := p["checkpoint_only"].(bool)
	var resp any
	switch op {
	case "mail.since":
		after, limit := p["after_message_id"].(int64), p["limit"].(int)
		sort.Slice(f.mail, func(i, j int) bool { return f.mail[i].MessageID < f.mail[j].MessageID })
		page := mailPage{Items: []mailItem{}}
		for _, m := range f.mail {
			page.Max = max(page.Max, m.MessageID)
			if !only && m.MessageID > after && len(page.Items) < limit {
				page.Items = append(page.Items, m)
			}
		}
		resp = page
	case "messages.since":
		after, limit := p["after_rowid"].(int64), p["limit"].(int)
		sort.Slice(f.messages, func(i, j int) bool { return f.messages[i].RowID < f.messages[j].RowID })
		items := []wireMessage{}
		var top int64
		for _, m := range f.messages {
			top = max(top, m.RowID)
			if !only && m.RowID > after && len(items) < limit {
				items = append(items, m)
			}
		}
		resp = map[string]any{"items": items, "max_rowid": top}
	case "whatsapp.since":
		after, limit := p["after_rowid"].(int64), p["limit"].(int)
		sort.Slice(f.whatsapp, func(i, j int) bool { return f.whatsapp[i].RowID < f.whatsapp[j].RowID })
		items := []wireWhatsApp{}
		var top int64
		for _, m := range f.whatsapp {
			top = max(top, m.RowID)
			if !only && !f.waHidden[m.RowID] && m.RowID > after && len(items) < limit {
				items = append(items, m)
			}
		}
		resp = map[string]any{"items": items, "max_rowid": top}
	case "whatsapp.search_chats":
		resp = map[string]any{"items": f.waChats, "has_more": false}
	case "whatsapp.transcribe":
		if f.transcribeFailures > 0 {
			f.transcribeFailures--
			return errors.New("bridge exited")
		}
		items := []map[string]any{}
		for _, id := range p["message_ids"].([]string) {
			items = append(items, map[string]any{"message_id": id, "transcript_status": "ok", "text": "🎤 " + f.transcripts[id]})
		}
		resp = map[string]any{"items": items}
	case "mail.accounts":
		if f.addressErr != nil {
			return f.addressErr
		}
		resp = map[string]any{"items": []map[string]any{{"email_addresses": f.addresses}}}
	case "mail.index_mailboxes":
		resp = map[string]any{"items": f.boxes, "accounts": f.accounts}
	case "messages.search_chats":
		resp = map[string]any{"items": f.chats, "has_more": false}
	default:
		return fmt.Errorf("unexpected op %s", op)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (f *fakeSource) addMail(item mailItem) {
	f.mu.Lock()
	f.mail = append(f.mail, item)
	f.mu.Unlock()
}

func (f *fakeSource) addWhatsApp(item wireWhatsApp) {
	f.mu.Lock()
	f.whatsapp = append(f.whatsapp, item)
	f.mu.Unlock()
}

// hideWhatsApp stops returning a row, as when its chat is hidden or locked.
// The row still counts toward max_rowid.
func (f *fakeSource) hideWhatsApp(row int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.waHidden == nil {
		f.waHidden = map[int64]bool{}
	}
	f.waHidden[row] = true
}

func (f *fakeSource) addMessage(item wireMessage) {
	f.mu.Lock()
	f.messages = append(f.messages, item)
	f.mu.Unlock()
}

type recorded struct {
	header http.Header
	body   []byte
}

// receiver is a webhook endpoint that records requests.
type receiver struct {
	mu       sync.Mutex
	requests []recorded
	status   int
	headers  map[string]string
	block    chan struct{}
	arrived  chan struct{}
	srv      *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{status: http.StatusNoContent, arrived: make(chan struct{}, 16)}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, recorded{header: req.Header.Clone(), body: body})
		status, headers, block := r.status, r.headers, r.block
		r.mu.Unlock()
		r.arrived <- struct{}{}
		if block != nil {
			select {
			case <-block:
			case <-req.Context().Done():
			}
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) respond(status int, headers map[string]string) {
	r.mu.Lock()
	r.status, r.headers = status, headers
	r.mu.Unlock()
}

func (r *receiver) got() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recorded(nil), r.requests...)
}

type harness struct {
	t      *testing.T
	dir    string
	clock  *fakeClock
	auth   *fakeAuth
	src    *fakeSource
	sealer *seal.Sealer
	dns    fakeResolver
	svc    *Service
}

var testStart = time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)

func newHarness(t *testing.T) *harness {
	t.Helper()
	sealer := &seal.Sealer{}
	if err := sealer.Unlock(testKey); err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:      t,
		dir:    t.TempDir(),
		clock:  &fakeClock{t: testStart},
		auth:   &fakeAuth{denied: map[string]error{}},
		src:    &fakeSource{calls: map[string]int{}, addresses: []string{"owner@example.com"}},
		sealer: sealer,
		dns:    fakeResolver{"hooks.example.net": "93.184.216.34", "internal.example.net": "10.1.2.3"},
	}
	h.open(sealer)
	return h
}

// open (re)opens the service on the harness directory, as after a restart.
func (h *harness) open(sealer *seal.Sealer) {
	h.t.Helper()
	svc, err := New(Options{
		Dir: h.dir, Identity: h.auth, Sealer: sealer, Bridge: h.src, Now: h.clock.Now,
		Resolver: h.dns, DisableProbe: true, DisableWatch: true, WhatsAppVoice: integrations.NewWhatsAppVoice(h.src, nil),
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.svc = svc
	h.t.Cleanup(func() { _ = svc.Close() })
}

func (h *harness) restart(sealer *seal.Sealer) {
	h.t.Helper()
	if err := h.svc.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.open(sealer)
}

func (h *harness) call(op func(context.Context, json.RawMessage) (any, error), in map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		h.t.Fatal(err)
	}
	out, err := op(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	m, _ := out.(map[string]any)
	return m, nil
}

// subscribe creates a subscription for client c1 and returns it with its
// one-time secret.
func (h *harness) subscribe(integration identity.Integration, url string, extra map[string]any) (subscriptionView, []byte) {
	h.t.Helper()
	in := map[string]any{"client_id": "c1", "integration": integration, "name": "Test", "url": url, "approve_private_destination": true}
	for k, v := range extra {
		in[k] = v
	}
	out, err := h.call(h.svc.opCreate, in)
	if err != nil {
		h.t.Fatalf("create subscription: %v", err)
	}
	secret, err := ParseSecret(out["secret"].(string))
	if err != nil {
		h.t.Fatal(err)
	}
	return out["subscription"].(subscriptionView), secret
}

func (h *harness) poll(integration identity.Integration) {
	h.svc.pollSource(context.Background(), integration, false)
}

// deliver runs one attempt for every due delivery.
func (h *harness) deliver() {
	h.t.Helper()
	ids, err := h.svc.store.dueDeliveries(h.clock.Now(), 100)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, id := range ids {
		h.svc.attempt(context.Background(), id)
	}
}

func (h *harness) deliveries(subscriptionID string) []Delivery {
	h.t.Helper()
	items, err := h.svc.store.deliveries(func(d *Delivery) bool {
		return subscriptionID == "" || d.SubscriptionID == subscriptionID
	}, 1000)
	if err != nil {
		h.t.Fatal(err)
	}
	return items
}

func str(s string) *string { return &s }

func stamp(t time.Time) *string { return str(t.UTC().Format(time.RFC3339)) }

var nextRow int64 = 1000

func inboxMail(received time.Time, from, subject, messageID string) mailItem {
	nextRow++
	return mailItem{
		MessageID: nextRow, Subject: str(subject), From: &Person{Address: from}, To: []Person{{Address: "owner@example.com"}},
		DateReceived: stamp(received), AccountID: str("ACCOUNT-1"), Mailbox: str("INBOX"), InternetMessageID: str(messageID),
	}
}
