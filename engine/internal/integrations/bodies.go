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

// WhatsAppBodyText returns the text of one WhatsApp message identified by its
// database row, chat and stanza ID. When the row no longer matches, or its
// chat is now hidden, locked or removed, the body is BodyUnavailable. A voice
// message is transcribed. While retry is set, a voice message WhatsApp hasn't
// downloaded yet, or one the bridge failed to transcribe, is BodyPending; after
// that its 🎤 text says why there's no transcript. Media without a caption is empty.
func WhatsAppBodyText(ctx context.Context, bridge native.Caller, voice *WhatsAppVoice, rowID int64, chatID, stanzaID string, maxChars int, retry bool) (string, bool, BodyState, error) {
	var out struct {
		Items []struct {
			RowID            int64   `json:"rowid"`
			MessageID        string  `json:"message_id"`
			ChatID           string  `json:"chat_id"`
			StanzaID         *string `json:"stanza_id"`
			Kind             string  `json:"kind"`
			Text             *string `json:"text"`
			TextTruncated    bool    `json:"text_truncated"`
			TranscriptStatus string  `json:"transcript_status"`
			VoiceKey         string  `json:"voice_key"`
		} `json:"items"`
	}
	params := map[string]any{"after_rowid": rowID - 1, "limit": 1, "max_text": maxChars}
	if err := bridge.Call(ctx, "whatsapp.since", params, &out, native.WithTimeout(30*time.Second)); err != nil {
		return "", false, "", err
	}
	if len(out.Items) != 1 {
		return "", false, BodyUnavailable, nil
	}
	item := out.Items[0]
	stanza := ""
	if item.StanzaID != nil {
		stanza = *item.StanzaID
	}
	if item.RowID != rowID || item.ChatID != chatID || stanza != stanzaID {
		return "", false, BodyUnavailable, nil
	}
	if item.Kind == "voice" && item.TranscriptStatus == "not_downloaded" && retry {
		return "", false, BodyPending, nil
	}
	text := ""
	if item.Text != nil {
		text = *item.Text
	}
	if item.VoiceKey != "" && voice != nil {
		transcribed, err := voice.eventText(ctx, item.MessageID, item.VoiceKey, text)
		if err != nil && retry {
			return "", false, BodyPending, nil
		}
		text = transcribed
	}
	text, truncated := truncateRunes(text, maxChars)
	return text, truncated || item.TextTruncated, BodyAvailable, nil
}
