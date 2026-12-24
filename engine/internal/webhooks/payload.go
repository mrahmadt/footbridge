package webhooks

import (
	"encoding/json"
	"strings"
	"time"
)

// Person is an email address with an optional display name.
type Person struct {
	Address string  `json:"address"`
	Name    *string `json:"name"`
}

// Sender is a Messages handle (phone number or email address) with the
// matching contact name when Contacts access allows resolving it.
type Sender struct {
	Handle string  `json:"handle"`
	Name   *string `json:"name"`
}

// Body is an opted-in message body, bounded to maxBodyChars characters.
type Body struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// Body states.
const (
	BodyNotRequested = "not_requested"
	BodyAvailable    = "available"
	BodyPending      = "pending"
	BodyUnavailable  = "unavailable"
	BodyUnsupported  = "unsupported"
)

// MailData is the data object of a mail.message.received event.
type MailData struct {
	MessageID         int64      `json:"message_id"`
	InternetMessageID *string    `json:"internet_message_id"`
	AccountID         *string    `json:"account_id"`
	Mailbox           *string    `json:"mailbox"`
	ConversationID    *int64     `json:"conversation_id"`
	From              *Person    `json:"from"`
	To                []Person   `json:"to"`
	Cc                []Person   `json:"cc"`
	Subject           string     `json:"subject"`
	DateSent          *time.Time `json:"date_sent"`
	DateReceived      *time.Time `json:"date_received"`
	AttachmentCount   *int       `json:"attachment_count"`
	BodyState         string     `json:"body_state"`
	Body              *Body      `json:"body"`
}

// MessagesData is the data object of a messages.message.received event.
type MessagesData struct {
	MessageID        string  `json:"message_id"`
	ChatID           *string `json:"chat_id"`
	Service          *string `json:"service"`
	Sender           *Sender `json:"sender"`
	ReplyToMessageID *string `json:"reply_to_message_id"`
	AttachmentCount  *int    `json:"attachment_count"`
	BodyState        string  `json:"body_state"`
	Body             *Body   `json:"body"`
}

// WhatsAppData is the data object of a whatsapp.message.received event.
type WhatsAppData struct {
	MessageID string          `json:"message_id"`
	ChatID    string          `json:"chat_id"`
	ChatName  *string         `json:"chat_name"`
	IsGroup   bool            `json:"is_group"`
	Sender    *WhatsAppSender `json:"sender"`
	Kind      string          `json:"kind"`
	BodyState string          `json:"body_state"`
	Body      *Body           `json:"body"`
}

// WhatsAppSender is the sender of a WhatsApp message as WhatsApp for Mac
// stores it. Either field can be null.
type WhatsAppSender struct {
	Name  *string `json:"name"`
	Phone *string `json:"phone"`
}

// TestData is the data object of a webhook.test event.
type TestData struct {
	Message string `json:"message"`
}

// Source identifies where an event was observed.
type Source struct {
	Integration string  `json:"integration"`
	InstanceID  string  `json:"instance_id"`
	AccountID   *string `json:"account_id"`
}

// Payload is the JSON request body of every delivery.
type Payload struct {
	SchemaVersion  string          `json:"schema_version"`
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	SubscriptionID string          `json:"subscription_id"`
	Source         Source          `json:"source"`
	OccurredAt     *time.Time      `json:"occurred_at"`
	ObservedAt     time.Time       `json:"observed_at"`
	Data           json.RawMessage `json:"data"`
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

func parseTime(value *string) *time.Time {
	if value == nil || *value == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, *value)
	if err != nil {
		return nil
	}
	return utc(&t)
}

func nonEmpty(value *string) *string {
	if value == nil || strings.TrimSpace(*value) == "" {
		return nil
	}
	return value
}

// normalizeService maps a Messages service name to the payload enumeration.
func normalizeService(service *string) *string {
	if service == nil {
		return nil
	}
	var v string
	switch strings.ToLower(*service) {
	case "imessage":
		v = "imessage"
	case "sms":
		v = "sms"
	case "rcs":
		v = "rcs"
	default:
		return nil
	}
	return &v
}
