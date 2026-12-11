package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

const (
	maxSubscriptions  = 100
	maxNameLength     = 100
	maxFilterEntries  = 50
	rotationOverlap   = 24 * time.Hour
	maxDeliveriesList = 500
)

// Register wires the service into the engine: control operations, status,
// authorization hooks, and lifecycle.
func Register(d *daemon.Daemon, s *Service) {
	d.AddService(s)
	d.AddStatus("webhooks", func() any { return s.Status() })
	d.OnAuthorizationChanged(s.AuthorizationChanged)
	d.OnClientRemoved(s.ClientRemoved)
	d.RegisterOp("webhooks.list", s.opList)
	d.RegisterOp("webhooks.create", s.opCreate)
	d.RegisterOp("webhooks.update", s.opUpdate)
	d.RegisterOp("webhooks.delete", s.opDelete)
	d.RegisterOp("webhooks.rotate_secret", s.opRotate)
	d.RegisterOp("webhooks.deliveries", s.opDeliveries)
	d.RegisterOp("webhooks.replay", s.opReplay)
	d.RegisterOp("webhooks.test", s.opTest)
	d.RegisterOp("webhooks.filter_options", s.opFilterOptions)
}

// subscriptionView is a subscription as shown in the app. The URL is
// omitted while secrets are locked; the signing secret is never listed.
type subscriptionView struct {
	ID                 string               `json:"id"`
	ClientID           string               `json:"client_id"`
	Integration        identity.Integration `json:"integration"`
	Name               string               `json:"name"`
	Enabled            bool                 `json:"enabled"`
	IncludeBody        bool                 `json:"include_body"`
	Filter             Filter               `json:"filter"`
	URL                *string              `json:"url"`
	PrivateApproved    bool                 `json:"private_destination_approved"`
	KeyID              string               `json:"key_id"`
	PreviousKeyUntil   *time.Time           `json:"previous_key_valid_until,omitempty"`
	CreatedAt          time.Time            `json:"created_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
	Deliveries         map[string]int       `json:"deliveries"`
	AuthorizationError string               `json:"authorization_error,omitempty"`
}

func (s *Service) view(sub Subscription, counts bool) subscriptionView {
	v := subscriptionView{
		ID: sub.ID, ClientID: sub.ClientID, Integration: sub.Integration, Name: sub.Name, Enabled: sub.Enabled,
		IncludeBody: sub.IncludeBody, Filter: sub.Filter, KeyID: sub.KeyID, CreatedAt: sub.CreatedAt, UpdatedAt: sub.UpdatedAt,
	}
	if sub.PreviousUntil != nil && s.now().Before(*sub.PreviousUntil) {
		v.PreviousKeyUntil = sub.PreviousUntil
	}
	if cfg, err := s.openConfig(sub); err == nil {
		target := cfg.URL
		v.URL = &target
		v.PrivateApproved = cfg.ApprovedPrivate != ""
	}
	if counts {
		v.Deliveries = s.store.countStates(sub.ID)
	} else {
		v.Deliveries = map[string]int{}
	}
	if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
		v.AuthorizationError = authorizationReason(err)
	}
	return v
}

func (s *Service) opList(context.Context, json.RawMessage) (any, error) {
	subs, err := s.store.subscriptions()
	if err != nil {
		return nil, err
	}
	items := make([]subscriptionView, 0, len(subs))
	for _, sub := range subs {
		items = append(items, s.view(sub, true))
	}
	return map[string]any{"items": items, "locked": !s.sealer.Unlocked()}, nil
}

func normalizeFilter(integration identity.Integration, f Filter) (Filter, error) {
	clean := func(values []string, field string) ([]string, error) {
		if len(values) > maxFilterEntries {
			return nil, daemon.Invalid("%s accepts at most %d entries", field, maxFilterEntries)
		}
		var out []string
		for _, v := range values {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if len(v) > 512 {
				return nil, daemon.Invalid("%s entries must be at most 512 characters", field)
			}
			out = append(out, v)
		}
		return out, nil
	}
	var err error
	var out Filter
	switch integration {
	case identity.Mail:
		if len(f.ChatIDs) > 0 {
			return out, daemon.Invalid("chat_ids applies only to Messages subscriptions")
		}
		if out.AccountIDs, err = clean(f.AccountIDs, "account_ids"); err != nil {
			return out, err
		}
		if out.Mailboxes, err = clean(f.Mailboxes, "mailboxes"); err != nil {
			return out, err
		}
	case identity.Messages:
		if len(f.AccountIDs) > 0 || len(f.Mailboxes) > 0 {
			return out, daemon.Invalid("account_ids and mailboxes apply only to Mail subscriptions")
		}
		if out.ChatIDs, err = clean(f.ChatIDs, "chat_ids"); err != nil {
			return out, err
		}
	}
	return out, nil
}

func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", daemon.Invalid("enter a name")
	}
	if utf8.RuneCountInString(name) > maxNameLength {
		return "", daemon.Invalid("the name must be at most %d characters", maxNameLength)
	}
	return name, nil
}

// destination validates a URL. When the owner approves a private-network
// destination, the approval is bound to that exact host and port and also
// permits plain http to it.
func (s *Service) destination(ctx context.Context, raw string, approvePrivate bool) (string, string, []string, error) {
	approved := ""
	if approvePrivate {
		if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil && parsed.Hostname() != "" {
			parsed.Scheme = strings.ToLower(parsed.Scheme)
			approved = hostPort(parsed)
		}
	}
	u, err := parseDestination(raw, approved)
	if err != nil {
		return "", "", nil, toControl(err)
	}
	var warnings []string
	dl := &dialer{resolver: s.resolver, allowPrivate: approved != ""}
	if _, err := dl.addresses(ctx, hostPort(u)); err != nil {
		var de *DestinationError
		if errors.As(err, &de) && de.Code != "dns_failure" {
			return "", "", nil, toControl(err)
		}
		warnings = append(warnings, "The host name does not resolve right now; deliveries will retry until it does.")
	}
	return u.String(), approved, warnings, nil
}

func toControl(err error) error {
	var de *DestinationError
	if errors.As(err, &de) {
		return &daemon.ControlError{Code: "invalid", Message: de.Message}
	}
	if errors.Is(err, seal.ErrLocked) {
		return &daemon.ControlError{Code: "locked", Message: "secrets are locked; reopen Footbridge to unlock them"}
	}
	return err
}

func (s *Service) sealConfig(id string, cfg sealedConfig) ([]byte, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealer.Seal(raw, subscriptionPurpose(id))
	if err != nil {
		return nil, toControl(err)
	}
	return sealed, nil
}

func (s *Service) opCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		ClientID       string               `json:"client_id"`
		Integration    identity.Integration `json:"integration"`
		Name           string               `json:"name"`
		URL            string               `json:"url"`
		IncludeBody    bool                 `json:"include_body"`
		Filter         Filter               `json:"filter"`
		ApprovePrivate bool                 `json:"approve_private_destination"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	if in.Integration != identity.Mail && in.Integration != identity.Messages {
		return nil, daemon.Invalid("webhooks are available for mail and messages")
	}
	if !s.sealer.Unlocked() {
		return nil, toControl(seal.ErrLocked)
	}
	if err := s.authorize(in.ClientID, in.Integration); err != nil {
		switch {
		case errors.Is(err, identity.ErrClientNotFound):
			return nil, daemon.NotFound("the client was not found")
		case errors.Is(err, identity.ErrClientRevoked):
			return nil, daemon.Invalid("the client's credential is revoked")
		default:
			return nil, daemon.Invalid("grant this client %s access before subscribing it to %s webhooks", in.Integration, in.Integration)
		}
	}
	name, err := validName(in.Name)
	if err != nil {
		return nil, err
	}
	filter, err := normalizeFilter(in.Integration, in.Filter)
	if err != nil {
		return nil, err
	}
	subs, err := s.store.subscriptions()
	if err != nil {
		return nil, err
	}
	if len(subs) >= maxSubscriptions {
		return nil, daemon.Invalid("at most %d webhook subscriptions are supported", maxSubscriptions)
	}
	target, approved, warnings, err := s.destination(ctx, in.URL, in.ApprovePrivate)
	if err != nil {
		return nil, err
	}
	secret, err := newSecret()
	if err != nil {
		return nil, err
	}
	now := s.now()
	sub := Subscription{
		ID: newID(now), ClientID: in.ClientID, Integration: in.Integration, Name: name, Enabled: true,
		IncludeBody: in.IncludeBody, Filter: filter, KeyID: newID(now), CreatedAt: now, UpdatedAt: now,
	}
	if sub.Sealed, err = s.sealConfig(sub.ID, sealedConfig{URL: target, ApprovedPrivate: approved, Secret: secret}); err != nil {
		return nil, err
	}
	if err := s.store.putSubscription(sub); err != nil {
		return nil, err
	}
	s.wakePolling()
	return map[string]any{"subscription": s.view(sub, false), "secret": FormatSecret(secret), "warnings": nonNil(warnings)}, nil
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func (s *Service) loadSubscription(id string) (Subscription, error) {
	sub, err := s.store.subscription(id)
	if errors.Is(err, ErrNotFound) {
		return sub, daemon.NotFound("the webhook subscription was not found")
	}
	return sub, err
}

func (s *Service) opUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		ID             string  `json:"id"`
		Name           *string `json:"name"`
		Enabled        *bool   `json:"enabled"`
		IncludeBody    *bool   `json:"include_body"`
		Filter         *Filter `json:"filter"`
		URL            *string `json:"url"`
		ApprovePrivate *bool   `json:"approve_private_destination"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	sub, err := s.loadSubscription(in.ID)
	if err != nil {
		return nil, err
	}
	var warnings []string
	if in.Name != nil {
		if sub.Name, err = validName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Filter != nil {
		if sub.Filter, err = normalizeFilter(sub.Integration, *in.Filter); err != nil {
			return nil, err
		}
	}
	if in.IncludeBody != nil {
		sub.IncludeBody = *in.IncludeBody
	}
	if in.Enabled != nil {
		if *in.Enabled && !sub.Enabled {
			if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
				return nil, daemon.Invalid("grant this client %s access before enabling the subscription", sub.Integration)
			}
		}
		sub.Enabled = *in.Enabled
	}
	if in.URL != nil || in.ApprovePrivate != nil {
		cfg, err := s.openConfig(sub)
		if err != nil {
			return nil, toControl(err)
		}
		target := cfg.URL
		if in.URL != nil {
			target = *in.URL
		}
		approve := cfg.ApprovedPrivate != ""
		if in.ApprovePrivate != nil {
			approve = *in.ApprovePrivate
		}
		normalized, approved, w, err := s.destination(ctx, target, approve)
		if err != nil {
			return nil, err
		}
		warnings = w
		cfg.URL, cfg.ApprovedPrivate = normalized, approved
		if sub.Sealed, err = s.sealConfig(sub.ID, cfg); err != nil {
			return nil, err
		}
	}
	sub.UpdatedAt = s.now()
	if err := s.store.putSubscription(sub); err != nil {
		return nil, err
	}
	// Disabling, filter changes, and destination changes apply to queued
	// deliveries at their next attempt; disabling also cancels them now.
	s.cancelUnauthorized()
	s.wakePolling()
	s.wakeDelivery()
	return map[string]any{"subscription": s.view(sub, true), "warnings": nonNil(warnings)}, nil
}

func (s *Service) opDelete(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	if _, err := s.loadSubscription(in.ID); err != nil {
		return nil, err
	}
	if err := s.store.deleteSubscription(in.ID, s.now()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	for _, f := range s.inFlight {
		if f.subscriptionID == in.ID {
			f.cancel()
		}
	}
	s.mu.Unlock()
	s.wakePolling()
	return map[string]any{"deleted": true}, nil
}

func (s *Service) opRotate(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	sub, err := s.loadSubscription(in.ID)
	if err != nil {
		return nil, err
	}
	cfg, err := s.openConfig(sub)
	if err != nil {
		return nil, toControl(err)
	}
	secret, err := newSecret()
	if err != nil {
		return nil, err
	}
	now := s.now()
	until := now.Add(rotationOverlap)
	cfg.PreviousSecret, cfg.Secret = cfg.Secret, secret
	sub.PreviousKeyID, sub.KeyID = sub.KeyID, newID(now)
	sub.PreviousUntil = &until
	sub.UpdatedAt = now
	if sub.Sealed, err = s.sealConfig(sub.ID, cfg); err != nil {
		return nil, err
	}
	if err := s.store.putSubscription(sub); err != nil {
		return nil, err
	}
	return map[string]any{"subscription": s.view(sub, false), "secret": FormatSecret(secret), "previous_valid_until": until}, nil
}

func (s *Service) opDeliveries(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		SubscriptionID string `json:"subscription_id"`
		State          string `json:"state"`
		Limit          int    `json:"limit"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	switch in.State {
	case "", StatePending, StateDelivered, StateFailed, StateCancelled:
	default:
		return nil, daemon.Invalid("unknown delivery state %q", in.State)
	}
	if in.Limit <= 0 || in.Limit > maxDeliveriesList {
		in.Limit = 100
	}
	items, err := s.store.deliveries(func(d *Delivery) bool {
		return (in.SubscriptionID == "" || d.SubscriptionID == in.SubscriptionID) && (in.State == "" || d.State == in.State)
	}, in.Limit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []Delivery{}
	}
	return map[string]any{"items": items}, nil
}

// opReplay queues a new delivery of a stored event. The event keeps its
// event_id; the new delivery has its own webhook-id and Footbridge-Replay-Of.
func (s *Service) opReplay(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		DeliveryID string `json:"delivery_id"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	original, err := s.store.delivery(in.DeliveryID)
	if errors.Is(err, ErrNotFound) {
		return nil, daemon.NotFound("the delivery was not found")
	}
	if err != nil {
		return nil, err
	}
	if !original.final() {
		return nil, daemon.Invalid("the delivery is still pending")
	}
	sub, err := s.loadSubscription(original.SubscriptionID)
	if err != nil {
		return nil, err
	}
	if !sub.Enabled {
		return nil, daemon.Invalid("enable the subscription before replaying")
	}
	if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
		return nil, daemon.Invalid("the client may not currently receive %s data", sub.Integration)
	}
	if _, err := s.store.event(original.EventID); errors.Is(err, ErrNotFound) {
		return nil, daemon.Invalid("the event has expired and can no longer be replayed")
	}
	now := s.now()
	replay := Delivery{
		ID: newID(now), EventID: original.EventID, EventType: original.EventType, SubscriptionID: sub.ID, ClientID: sub.ClientID,
		State: StatePending, CreatedAt: now, UpdatedAt: now, NextAttemptAt: &now, ReplayOf: original.ID,
	}
	if err := s.store.insertEvent(nil, []Delivery{replay}); err != nil {
		return nil, err
	}
	s.wakeDelivery()
	return map[string]any{"delivery": replay}, nil
}

// opTest queues a webhook.test event for one subscription.
func (s *Service) opTest(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	sub, err := s.loadSubscription(in.ID)
	if err != nil {
		return nil, err
	}
	if !s.sealer.Unlocked() {
		return nil, toControl(seal.ErrLocked)
	}
	if err := s.authorize(sub.ClientID, sub.Integration); err != nil {
		return nil, daemon.Invalid("the client may not currently receive %s data", sub.Integration)
	}
	now := s.now()
	data, _ := json.Marshal(TestData{Message: "Test delivery from Footbridge."})
	detail, _ := json.Marshal(eventDetail{OccurredAt: &now, Data: data})
	id := newID(now)
	sealed, err := s.sealer.Seal(detail, eventPurpose(id))
	if err != nil {
		return nil, toControl(err)
	}
	e := &event{ID: id, Type: TypeTest, Integration: sub.Integration, ObservedAt: now, Sealed: sealed}
	d := Delivery{
		ID: newID(now), EventID: id, EventType: TypeTest, SubscriptionID: sub.ID, ClientID: sub.ClientID,
		State: StatePending, CreatedAt: now, UpdatedAt: now, NextAttemptAt: &now,
	}
	if err := s.store.insertEvent(e, []Delivery{d}); err != nil {
		return nil, err
	}
	s.wakeDelivery()
	return map[string]any{"delivery": d}, nil
}
