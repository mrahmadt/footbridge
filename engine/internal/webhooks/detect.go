package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	pageSize        = 200
	maxPagesPerTick = 5
	// holdLimit bounds how long a row the source app is still writing can
	// delay the checkpoint before it is captured as it is.
	holdLimit = 2 * time.Minute
	// historySkew tolerates out-of-order arrival (fetch intervals, offline
	// phones) relative to the frozen floor.
	historySkew = 6 * time.Hour
	// burstQuiet ends a burst of source activity.
	burstQuiet = 5 * time.Minute
	// catchUpWindow bounds catch-up after the engine or source was away.
	catchUpWindow = 7 * 24 * time.Hour
	// probeMaxSkip forces a poll even when the change probe sees nothing.
	probeMaxSkip  = 60 * time.Second
	ownAddressTTL = 10 * time.Minute
	// maxPending pauses intake (the checkpoint does not advance) so the
	// queue cannot grow without bound while a receiver is down.
	maxPending = 100_000
)

// Skip reasons reported in status.
const (
	skipFromMe     = "sent_by_me"
	skipMailbox    = "excluded_mailbox"
	skipDeleted    = "deleted"
	skipHistorical = "historical"
	skipTooOld     = "outside_catch_up_window"
)

var excludedMailboxes = map[string]bool{
	"sent": true, "sent messages": true, "sent items": true, "sent mail": true,
	"drafts": true, "draft": true, "outbox": true,
	"trash": true, "deleted messages": true, "deleted items": true, "bin": true,
	"junk": true, "junk e-mail": true, "junk email": true, "spam": true,
}

// candidate is one source row classified for capture.
type candidate struct {
	row        int64
	incomplete bool
	skip       string
	allMail    bool
	key        string
	accountID  string
	mailbox    string
	chatID     string
	occurredAt *time.Time
	detail     eventDetail
}

type mailItem struct {
	MessageID         int64     `json:"message_id"`
	Subject           *string   `json:"subject"`
	From              *Person   `json:"from"`
	To                []Person  `json:"to"`
	Cc                []Person  `json:"cc"`
	DateReceived      *string   `json:"date_received"`
	DateSent          *string   `json:"date_sent"`
	AccountID         *string   `json:"account_id"`
	Mailbox           *string   `json:"mailbox"`
	ConversationID    *int64    `json:"conversation_id"`
	InternetMessageID *string   `json:"internet_message_id"`
	Deleted           bool      `json:"deleted"`
	AttachmentNames   *[]string `json:"attachment_names"`
}

type mailPage struct {
	Items []mailItem `json:"items"`
	Max   int64      `json:"max_message_id"`
}

type messageItem struct {
	RowID     int64   `json:"rowid"`
	MessageID *string `json:"message_id"`
	ChatID    *string `json:"chat_id"`
	Date      *string `json:"date"`
	IsFromMe  bool    `json:"is_from_me"`
	Sender    *struct {
		Handle *string `json:"handle"`
		Name   *string `json:"name"`
	} `json:"sender"`
	Service        *string           `json:"service"`
	HasAttachments bool              `json:"has_attachments"`
	Attachments    []json.RawMessage `json:"attachments"`
	ReplyTo        *string           `json:"reply_to_message_id"`
}

type messagesPage struct {
	Items []messageItem `json:"items"`
	Max   int64         `json:"max_rowid"`
}

// whatsappItem is one row from whatsapp.since. The bridge returns only
// incoming messages from chats the WhatsApp tools can read.
type whatsappItem struct {
	RowID     int64           `json:"rowid"`
	MessageID string          `json:"message_id"`
	StanzaID  *string         `json:"stanza_id"`
	ChatID    *string         `json:"chat_id"`
	ChatName  *string         `json:"chat_name"`
	IsGroup   bool            `json:"is_group"`
	Date      *string         `json:"date"`
	IsFromMe  bool            `json:"is_from_me"`
	Sender    *WhatsAppSender `json:"sender"`
	Kind      string          `json:"kind"`
}

type whatsappPage struct {
	Items []whatsappItem `json:"items"`
	Max   int64          `json:"max_rowid"`
}

// whatsappContainer is WhatsApp for Mac's shared group container.
func whatsappContainer(home string) string {
	return filepath.Join(home, "Library", "Group Containers", "group.net.whatsapp.WhatsApp.shared")
}

func errorCode(err error) string {
	var te *tools.Error
	switch {
	case errors.As(err, &te):
		return string(te.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return string(tools.CodeTimeout)
	case errors.Is(err, context.Canceled):
		return string(tools.CodeCancelled)
	}
	return string(tools.CodeInternal)
}

// fetch reads one page of rows above after, or only the current maximum row
// when checkpointOnly is set.
func (s *Service) fetch(ctx context.Context, integration identity.Integration, after int64, checkpointOnly, resolveContacts bool) ([]candidate, int64, error) {
	opts := []native.Option{native.WithTimeout(60 * time.Second)}
	switch integration {
	case identity.Mail:
		params := map[string]any{"after_message_id": after, "limit": pageSize}
		if checkpointOnly {
			params["checkpoint_only"] = true
		}
		var page mailPage
		if err := s.bridge.Call(ctx, "mail.since", params, &page, opts...); err != nil {
			return nil, 0, err
		}
		out := make([]candidate, 0, len(page.Items))
		for _, item := range page.Items {
			out = append(out, mailCandidate(item))
		}
		return out, page.Max, nil
	case identity.Messages:
		params := map[string]any{"after_rowid": after, "limit": pageSize, "max_text": 1, "resolve_contacts": resolveContacts}
		if checkpointOnly {
			params["checkpoint_only"] = true
		}
		var page messagesPage
		if err := s.bridge.Call(ctx, "messages.since", params, &page, opts...); err != nil {
			return nil, 0, err
		}
		out := make([]candidate, 0, len(page.Items))
		for _, item := range page.Items {
			out = append(out, messageCandidate(item))
		}
		return out, page.Max, nil
	case identity.WhatsApp:
		params := map[string]any{"after_rowid": after, "limit": pageSize, "max_text": 1}
		if checkpointOnly {
			params["checkpoint_only"] = true
		}
		var page whatsappPage
		if err := s.bridge.Call(ctx, "whatsapp.since", params, &page, opts...); err != nil {
			return nil, 0, err
		}
		out := make([]candidate, 0, len(page.Items))
		for _, item := range page.Items {
			out = append(out, whatsappCandidate(item))
		}
		return out, page.Max, nil
	}
	return nil, 0, fmt.Errorf("unsupported integration %q", integration)
}

func mailboxLeaf(mailbox string) string {
	if i := strings.LastIndex(mailbox, "/"); i >= 0 {
		mailbox = mailbox[i+1:]
	}
	return strings.ToLower(strings.TrimSpace(mailbox))
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func mailCandidate(item mailItem) candidate {
	c := candidate{row: item.MessageID, accountID: deref(item.AccountID), mailbox: deref(item.Mailbox)}
	leaf := mailboxLeaf(c.mailbox)
	c.allMail = leaf == "all mail"
	from := item.From
	if from != nil && strings.TrimSpace(from.Address) == "" {
		from = nil
	}
	if from == nil && strings.TrimSpace(deref(item.Subject)) == "" {
		c.incomplete = true
	}
	switch {
	case item.Deleted:
		c.skip = skipDeleted
	case excludedMailboxes[leaf]:
		c.skip = skipMailbox
	}
	received := parseTime(item.DateReceived)
	c.occurredAt = received
	if imid := nonEmpty(item.InternetMessageID); imid != nil {
		c.key = "mail|" + strings.ToLower(c.accountID) + "|" + *imid
	} else {
		c.key = "mail|row|" + strconv.FormatInt(item.MessageID, 10)
	}
	var count *int
	if item.AttachmentNames != nil {
		n := len(*item.AttachmentNames)
		count = &n
	}
	to, cc := item.To, item.Cc
	if to == nil {
		to = []Person{}
	}
	if cc == nil {
		cc = []Person{}
	}
	data := MailData{
		MessageID:         item.MessageID,
		InternetMessageID: nonEmpty(item.InternetMessageID),
		AccountID:         nonEmpty(item.AccountID),
		Mailbox:           nonEmpty(item.Mailbox),
		ConversationID:    item.ConversationID,
		From:              from,
		To:                to,
		Cc:                cc,
		Subject:           deref(item.Subject),
		DateSent:          parseTime(item.DateSent),
		DateReceived:      received,
		AttachmentCount:   count,
		BodyState:         BodyNotRequested,
	}
	raw, _ := json.Marshal(data)
	c.detail = eventDetail{OccurredAt: received, AccountID: c.accountID, Mailbox: c.mailbox, Data: raw, MailRowID: item.MessageID}
	return c
}

func messageCandidate(item messageItem) candidate {
	c := candidate{row: item.RowID, chatID: deref(item.ChatID)}
	guid := deref(item.MessageID)
	if guid == "" || c.chatID == "" {
		c.incomplete = true
	}
	if item.IsFromMe {
		c.skip = skipFromMe
	}
	c.occurredAt = parseTime(item.Date)
	c.key = "messages|" + guid
	if guid == "" {
		c.key = "messages|row|" + strconv.FormatInt(item.RowID, 10)
	}
	var sender *Sender
	if item.Sender != nil && deref(item.Sender.Handle) != "" {
		sender = &Sender{Handle: *item.Sender.Handle, Name: nonEmpty(item.Sender.Name)}
	}
	var count *int
	if item.Attachments != nil || !item.HasAttachments {
		n := len(item.Attachments)
		count = &n
	}
	data := MessagesData{
		MessageID:        guid,
		ChatID:           nonEmpty(item.ChatID),
		Service:          normalizeService(item.Service),
		Sender:           sender,
		ReplyToMessageID: nonEmpty(item.ReplyTo),
		AttachmentCount:  count,
		BodyState:        BodyNotRequested,
	}
	raw, _ := json.Marshal(data)
	c.detail = eventDetail{OccurredAt: c.occurredAt, ChatID: c.chatID, Data: raw, MessageRowID: item.RowID, MessageGUID: guid}
	return c
}

// whatsappCandidate keys an event by chat and stanza ID, which stay the same
// if WhatsApp rebuilds its database; stanza IDs alone repeat across chats.
func whatsappCandidate(item whatsappItem) candidate {
	c := candidate{row: item.RowID, chatID: deref(item.ChatID)}
	if c.chatID == "" {
		c.incomplete = true
	}
	if item.IsFromMe {
		c.skip = skipFromMe
	}
	c.occurredAt = parseTime(item.Date)
	stanza := deref(item.StanzaID)
	c.key = "whatsapp|" + c.chatID + "|" + stanza
	if stanza == "" || c.chatID == "" {
		c.key = "whatsapp|row|" + strconv.FormatInt(item.RowID, 10)
	}
	var sender *WhatsAppSender
	if item.Sender != nil {
		sender = &WhatsAppSender{Name: nonEmpty(item.Sender.Name), Phone: nonEmpty(item.Sender.Phone)}
	}
	messageID := item.MessageID
	if messageID == "" {
		messageID = strconv.FormatInt(item.RowID, 10)
	}
	kind := item.Kind
	if kind == "" {
		kind = "other"
	}
	data := WhatsAppData{
		MessageID: messageID,
		ChatID:    c.chatID,
		ChatName:  nonEmpty(item.ChatName),
		IsGroup:   item.IsGroup,
		Sender:    sender,
		Kind:      kind,
		BodyState: BodyNotRequested,
	}
	raw, _ := json.Marshal(data)
	c.detail = eventDetail{OccurredAt: c.occurredAt, ChatID: c.chatID, Data: raw, MessageRowID: item.RowID, StanzaID: stanza}
	return c
}

// matches reports whether a subscription filter accepts an event.
func (f Filter) matches(integration identity.Integration, accountID, mailbox, chatID string) bool {
	switch integration {
	case identity.Mail:
		if len(f.AccountIDs) > 0 && !containsFold(f.AccountIDs, accountID) {
			return false
		}
		if len(f.Mailboxes) > 0 && !containsFold(f.Mailboxes, mailbox) {
			return false
		}
	case identity.Messages, identity.WhatsApp:
		if len(f.ChatIDs) > 0 {
			for _, id := range f.ChatIDs {
				if id == chatID {
					return true
				}
			}
			return false
		}
	}
	return true
}

func containsFold(values []string, value string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), value) {
			return true
		}
	}
	return false
}

// pollSource runs one detection pass for an integration.
func (s *Service) pollSource(ctx context.Context, integration identity.Integration, force bool) {
	now := s.now()
	rt := s.runtime(integration)
	s.mu.Lock()
	wait := now.Before(rt.nextPoll)
	backlog := rt.backlog
	s.mu.Unlock()
	if wait {
		return
	}
	subs := s.activeSubscriptions(integration)
	state := s.store.source(integration)
	if len(subs) == 0 {
		// Without a subscriber nothing is observed; the next subscription
		// starts from a fresh baseline instead of replaying history.
		if state.Baselined {
			state = sourceState{Gaps: state.Gaps, LastPollAt: state.LastPollAt}
			if err := s.store.putSource(integration, state); err != nil {
				s.logf("webhooks: %s: saving source state failed", integration)
			}
		}
		s.mu.Lock()
		rt.fingerprint = ""
		rt.backlog = false
		s.mu.Unlock()
		return
	}
	if !s.sealer.Unlocked() {
		return
	}
	if s.store.pendingCount() >= maxPending {
		s.mu.Lock()
		s.backpressure = true
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	s.backpressure = false
	s.mu.Unlock()
	var fingerprint string
	if s.probe != nil {
		if fp, ok := s.probe(integration); ok {
			s.mu.Lock()
			unchanged := fp == rt.fingerprint
			s.mu.Unlock()
			if unchanged && !force && !backlog && len(state.Holds) == 0 &&
				state.Baselined && now.Sub(state.LastPollAt) < probeMaxSkip {
				return
			}
			fingerprint = fp
		}
	}
	more, err := s.pollPages(ctx, integration, subs, state, now)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		rt.failures++
		delay := time.Duration(float64(s.pollInterval) * math.Pow(2, float64(min(rt.failures, 6))))
		rt.nextPoll = now.Add(min(delay, maxPollBackoff))
		rt.lastError = errorCode(err)
		at := now
		rt.lastErrorAt = &at
		rt.fingerprint = ""
		return
	}
	rt.failures = 0
	rt.nextPoll = time.Time{}
	rt.backlog = more
	rt.lastError = ""
	rt.lastErrorAt = nil
	rt.fingerprint = fingerprint
	at := now
	rt.lastSuccess = &at
}

const maxPollBackoff = 60 * time.Second

func (s *Service) rebaseline(ctx context.Context, integration identity.Integration, state sourceState, now time.Time, gap string) error {
	_, maxRow, err := s.fetch(ctx, integration, 0, true, false)
	if err != nil {
		return err
	}
	next := sourceState{Baselined: true, Checkpoint: maxRow, LastPollAt: now, LastAdvanceAt: now, Watermark: now, Floor: now, Gaps: state.Gaps}
	if gap != "" {
		next.addGap(now, gap)
	}
	return s.store.putSource(integration, next)
}

func (s *Service) pollPages(ctx context.Context, integration identity.Integration, subs []Subscription, state sourceState, now time.Time) (bool, error) {
	if !state.Baselined {
		return false, s.rebaseline(ctx, integration, state, now, "")
	}
	if !state.LastPollAt.IsZero() && now.Sub(state.LastPollAt) > catchUpWindow {
		return false, s.rebaseline(ctx, integration, state, now, "catch_up_window_exceeded")
	}
	if state.Holds == nil {
		state.Holds = map[string]time.Time{}
	}
	// A new burst of source activity freezes the floor at the newest
	// message seen before it.
	newBurst := now.Sub(state.LastAdvanceAt) > burstQuiet
	floor := state.Floor
	if newBurst {
		floor = state.Watermark
	}
	threshold := floor.Add(-historySkew)
	windowStart := now.Add(-catchUpWindow)
	cursor := state.Checkpoint
	holdFloor := int64(math.MaxInt64)
	tooOldRecorded := false
	advanced := false
	for page := 0; page < maxPagesPerTick; page++ {
		resolveContacts := false
		if integration == identity.Messages {
			for _, sub := range subs {
				if s.authorize(sub.ClientID, identity.Contacts) == nil {
					resolveContacts = true
					break
				}
			}
		}
		cands, maxRow, err := s.fetch(ctx, integration, cursor, false, resolveContacts)
		if err != nil {
			return false, err
		}
		if maxRow < state.Checkpoint {
			// The source database was replaced or rebuilt; row IDs restart.
			return false, s.rebaseline(ctx, integration, state, now, "source_reset")
		}
		var ordered []candidate
		for _, preferAllMail := range []bool{false, true} {
			for _, c := range cands {
				if c.allMail == preferAllMail {
					ordered = append(ordered, c)
				}
			}
		}
		var own map[string]bool
		if integration == identity.Mail && len(cands) > 0 {
			own, err = s.ownAddresses(ctx)
			if err != nil {
				return false, err
			}
		}
		var captures []capture
		for _, c := range ordered {
			rowKey := strconv.FormatInt(c.row, 10)
			if c.incomplete && c.skip == "" {
				since, ok := state.Holds[rowKey]
				if !ok {
					state.Holds[rowKey] = now
					since = now
				}
				if now.Sub(since) < holdLimit {
					holdFloor = min(holdFloor, c.row)
					continue
				}
			}
			if c.skip == "" && integration == identity.Mail && own != nil {
				var data MailData
				if json.Unmarshal(c.detail.Data, &data) == nil && data.From != nil && own[strings.ToLower(strings.TrimSpace(data.From.Address))] {
					c.skip = skipFromMe
				}
			}
			if c.skip == "" && c.occurredAt != nil {
				switch {
				case c.occurredAt.Before(windowStart) && !c.occurredAt.Before(threshold):
					c.skip = skipTooOld
					if !tooOldRecorded {
						state.addGap(now, "catch_up_window_exceeded")
						tooOldRecorded = true
					}
				case c.occurredAt.Before(threshold):
					c.skip = skipHistorical
				}
			}
			if c.occurredAt != nil && c.skip != skipFromMe && !c.occurredAt.After(now) && c.occurredAt.After(state.Watermark) {
				state.Watermark = *c.occurredAt
			}
			if c.skip != "" {
				s.countSkip(integration, c.skip)
				continue
			}
			if capture, ok := s.buildCapture(integration, subs, c, now); ok {
				captures = append(captures, capture)
			}
		}
		last := cursor
		for _, c := range cands {
			last = max(last, c.row)
		}
		full := len(cands) >= pageSize
		next := last
		if !full {
			next = max(next, maxRow)
		}
		if next > cursor {
			advanced = true
		}
		cursor = next
		checkpoint := next
		if holdFloor != math.MaxInt64 {
			checkpoint = min(checkpoint, holdFloor-1)
		}
		state.Checkpoint = max(state.Checkpoint, checkpoint)
		for key := range state.Holds {
			if row, _ := strconv.ParseInt(key, 10, 64); row <= state.Checkpoint {
				delete(state.Holds, key)
			}
		}
		state.LastPollAt = now
		if advanced {
			if newBurst {
				state.Floor = floor
				newBurst = false
			}
			state.LastAdvanceAt = now
		}
		created, err := s.store.commitCaptures(integration, captures, state, now)
		if err != nil {
			return false, err
		}
		if created > 0 {
			s.countCaptured(integration, created)
			s.wakeDelivery()
		}
		if !full {
			return len(state.Holds) > 0, nil
		}
	}
	return true, nil
}

// buildCapture creates an event and one delivery per matching subscription.
func (s *Service) buildCapture(integration identity.Integration, subs []Subscription, c candidate, now time.Time) (capture, bool) {
	id := newID(now)
	out := capture{}
	for _, sub := range subs {
		if !sub.Filter.matches(integration, c.accountID, c.mailbox, c.chatID) {
			continue
		}
		next := now
		out.deliveries = append(out.deliveries, Delivery{
			ID: newID(now), EventID: id, EventType: eventType(integration), SubscriptionID: sub.ID, ClientID: sub.ClientID,
			State: StatePending, CreatedAt: now, UpdatedAt: now, NextAttemptAt: &next,
		})
		out.keys = append(out.keys, sub.ID+"|"+c.key)
	}
	if len(out.deliveries) == 0 {
		return capture{}, false
	}
	raw, _ := json.Marshal(c.detail)
	sealed, err := s.sealer.Seal(raw, eventPurpose(id))
	if err != nil {
		return capture{}, false
	}
	out.event = event{ID: id, Type: eventType(integration), Integration: integration, ObservedAt: now, Sealed: sealed}
	return out, true
}

func eventType(integration identity.Integration) string {
	switch integration {
	case identity.Mail:
		return TypeMailReceived
	case identity.WhatsApp:
		return TypeWhatsAppReceived
	}
	return TypeMessagesReceived
}

func eventPurpose(id string) string        { return "webhook-event:" + id }
func subscriptionPurpose(id string) string { return "webhook-subscription:" + id }

// Cache successful lookups only; on failure the poller backs off without
// advancing past messages whose sender it cannot classify.
func (s *Service) ownAddresses(ctx context.Context) (map[string]bool, error) {
	now := s.now()
	s.mu.Lock()
	cached, at, warned := s.own, s.ownAt, s.ownWarning
	s.mu.Unlock()
	if !at.IsZero() && now.Sub(at) < ownAddressTTL {
		return cached, nil
	}
	var out struct {
		Items []struct {
			EmailAddresses []string `json:"email_addresses"`
		} `json:"items"`
	}
	err := s.bridge.Call(ctx, "mail.accounts", map[string]any{}, &out, native.WithTimeout(30*time.Second))
	set := map[string]bool{}
	if err == nil {
		for _, account := range out.Items {
			found := false
			for _, address := range account.EmailAddresses {
				if key := strings.ToLower(strings.TrimSpace(address)); key != "" {
					set[key] = true
					found = true
				}
			}
			if !found {
				err = &tools.Error{Code: tools.CodeSourceUnavailable, Message: "A Mail account did not provide its addresses"}
				break
			}
		}
		if len(out.Items) == 0 {
			err = &tools.Error{Code: tools.CodeSourceUnavailable, Message: "Mail did not provide any accounts"}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.own = nil
		s.ownAt = time.Time{}
		s.ownWarning = "own_addresses_unavailable:" + errorCode(err)
		if warned == "" {
			s.logf("webhooks: own Mail addresses unavailable (%s); Mail detection paused", errorCode(err))
		}
		return nil, err
	}
	s.own = set
	s.ownAt = now
	s.ownWarning = ""
	return set, nil
}

// fileProbe fingerprints the source databases so polling can skip the
// bridge when nothing changed. It reports false when the files cannot be
// inspected, in which case the source is polled normally.
func fileProbe(home string) func(identity.Integration) (string, bool) {
	return func(integration identity.Integration) (string, bool) {
		var paths []string
		switch integration {
		case identity.Messages:
			base := filepath.Join(home, "Library", "Messages", "chat.db")
			paths = []string{base, base + "-wal"}
		case identity.WhatsApp:
			base := filepath.Join(whatsappContainer(home), "ChatStorage.sqlite")
			paths = []string{base, base + "-wal"}
		case identity.Mail:
			matches, err := filepath.Glob(filepath.Join(home, "Library", "Mail", "V*", "MailData", "Envelope Index*"))
			if err != nil || len(matches) == 0 {
				return "", false
			}
			paths = matches
		default:
			return "", false
		}
		var b strings.Builder
		for _, path := range paths {
			info, err := os.Stat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", false
			}
			fmt.Fprintf(&b, "%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
		}
		if b.Len() == 0 {
			return "", false
		}
		return b.String(), true
	}
}
