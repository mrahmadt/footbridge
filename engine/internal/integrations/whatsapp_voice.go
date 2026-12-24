package integrations

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"regexp"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	// voiceCacheSize bounds the transcripts kept in memory. They are never written to disk.
	voiceCacheSize = 500
	// voiceListLimit and voiceListBudget bound transcription in one read: at most this many
	// new transcripts, and none started after this many seconds. Cached ones are free.
	voiceListLimit  = 10
	voiceListBudget = 40
	// voiceListLongest skips voice messages longer than this, in seconds, in reads.
	voiceListLongest = 600
)

var voiceLanguagePattern = regexp.MustCompile(`^[A-Za-z]{2,3}([-_][A-Za-z0-9]{2,8}){0,3}$`)

// WhatsAppVoice transcribes WhatsApp voice messages through the native bridge, which uses
// Apple's on-device speech models, and keeps transcripts in memory so repeated reads are fast.
// The bridge runs as a new process for every call, so the cache lives here.
type WhatsAppVoice struct {
	bridge   native.Caller
	language func() string

	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List
}

type voiceEntry struct {
	key    string
	result voiceResult
}

type voiceResult struct {
	MessageID string `json:"message_id"`
	Status    string `json:"transcript_status"`
	Text      string `json:"text"`
	Language  string `json:"transcript_language"`
	Error     string `json:"error"`
}

// NewWhatsAppVoice returns a transcriber. language returns the owner's default
// transcription language; empty means the Mac's language.
func NewWhatsAppVoice(bridge native.Caller, language func() string) *WhatsAppVoice {
	if language == nil {
		language = func() string { return "" }
	}
	return &WhatsAppVoice{bridge: bridge, language: language, entries: map[string]*list.Element{}, order: list.New()}
}

// ValidVoiceLanguage reports whether s looks like a BCP 47 language tag, such as ar-SA.
func ValidVoiceLanguage(s string) bool { return voiceLanguagePattern.MatchString(s) }

func voiceLanguage(field, value string) error {
	if value != "" && !ValidVoiceLanguage(value) {
		return tools.Invalid("%s must be a language code such as ar-SA or en-US", field)
	}
	return nil
}

func (v *WhatsAppVoice) resolve(override string) string {
	if override != "" {
		return override
	}
	return v.language()
}

func (v *WhatsAppVoice) get(key string) (voiceResult, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	element, ok := v.entries[key]
	if !ok {
		return voiceResult{}, false
	}
	v.order.MoveToFront(element)
	return element.Value.(*voiceEntry).result, true
}

// put keeps only transcripts that won't change; failures and missing models are tried again.
func (v *WhatsAppVoice) put(key string, result voiceResult) {
	if result.Status != "ok" && result.Status != "no_speech" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if element, ok := v.entries[key]; ok {
		element.Value.(*voiceEntry).result = result
		v.order.MoveToFront(element)
		return
	}
	v.entries[key] = v.order.PushFront(&voiceEntry{key: key, result: result})
	for v.order.Len() > voiceCacheSize {
		oldest := v.order.Back()
		v.order.Remove(oldest)
		delete(v.entries, oldest.Value.(*voiceEntry).key)
	}
}

// voiceRequest bounds one whatsapp.transcribe call. The bridge starts no transcription after budget
// seconds and gives each one at most budget+15 seconds, so timeout leaves it time to answer.
type voiceRequest struct {
	limit, budget, longest int
	timeout                time.Duration
	skipped                string
}

const voiceAttachmentLongest = 1800

var (
	voiceForList = voiceRequest{limit: voiceListLimit, budget: voiceListBudget, longest: voiceListLongest, timeout: 70 * time.Second,
		skipped: "Some voice messages weren't transcribed, to keep this call fast. whatsapp_get_attachment with a voice message's message_id transcribes it."}
	voiceForAttachment = voiceRequest{limit: 1, budget: 100, longest: voiceAttachmentLongest, timeout: 130 * time.Second,
		skipped: "Voice messages longer than 30 minutes aren't transcribed."}
	voiceForEvent = voiceRequest{limit: 1, budget: 30, longest: voiceListLongest, timeout: 55 * time.Second}
)

// transcribe returns results by message ID for voice messages not in the cache.
func (v *WhatsAppVoice) transcribe(ctx context.Context, ids []string, language string, req voiceRequest) (map[string]voiceResult, error) {
	params := map[string]any{"message_ids": ids, "time_budget_seconds": req.budget, "max_duration_seconds": req.longest}
	set(params, "language", language)
	var out struct {
		Items []voiceResult `json:"items"`
	}
	if err := v.bridge.Call(ctx, "whatsapp.transcribe", params, &out, native.WithTimeout(req.timeout)); err != nil {
		return nil, err
	}
	results := make(map[string]voiceResult, len(out.Items))
	for _, item := range out.Items {
		if item.Error == "" && item.Status != "" {
			results[item.MessageID] = item
		}
	}
	return results, nil
}

// fill replaces the placeholder text of voice messages in a WhatsApp result with
// transcripts, and removes the voice_key fields the bridge adds for this. Voice
// messages left untranscribed keep their placeholder, and the result gets a warning.
func (v *WhatsAppVoice) fill(ctx context.Context, out object, override string, maxText int, req voiceRequest) object {
	if v == nil || !containsVoice(out) {
		return out
	}
	doc := map[string]any{}
	for key, raw := range out {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil {
			return out
		}
		doc[key] = value
	}
	var voices []map[string]any
	collectVoices(doc, &voices)
	language := v.resolve(override)
	var missing []string
	wanted := map[string]bool{}
	for _, item := range voices {
		key, _ := item["voice_key"].(string)
		if result, ok := v.get(key + "|" + language); ok {
			applyVoice(item, result, maxText)
			continue
		}
		id, _ := item["message_id"].(string)
		if id != "" && !wanted[id] && len(missing) < req.limit {
			wanted[id] = true
			missing = append(missing, id)
		}
	}
	var failure error
	if len(missing) > 0 {
		results, err := v.transcribe(ctx, missing, language, req)
		failure = err
		for _, item := range voices {
			id, _ := item["message_id"].(string)
			if result, ok := results[id]; ok {
				key, _ := item["voice_key"].(string)
				v.put(key+"|"+language, result)
				applyVoice(item, result, maxText)
			}
		}
	}
	skipped := 0
	for _, item := range voices {
		if item["transcript_status"] == "skipped" {
			skipped++
		}
		delete(item, "voice_key")
	}
	for key := range out {
		if _, kept := doc[key]; !kept {
			delete(out, key)
		}
	}
	for key, value := range doc {
		out[key] = mustJSON(value)
	}
	switch {
	case failure != nil:
		addWarning(out, map[string]any{"code": "transcription_failed",
			"message": "Voice messages couldn't be transcribed this time: " + tools.AsError(failure).Message})
	case skipped > 0:
		addWarning(out, map[string]any{"code": "transcripts_skipped", "count": skipped, "message": req.skipped})
	}
	return out
}

// eventText returns the text of one voice message for a webhook delivery: its transcript, or
// placeholder when there's none. An error means the bridge failed, so it can be tried again.
func (v *WhatsAppVoice) eventText(ctx context.Context, messageID, voiceKey, placeholder string) (string, error) {
	language := v.resolve("")
	key := voiceKey + "|" + language
	if result, ok := v.get(key); ok {
		return result.Text, nil
	}
	results, err := v.transcribe(ctx, []string{messageID}, language, voiceForEvent)
	if err != nil {
		return placeholder, err
	}
	result, ok := results[messageID]
	if !ok {
		return placeholder, nil
	}
	v.put(key, result)
	return result.Text, nil
}

// fillList transcribes voice messages in a read's result, within the read budget.
func (v *WhatsAppVoice) fillList(ctx context.Context, out object, err error, override string, maxText int) (object, error) {
	if err != nil {
		return nil, err
	}
	return v.fill(ctx, out, override, maxText, voiceForList), nil
}

func containsVoice(out object) bool {
	if _, ok := out["voice_key"]; ok {
		return true
	}
	for _, raw := range out {
		if bytes.Contains(raw, []byte(`"voice_key"`)) {
			return true
		}
	}
	return false
}

func collectVoices(value any, found *[]map[string]any) {
	switch typed := value.(type) {
	case map[string]any:
		if _, ok := typed["voice_key"]; ok {
			*found = append(*found, typed)
		}
		for _, child := range typed {
			collectVoices(child, found)
		}
	case []any:
		for _, child := range typed {
			collectVoices(child, found)
		}
	}
}

func applyVoice(item map[string]any, result voiceResult, maxText int) {
	text, truncated := truncateRunes(result.Text, maxText)
	item["text"] = text
	item["text_truncated"] = truncated
	item["transcript_status"] = result.Status
	if result.Language != "" {
		item["transcript_language"] = result.Language
	} else {
		delete(item, "transcript_language")
	}
}

func addWarning(out object, warning map[string]any) {
	var warnings []any
	if raw, ok := out["warnings"]; ok {
		_ = json.Unmarshal(raw, &warnings)
	}
	out["warnings"] = mustJSON(append(warnings, warning))
}
