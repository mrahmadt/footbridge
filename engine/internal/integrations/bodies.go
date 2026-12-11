package integrations

import (
	"context"
	"errors"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// BodyState describes whether a message body could be produced.
type BodyState string

const (
	BodyAvailable   BodyState = "available"
	BodyPending     BodyState = "pending"
	BodyUnavailable BodyState = "unavailable"
	BodyUnsupported BodyState = "unsupported"
)

// MailBodyText returns the plain-text body of one Mail message for
// background consumers such as webhooks. Transient failures (Mail has not
// downloaded the content yet) are reported as BodyPending; err is only set
// when the bridge itself failed.
func MailBodyText(ctx context.Context, bridge native.Caller, messageID int64, maxChars int) (string, bool, BodyState, error) {
	d := &Deps{Bridge: bridge}
	items, err := d.fetchMail(ctx, []int64{messageID})
	if err != nil {
		return "", false, "", err
	}
	source, failure := mailSource(items[0])
	if failure != nil {
		var te *tools.Error
		if errors.As(failure, &te) {
			switch te.Code {
			case tools.CodeNotFound:
				return "", false, BodyUnavailable, nil
			case tools.CodeContentUnavailable:
				return "", false, BodyPending, nil
			}
		}
		return "", false, BodyUnsupported, nil
	}
	parsed, err := parseMail(source)
	if err != nil {
		return "", false, BodyUnsupported, nil
	}
	text := parsed.Text
	if text == "" && parsed.HTML != "" {
		text = htmlToText(parsed.HTML)
	}
	text, truncated := truncateRunes(text, maxChars)
	return text, truncated, BodyAvailable, nil
}

// MessageBodyText returns the text of one Messages message identified by its
// database row and GUID. A GUID mismatch (the row was reused or removed) is
// reported as BodyUnavailable.
func MessageBodyText(ctx context.Context, bridge native.Caller, rowID int64, guid string, maxChars int) (string, bool, BodyState, error) {
	var out struct {
		Items []struct {
			MessageID     string `json:"message_id"`
			Text          string `json:"text"`
			TextStatus    string `json:"text_status"`
			TextTruncated bool   `json:"text_truncated"`
		} `json:"items"`
	}
	params := map[string]any{"after_rowid": rowID - 1, "limit": 1, "resolve_contacts": false, "max_text": maxChars}
	if err := bridge.Call(ctx, "messages.since", params, &out, native.WithTimeout(30*time.Second)); err != nil {
		return "", false, "", err
	}
	if len(out.Items) != 1 || out.Items[0].MessageID != guid {
		return "", false, BodyUnavailable, nil
	}
	item := out.Items[0]
	switch item.TextStatus {
	case "unsupported_format":
		return "", false, BodyUnsupported, nil
	case "empty":
		return "", false, BodyAvailable, nil
	}
	text, truncated := truncateRunes(item.Text, maxChars)
	return text, truncated || item.TextTruncated, BodyAvailable, nil
}
