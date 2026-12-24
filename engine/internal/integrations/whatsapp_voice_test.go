package integrations

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// voiceChat answers whatsapp.get_chat with n downloaded voice messages and one text message,
// and whatsapp.transcribe with a transcript per requested ID, or transcribeErr.
func voiceChat(n int, transcribeErr *error) func(string, map[string]any) (any, error) {
	return func(op string, params map[string]any) (any, error) {
		switch op {
		case "whatsapp.get_chat":
			items := []map[string]any{{"message_id": "100", "kind": "text", "text": "Plain text"}}
			for i := 1; i <= n; i++ {
				items = append(items, map[string]any{"message_id": fmt.Sprint(i), "kind": "voice", "voice_key": fmt.Sprintf("%d:2048", i),
					"transcript_status": "skipped", "text": "🎤 [Voice message, 0:05, not transcribed]"})
			}
			return map[string]any{"items": items, "has_more": false}, nil
		case "whatsapp.transcribe":
			if transcribeErr != nil && *transcribeErr != nil {
				return nil, *transcribeErr
			}
			language, _ := params["language"].(string)
			var items []map[string]any
			for _, id := range params["message_ids"].([]any) {
				items = append(items, map[string]any{"message_id": id, "transcript_status": "ok",
					"text": "🎤 Voice note " + id.(string) + " " + language, "transcript_language": language})
			}
			return map[string]any{"items": items}, nil
		}
		return map[string]any{}, nil
	}
}

func transcribeCalls(h *harness) []bridgeCall {
	h.bridge.mu.Lock()
	defer h.bridge.mu.Unlock()
	var calls []bridgeCall
	for _, call := range h.bridge.calls {
		if call.op == "whatsapp.transcribe" {
			calls = append(calls, call)
		}
	}
	return calls
}

func voiceItems(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	var items []map[string]any
	for _, raw := range out["items"].([]any) {
		item := raw.(map[string]any)
		if _, leaked := item["voice_key"]; leaked {
			t.Fatalf("voice_key reached the client: %v", item)
		}
		if item["kind"] == "voice" {
			items = append(items, item)
		}
	}
	return items
}

func warningCodes(out map[string]any) []string {
	var codes []string
	warnings, _ := out["warnings"].([]any)
	for _, warning := range warnings {
		codes = append(codes, fmt.Sprint(warning.(map[string]any)["code"]))
	}
	return codes
}

func TestWhatsAppVoiceTranscribesWithinTheLimitAndCaches(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = voiceChat(12, nil)
	chat := map[string]any{"chat_id": "15550100001@s.whatsapp.net"}

	out := mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	calls := transcribeCalls(h)
	if len(calls) != 1 {
		t.Fatalf("transcribe calls = %d, want 1", len(calls))
	}
	params := calls[0].params
	if ids := params["message_ids"].([]any); len(ids) != voiceListLimit || params["time_budget_seconds"] != float64(voiceListBudget) ||
		params["max_duration_seconds"] != float64(voiceListLongest) || params["language"] != nil {
		t.Fatalf("transcribe params = %v", params)
	}
	transcribed := 0
	for _, item := range voiceItems(t, out) {
		if strings.HasPrefix(item["text"].(string), "🎤 Voice note ") && item["transcript_status"] == "ok" {
			transcribed++
		}
	}
	if transcribed != voiceListLimit {
		t.Fatalf("transcribed %d voice messages, want %d", transcribed, voiceListLimit)
	}
	if codes := warningCodes(out); len(codes) != 1 || codes[0] != "transcripts_skipped" {
		t.Fatalf("warnings = %v", out["warnings"])
	}

	// The next read transcribes only the two left; the ten done are cached.
	out = mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	calls = transcribeCalls(h)
	if len(calls) != 2 || len(calls[1].params["message_ids"].([]any)) != 2 {
		t.Fatalf("second read transcribe calls = %v", calls)
	}
	if out["warnings"] != nil {
		t.Fatalf("warnings = %v", out["warnings"])
	}
	mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	if n := len(transcribeCalls(h)); n != 2 {
		t.Fatalf("a fully cached read made %d transcribe calls in total, want 2", n)
	}
}

func TestWhatsAppVoiceLanguageComesFromTheSettingOrTheCall(t *testing.T) {
	var voice *WhatsAppVoice
	h := newHarness(t, func(d *Deps) {
		voice = NewWhatsAppVoice(d.Bridge, func() string { return "ar-SA" })
		d.WhatsAppVoice = voice
	})
	h.bridge.respond = voiceChat(1, nil)
	chat := map[string]any{"chat_id": "15550100001@s.whatsapp.net"}

	out := mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	if calls := transcribeCalls(h); len(calls) != 1 || calls[0].params["language"] != "ar-SA" {
		t.Fatalf("transcribe calls = %v", calls)
	}
	if item := voiceItems(t, out)[0]; item["transcript_language"] != "ar-SA" {
		t.Fatalf("voice item = %v", item)
	}
	// A transcript in one language isn't reused for another.
	chat["transcript_language"] = "en-US"
	mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	if calls := transcribeCalls(h); len(calls) != 2 || calls[1].params["language"] != "en-US" {
		t.Fatalf("transcribe calls = %v", calls)
	}

	before := h.bridge.count()
	for _, bad := range []string{"English", "en US", "ar-SA; rm", strings.Repeat("a", 40)} {
		chat["transcript_language"] = bad
		_, err := h.run(t, "whatsapp_get_chat", chat)
		wantCode(t, err, tools.CodeInvalidInput)
	}
	if h.bridge.count() != before {
		t.Fatal("an invalid language reached the native bridge")
	}
}

func TestWhatsAppVoiceFailureKeepsThePlaceholderAndRetries(t *testing.T) {
	h := newHarness(t, nil)
	failure := error(errors.New("bridge crashed"))
	h.bridge.respond = voiceChat(1, &failure)
	chat := map[string]any{"chat_id": "15550100001@s.whatsapp.net"}

	out := mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	item := voiceItems(t, out)[0]
	if item["text"] != "🎤 [Voice message, 0:05, not transcribed]" || item["transcript_status"] != "skipped" {
		t.Fatalf("voice item = %v", item)
	}
	if codes := warningCodes(out); len(codes) != 1 || codes[0] != "transcription_failed" {
		t.Fatalf("warnings = %v", out["warnings"])
	}

	failure = nil
	out = mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	if n := len(transcribeCalls(h)); n != 2 {
		t.Fatalf("transcribe calls = %d, want a retry", n)
	}
	if item := voiceItems(t, out)[0]; item["transcript_status"] != "ok" {
		t.Fatalf("voice item after retry = %v", item)
	}
}

func TestWhatsAppVoiceOnlyCachesFinalResults(t *testing.T) {
	h := newHarness(t, nil)
	status := "language_unavailable"
	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		if op == "whatsapp.transcribe" {
			return map[string]any{"items": []map[string]any{{"message_id": "1", "transcript_status": status,
				"text": "🎤 [Voice message, no speech model for Arabic (Saudi Arabia) on this Mac]"}}}, nil
		}
		return voiceChat(1, nil)(op, params)
	}
	chat := map[string]any{"chat_id": "15550100001@s.whatsapp.net"}
	mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	status = "no_speech"
	mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	mustOKPair(t)(h.run(t, "whatsapp_get_chat", chat))
	if n := len(transcribeCalls(h)); n != 2 {
		t.Fatalf("transcribe calls = %d, want 2: a missing model is retried, no speech is kept", n)
	}
}

func TestWhatsAppVoiceTranscriptIsTruncatedToMaxText(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = voiceChat(1, nil)
	out := mustOKPair(t)(h.run(t, "whatsapp_get_chat", map[string]any{"chat_id": "15550100001@s.whatsapp.net", "max_text_chars": 5}))
	item := voiceItems(t, out)[0]
	if item["text"] != "🎤 Voi" || item["text_truncated"] != true {
		t.Fatalf("voice item = %v", item)
	}
}

func TestWhatsAppGetAttachment(t *testing.T) {
	h := newHarness(t, nil)
	for name, args := range map[string]map[string]any{
		"neither":      {},
		"both":         {"message_id": "1", "avatar_of": "15550100001@s.whatsapp.net"},
		"bad variant":  {"message_id": "1", "variant": "huge"},
		"bad language": {"message_id": "1", "transcript_language": "Arabic please"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.run(t, "whatsapp_get_attachment", args)
			wantCode(t, err, tools.CodeInvalidInput)
		})
	}
	if h.bridge.count() != 0 {
		t.Fatal("invalid input reached the native bridge")
	}

	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		switch {
		case op == "whatsapp.get_attachment" && params["message_id"] == "7":
			return map[string]any{"message_id": "7", "message_kind": "image", "kind": "image", "mime_type": "image/jpeg", "base64": "AAAA"}, nil
		case op == "whatsapp.get_attachment":
			return map[string]any{"message_id": "8", "message_kind": "voice", "voice_key": "8:4096",
				"transcript_status": "skipped", "text": "🎤 [Voice message, 12:00, not transcribed]"}, nil
		case op == "whatsapp.transcribe":
			return map[string]any{"items": []map[string]any{{"message_id": "8", "transcript_status": "ok", "text": "🎤 A long note", "transcript_language": "en-US"}}}, nil
		}
		return map[string]any{}, nil
	}
	out := mustOKPair(t)(h.run(t, "whatsapp_get_attachment", map[string]any{"message_id": "7", "variant": "full"}))
	if call := h.bridge.last(t); call.op != "whatsapp.get_attachment" || call.params["variant"] != "full" {
		t.Fatalf("attachment call = %v", call)
	}
	if out["kind"] != "image" || out["base64"] != "AAAA" || out["can_send"] == nil {
		t.Fatalf("image result = %v", out)
	}
	out = mustOKPair(t)(h.run(t, "whatsapp_get_attachment", map[string]any{"message_id": "8"}))
	call := h.bridge.last(t)
	if call.op != "whatsapp.transcribe" || call.params["time_budget_seconds"] != float64(voiceForAttachment.budget) ||
		call.params["max_duration_seconds"] != float64(voiceForAttachment.longest) {
		t.Fatalf("transcribe call = %v", call)
	}
	if out["text"] != "🎤 A long note" || out["voice_key"] != nil {
		t.Fatalf("voice result = %v", out)
	}
}
