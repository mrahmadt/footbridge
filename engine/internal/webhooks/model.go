// Package webhooks detects newly received Mail, Messages and WhatsApp
// messages and delivers them as signed JSON POST requests to owner-configured endpoints.
//
// Events are captured durably before the source checkpoint advances, queued
// per subscription, and delivered at least once with bounded retries. Every
// attempt re-checks that the subscribing client is still active and granted
// the integration. Message bodies are never stored; when a subscription opts
// in, the body is read from the source at delivery time.
package webhooks

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// SchemaVersion is the payload schema version sent with every event.
const SchemaVersion = "1.0"

// Event types.
const (
	TypeMailReceived     = "mail.message.received"
	TypeMessagesReceived = "messages.message.received"
	TypeWhatsAppReceived = "whatsapp.message.received"
	TypeTest             = "webhook.test"
)

// Delivery states.
const (
	StatePending   = "pending"
	StateDelivered = "delivered"
	StateFailed    = "failed"
	StateCancelled = "cancelled"
)

// Filter narrows which messages a subscription receives. Empty lists match
// everything.
type Filter struct {
	AccountIDs []string `json:"account_ids,omitempty"`
	Mailboxes  []string `json:"mailboxes,omitempty"`
	ChatIDs    []string `json:"chat_ids,omitempty"`
}

// Subscription is one client's webhook endpoint for one integration.
type Subscription struct {
	ID          string               `json:"id"`
	ClientID    string               `json:"client_id"`
	Integration identity.Integration `json:"integration"`
	Name        string               `json:"name"`
	Enabled     bool                 `json:"enabled"`
	IncludeBody bool                 `json:"include_body"`
	Filter      Filter               `json:"filter"`
	KeyID       string               `json:"key_id"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`

	// Sealed holds the destination and signing secrets (sealedConfig).
	Sealed []byte `json:"sealed"`
	// PreviousKeyID and PreviousUntil describe a rotated-out secret that is
	// still used for a second signature until it expires.
	PreviousKeyID string     `json:"previous_key_id,omitempty"`
	PreviousUntil *time.Time `json:"previous_until,omitempty"`
}

// sealedConfig is encrypted at rest because URLs can embed tokens.
type sealedConfig struct {
	URL string `json:"url"`
	// ApprovedPrivate is the exact host:port the owner approved for a
	// private, loopback, or plain-HTTP destination.
	ApprovedPrivate string `json:"approved_private,omitempty"`
	Secret          []byte `json:"secret"`
	PreviousSecret  []byte `json:"previous_secret,omitempty"`
}

// event is a captured source message. Everything except identifiers and
// timestamps is sealed because sender, recipients, subject, and chat
// identifiers are personal data.
type event struct {
	ID          string               `json:"id"`
	Type        string               `json:"type"`
	Integration identity.Integration `json:"integration"`
	ObservedAt  time.Time            `json:"observed_at"`
	Sealed      []byte               `json:"sealed"`
}

// eventDetail is the sealed part of an event.
type eventDetail struct {
	OccurredAt *time.Time      `json:"occurred_at,omitempty"`
	AccountID  string          `json:"account_id,omitempty"`
	Mailbox    string          `json:"mailbox,omitempty"`
	ChatID     string          `json:"chat_id,omitempty"`
	Data       json.RawMessage `json:"data"`
	// MailRowID, MessageRowID with MessageGUID (Messages), or MessageRowID
	// with StanzaID (WhatsApp) locate the body at delivery.
	MailRowID    int64  `json:"mail_rowid,omitempty"`
	MessageRowID int64  `json:"message_rowid,omitempty"`
	MessageGUID  string `json:"message_guid,omitempty"`
	StanzaID     string `json:"stanza_id,omitempty"`
	BodyKnown    bool   `json:"body_known,omitempty"`
}

// Delivery is one subscription's attempts to deliver one event.
type Delivery struct {
	ID             string     `json:"id"`
	EventID        string     `json:"event_id"`
	EventType      string     `json:"event_type"`
	SubscriptionID string     `json:"subscription_id"`
	ClientID       string     `json:"client_id"`
	State          string     `json:"state"`
	Attempts       int        `json:"attempts"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	LastStatus     int        `json:"last_status,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	ReplayOf       string     `json:"replay_of,omitempty"`
}

func (d *Delivery) final() bool { return d.State != StatePending }

// Gap records a period whose events could not be captured.
type Gap struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// sourceState is the persisted detection checkpoint for one integration.
type sourceState struct {
	Baselined  bool      `json:"baselined"`
	Checkpoint int64     `json:"checkpoint"`
	LastPollAt time.Time `json:"last_poll_at"`
	// LastAdvanceAt is when the source last produced new rows.
	LastAdvanceAt time.Time `json:"last_advance_at"`
	// Watermark is the newest message time observed. Floor is the watermark
	// frozen when the current burst of source activity began; messages dated
	// well before it are history being synchronized or imported, not newly
	// received messages. Freezing it per burst keeps a catch-up that spans
	// several polls (after sleep, or when Mail was closed) from discarding
	// its own older messages.
	Watermark time.Time `json:"watermark"`
	Floor     time.Time `json:"floor"`
	Gaps      []Gap     `json:"gaps,omitempty"`
	// Holds delays capture of rows the source app is still writing, keyed by
	// row ID, with the time each was first seen incomplete.
	Holds map[string]time.Time `json:"holds,omitempty"`
}

func (s *sourceState) addGap(at time.Time, reason string) {
	s.Gaps = append(s.Gaps, Gap{At: at, Reason: reason})
	if len(s.Gaps) > 20 {
		s.Gaps = s.Gaps[len(s.Gaps)-20:]
	}
}

// newID returns a UUIDv7 string: time-ordered and globally unique.
func newID(now time.Time) string {
	var b [16]byte
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	ms := uint64(now.UnixMilli())
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], ms)
	copy(b[0:6], ts[2:8])
	b[6] = 0x70 | (b[6] & 0x0f)
	b[8] = 0x80 | (b[8] & 0x3f)
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
