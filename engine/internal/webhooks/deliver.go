package webhooks

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
)

const (
	maxConcurrentDeliveries = 4
	requestTimeout          = 15 * time.Second
	// leaseDuration covers one attempt; a crash mid-attempt retries after it.
	leaseDuration = 60 * time.Second
	retryWindow   = 72 * time.Hour
	maxAttempts   = 80
	maxBackoff    = time.Hour
	firstBackoff  = 5 * time.Second
	// maxBodyChars bounds an opted-in body.
	maxBodyChars = 64_000
	// bodyGrace lets late-arriving bodies (Mail downloads them after the
	// headers) appear before the event is sent without one.
	bodyGrace      = 30 * time.Second
	bodyRetryDelay = 5 * time.Second
	// voiceGrace lets WhatsApp download a voice message so the event can carry its transcript.
	voiceGrace  = 2 * time.Minute
	lockedDelay = 30 * time.Second
	maxResponse = 64 << 10
	userAgent   = "Footbridge-Webhooks/1"
)

// Cancellation and failure reasons.
const (
	reasonSubscriptionDeleted  = "subscription_deleted"
	reasonSubscriptionDisabled = "subscription_disabled"
	reasonClientRevoked        = "client_revoked"
	reasonClientRemoved        = "client_removed"
	reasonIntegrationDenied    = "integration_disabled"
	reasonFilterChanged        = "filter_changed"
	reasonEventExpired         = "event_expired"
	reasonRetryExhausted       = "retry_window_exhausted"
	reasonRedirect             = "redirect_rejected"
	reasonRejected             = "rejected_by_receiver"
	reasonDestination          = "destination_invalid"
	reasonConfig               = "configuration_unreadable"
)

func authorizationReason(err error) string {
	switch {
	case errors.Is(err, identity.ErrClientNotFound):
		return reasonClientRemoved
	case errors.Is(err, identity.ErrClientRevoked):
		return reasonClientRevoked
	default:
		return reasonIntegrationDenied
	}
}

// deliverDue starts attempts for due deliveries, up to the concurrency
// limit, with at most one attempt per subscription at a time so a receiver
// sees a subscription's events in order of attempt.
func (s *Service) deliverDue(ctx context.Context) {
	now := s.now()
	s.mu.Lock()
	free := maxConcurrentDeliveries - len(s.inFlight)
	s.mu.Unlock()
	if free <= 0 {
		return
	}
	ids, err := s.store.dueDeliveries(now, 64)
	if err != nil {
		s.logf("webhooks: reading the delivery queue failed")
		return
	}
	for _, id := range ids {
		if free <= 0 {
			return
		}
		d, err := s.store.delivery(id)
		if err != nil || d.final() {
			continue
		}
		s.mu.Lock()
		busy := s.subscriptionBusy(d.SubscriptionID) || s.inFlight[d.ID] != nil
		var attempt *inFlight
		if !busy {
			attemptCtx, cancel := context.WithCancel(ctx)
			attempt = &inFlight{ctx: attemptCtx, cancel: cancel, subscriptionID: d.SubscriptionID, clientID: d.ClientID}
			s.inFlight[d.ID] = attempt
			s.wg.Add(1)
		}
		s.mu.Unlock()
		if busy {
			continue
		}
		free--
		go func(d Delivery, attempt *inFlight) {
			defer s.wg.Done()
			defer func() {
				attempt.cancel()
				s.mu.Lock()
				delete(s.inFlight, d.ID)
				s.mu.Unlock()
				s.wakeDelivery()
			}()
			s.attempt(attempt.ctx, d.ID)
		}(d, attempt)
	}
}

func (s *Service) subscriptionBusy(id string) bool {
	for _, f := range s.inFlight {
		if f.subscriptionID == id {
			return true
		}
	}
	return false
}

// finish moves a pending delivery to a final state.
func (s *Service) finish(id, state, reason string) {
	now := s.now()
	_, err := s.store.updateDelivery(id, func(d *Delivery) bool {
		if d.final() {
			return false
		}
		d.State = state
		d.Reason = reason
		d.NextAttemptAt = nil
		d.UpdatedAt = now
		return true
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.logf("webhooks: updating delivery %s failed", id)
	}
}

// postpone reschedules a pending delivery without consuming an attempt.
func (s *Service) postpone(id string, delay time.Duration, note string) {
	now := s.now()
	_, _ = s.store.updateDelivery(id, func(d *Delivery) bool {
		if d.final() {
			return false
		}
		next := now.Add(delay)
		d.NextAttemptAt = &next
		d.UpdatedAt = now
		if note != "" {
			d.LastError = note
		}
		return true
	})
}

// attempt performs one delivery attempt.
func (s *Service) attempt(ctx context.Context, id string) {
	d, err := s.store.delivery(id)
	if err != nil || d.final() {
		return
	}
	now := s.now()
	sub, err := s.store.subscription(d.SubscriptionID)
	if errors.Is(err, ErrNotFound) {
		s.finish(id, StateCancelled, reasonSubscriptionDeleted)
		return
	}
	if err != nil {
		s.postpone(id, lockedDelay, "")
		return
	}
	if !s.sealer.Unlocked() {
		s.postpone(id, lockedDelay, "")
		return
	}
	if !sub.Enabled {
		s.finish(id, StateCancelled, reasonSubscriptionDisabled)
		return
	}
	if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
		s.finish(id, StateCancelled, authorizationReason(err))
		return
	}
	cfg, err := s.openConfig(sub)
	if err != nil {
		s.finish(id, StateFailed, reasonConfig)
		return
	}
	if (d.ReplayOf == "" && now.Sub(d.CreatedAt) > retryWindow) || d.Attempts >= maxAttempts {
		s.finish(id, StateFailed, reasonRetryExhausted)
		return
	}
	payload, ok := s.buildPayload(ctx, &d, sub, now)
	if !ok {
		return
	}
	// Lease: the attempt is counted before the request leaves, so a crash
	// during the request retries after the lease instead of immediately.
	leased, err := s.store.updateDelivery(id, func(d *Delivery) bool {
		if d.final() {
			return false
		}
		d.Attempts++
		next := now.Add(leaseDuration)
		d.NextAttemptAt = &next
		d.UpdatedAt = now
		return true
	})
	if err != nil || leased.final() {
		return
	}
	// Authorization can change while the body was being read.
	if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
		s.finish(id, StateCancelled, authorizationReason(err))
		return
	}
	// One captured event can be shared by subscriptions with different grants.
	// Shape each attempt, including replays of events already in the queue.
	if payload.EventType == TypeMessagesReceived && s.authorize(sub.ClientID, identity.Contacts) != nil {
		var data MessagesData
		if err := json.Unmarshal(payload.Data, &data); err != nil {
			s.finish(id, StateFailed, reasonConfig)
			return
		}
		if data.Sender != nil {
			data.Sender.Name = nil
		}
		payload.Data, err = json.Marshal(data)
		if err != nil {
			s.finish(id, StateFailed, reasonConfig)
			return
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.finish(id, StateFailed, reasonConfig)
		return
	}
	status, retryAfter, errCode := s.post(ctx, leased, sub, cfg, body)
	if ctx.Err() != nil {
		// Shutdown or cancellation: a revocation already recorded its own
		// final state; otherwise the lease expires and the attempt repeats.
		return
	}
	s.recordResult(leased, status, retryAfter, errCode)
}

func (s *Service) authorize(clientID string, integration identity.Integration) error {
	if s.identity == nil {
		return identity.ErrIntegrationDenied
	}
	return s.identity.ClientAllows(clientID, integration)
}

func (s *Service) openConfig(sub Subscription) (sealedConfig, error) {
	var cfg sealedConfig
	plain, err := s.sealer.Open(sub.Sealed, subscriptionPurpose(sub.ID))
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(plain, &cfg)
	return cfg, err
}

// buildPayload assembles the request body. It reports false when the
// delivery was finished or postponed instead.
func (s *Service) buildPayload(ctx context.Context, d *Delivery, sub Subscription, now time.Time) (Payload, bool) {
	e, err := s.store.event(d.EventID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.finish(d.ID, StateFailed, reasonEventExpired)
		} else {
			s.postpone(d.ID, lockedDelay, "")
		}
		return Payload{}, false
	}
	plain, err := s.sealer.Open(e.Sealed, eventPurpose(e.ID))
	if err != nil {
		s.finish(d.ID, StateFailed, reasonEventExpired)
		return Payload{}, false
	}
	var detail eventDetail
	if err := json.Unmarshal(plain, &detail); err != nil {
		s.finish(d.ID, StateFailed, reasonEventExpired)
		return Payload{}, false
	}
	payload := Payload{
		SchemaVersion:  SchemaVersion,
		EventID:        e.ID,
		EventType:      e.Type,
		SubscriptionID: sub.ID,
		Source:         Source{Integration: string(e.Integration), InstanceID: s.store.instanceID()},
		OccurredAt:     utc(detail.OccurredAt),
		ObservedAt:     e.ObservedAt.UTC(),
		Data:           detail.Data,
	}
	if detail.AccountID != "" {
		account := detail.AccountID
		payload.Source.AccountID = &account
	}
	if e.Type == TypeTest {
		return payload, true
	}
	if !sub.Filter.matches(e.Integration, detail.AccountID, detail.Mailbox, detail.ChatID) {
		s.finish(d.ID, StateCancelled, reasonFilterChanged)
		return Payload{}, false
	}
	if !sub.IncludeBody {
		return payload, true
	}
	// A WhatsApp body can need a row read (up to 30 s) and then a transcription (up to 55 s).
	bodyTimeout, grace := 60*time.Second, bodyGrace
	if e.Integration == identity.WhatsApp {
		bodyTimeout, grace = 90*time.Second, voiceGrace
	}
	bodyCtx, cancel := context.WithTimeout(ctx, bodyTimeout)
	defer cancel()
	var (
		text      string
		truncated bool
		state     integrations.BodyState
	)
	switch e.Integration {
	case identity.Mail:
		text, truncated, state, err = integrations.MailBodyText(bodyCtx, s.bridge, detail.MailRowID, maxBodyChars)
	case identity.Messages:
		text, truncated, state, err = integrations.MessageBodyText(bodyCtx, s.bridge, detail.MessageRowID, detail.MessageGUID, maxBodyChars)
	case identity.WhatsApp:
		text, truncated, state, err = integrations.WhatsAppBodyText(bodyCtx, s.bridge, s.voice, detail.MessageRowID, detail.ChatID, detail.StanzaID,
			maxBodyChars, now.Sub(e.ObservedAt) < grace)
	}
	if ctx.Err() != nil {
		return Payload{}, false
	}
	if err != nil {
		state = integrations.BodyUnavailable
	}
	if state == integrations.BodyPending && now.Sub(e.ObservedAt) < grace {
		s.postpone(d.ID, bodyRetryDelay, "")
		return Payload{}, false
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(detail.Data, &data); err != nil {
		s.finish(d.ID, StateFailed, reasonEventExpired)
		return Payload{}, false
	}
	data["body_state"], _ = json.Marshal(string(state))
	if state == integrations.BodyAvailable {
		data["body"], _ = json.Marshal(Body{Text: text, Truncated: truncated})
	}
	payload.Data, _ = json.Marshal(data)
	return payload, true
}

// post sends one signed request. It returns the HTTP status (0 when no
// response arrived), any Retry-After delay, and a classified error code.
func (s *Service) post(ctx context.Context, d Delivery, sub Subscription, cfg sealedConfig, body []byte) (int, time.Duration, string) {
	u, err := parseDestination(cfg.URL, cfg.ApprovedPrivate)
	if err != nil {
		return 0, 0, destinationCode(err)
	}
	dl := &dialer{resolver: s.resolver, allowPrivate: cfg.ApprovedPrivate != "" && cfg.ApprovedPrivate == hostPort(u), dial: s.dial}
	client := newHTTPClient(dl, requestTimeout)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, 0, "invalid_url"
	}
	ts := s.now().Unix()
	signature := Sign(cfg.Secret, d.ID, ts, body)
	if len(cfg.PreviousSecret) > 0 && sub.PreviousUntil != nil && s.now().Before(*sub.PreviousUntil) {
		signature += " " + Sign(cfg.PreviousSecret, d.ID, ts, body)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("webhook-id", d.ID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("webhook-signature", signature)
	req.Header.Set("Footbridge-Event-ID", d.EventID)
	req.Header.Set("Footbridge-Event-Type", d.EventType)
	req.Header.Set("Footbridge-Attempt", strconv.Itoa(d.Attempts))
	if d.ReplayOf != "" {
		req.Header.Set("Footbridge-Replay-Of", d.ReplayOf)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, classifyNetworkError(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	return resp.StatusCode, retryAfter(resp.Header.Get("Retry-After"), s.now()), ""
}

func destinationCode(err error) string {
	var de *DestinationError
	if errors.As(err, &de) {
		return "destination:" + de.Code
	}
	return ""
}

func classifyNetworkError(err error) string {
	if code := destinationCode(err); code != "" {
		return code
	}
	var netErr net.Error
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &dnsErr):
		return "dns_failure"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case isTLSError(err):
		return "tls_error"
	}
	return "network_error"
}

func isTLSError(err error) bool {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return true
	}
	return strings.Contains(err.Error(), "tls:")
}

func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var d time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		d = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		d = at.Sub(now)
	}
	if d < 0 {
		return 0
	}
	return min(d, maxBackoff)
}

// backoff returns the delay before attempt n+1 with equal jitter.
func backoff(attempts int) time.Duration {
	d := firstBackoff
	for i := 1; i < attempts && d < maxBackoff; i++ {
		d *= 2
	}
	d = min(d, maxBackoff)
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func (s *Service) recordResult(d Delivery, status int, retryDelay time.Duration, errCode string) {
	now := s.now()
	retryable := false
	final := ""
	reason := ""
	switch {
	case status >= 200 && status < 300:
		final = StateDelivered
	case status == 0:
		retryable = true
	case status >= 300 && status < 400:
		final, reason = StateFailed, reasonRedirect
	case status == http.StatusRequestTimeout, status == http.StatusTooEarly, status == http.StatusTooManyRequests, status >= 500:
		retryable = true
	default:
		final, reason = StateFailed, reasonRejected
	}
	if strings.HasPrefix(errCode, "destination:invalid_url") {
		final, reason, retryable = StateFailed, reasonDestination, false
	}
	_, err := s.store.updateDelivery(d.ID, func(cur *Delivery) bool {
		if cur.final() {
			return false
		}
		cur.LastStatus = status
		cur.LastError = errCode
		cur.UpdatedAt = now
		switch {
		case final == StateDelivered:
			cur.State = StateDelivered
			cur.DeliveredAt = &now
			cur.NextAttemptAt = nil
			cur.Reason = ""
		case final != "":
			cur.State = final
			cur.Reason = reason
			cur.NextAttemptAt = nil
		case retryable:
			delay := max(backoff(cur.Attempts), retryDelay)
			next := now.Add(delay)
			if (cur.ReplayOf == "" && next.Sub(cur.CreatedAt) > retryWindow) || cur.Attempts >= maxAttempts {
				cur.State = StateFailed
				cur.Reason = reasonRetryExhausted
				cur.NextAttemptAt = nil
			} else {
				cur.NextAttemptAt = &next
			}
		}
		return true
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.logf("webhooks: recording delivery %s failed", d.ID)
	}
}

// cancelUnauthorized cancels pending and in-flight deliveries that the
// current configuration no longer allows.
func (s *Service) cancelUnauthorized() {
	pending, err := s.store.pendingDeliveries()
	if err != nil {
		return
	}
	subs := map[string]*Subscription{}
	for _, d := range pending {
		sub, seen := subs[d.SubscriptionID]
		if !seen {
			loaded, err := s.store.subscription(d.SubscriptionID)
			if err == nil {
				sub = &loaded
			}
			subs[d.SubscriptionID] = sub
		}
		reason := ""
		switch {
		case sub == nil:
			reason = reasonSubscriptionDeleted
		case !sub.Enabled:
			reason = reasonSubscriptionDisabled
		default:
			if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
				reason = authorizationReason(err)
			}
		}
		if reason == "" {
			continue
		}
		s.mu.Lock()
		if f := s.inFlight[d.ID]; f != nil {
			f.cancel()
		}
		s.mu.Unlock()
		s.finish(d.ID, StateCancelled, reason)
	}
}
