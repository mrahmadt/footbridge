package integrations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type bridgeCall struct {
	op     string
	params map[string]any
	opts   native.CallOptions
}

// fakeBridge records native calls and answers them from respond.
type fakeBridge struct {
	mu      sync.Mutex
	calls   []bridgeCall
	respond func(op string, params map[string]any) (any, error)
}

func (f *fakeBridge) Call(_ context.Context, op string, params any, out any, opts ...native.Option) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	f.mu.Lock()
	f.calls = append(f.calls, bridgeCall{op: op, params: decoded, opts: native.Resolve(opts...)})
	respond := f.respond
	f.mu.Unlock()
	var result any = map[string]any{}
	if respond != nil {
		if result, err = respond(op, decoded); err != nil {
			return err
		}
	}
	data, err = json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (f *fakeBridge) last(t *testing.T) bridgeCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no native call was made")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeBridge) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type harness struct {
	bridge    *fakeBridge
	store     *identity.Store
	executor  *tools.Executor
	principal identity.Principal
	clientID  string
	now       time.Time
}

func newHarness(t *testing.T, configure func(*Deps)) *harness {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := identity.OpenStore(filepath.Join(dir, "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{bridge: &fakeBridge{}, store: store, now: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	h.clientID, h.principal = h.addClient(t, "Primary", identity.AllIntegrations...)
	deps := Deps{Bridge: h.bridge, Now: func() time.Time { return h.now }, Location: time.UTC, ConfirmationKey: []byte("test-confirmation-key")}
	if configure != nil {
		configure(&deps)
	}
	registry := tools.NewRegistry()
	Register(registry, deps)
	h.executor = &tools.Executor{Registry: registry, Store: store}
	return h
}

func (h *harness) addClient(t *testing.T, name string, grants ...identity.Integration) (string, identity.Principal) {
	t.Helper()
	client, key, err := h.store.CreateClient(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, integration := range identity.AllIntegrations {
		if err := h.store.SetIntegrationEnabled(integration, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, integration := range grants {
		if err := h.store.SetGrant(client.ID, integration, true); err != nil {
			t.Fatal(err)
		}
		if integration.SupportsAccessLevels() && integration != identity.ICloudDrive {
			if err := h.store.SetAccess(client.ID, integration, identity.AccessFull); err != nil {
				t.Fatal(err)
			}
		}
	}
	principal, err := h.store.Authenticate(key)
	if err != nil {
		t.Fatal(err)
	}
	return client.ID, principal
}

func TestReadOnlyDeniesEveryMutatingIntegrationToolBeforeInvocation(t *testing.T) {
	h := newHarness(t, nil)
	for _, integration := range identity.AllIntegrations {
		if integration.SupportsAccessLevels() {
			if err := h.store.SetAccess(h.clientID, integration, identity.AccessReadOnly); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tool := range h.executor.Registry.All() {
		if !tool.Integration.SupportsAccessLevels() || tool.ReadOnly || tool.RequiredAccess == identity.AccessReadOnly {
			continue
		}
		t.Run(tool.Name, func(t *testing.T) {
			before := h.bridge.count()
			_, err := h.run(t, tool.Name, map[string]any{})
			code := tools.CodeReadOnly
			if tool.ICloudDriveSharing {
				code = tools.CodePermissionDenied
			}
			wantCode(t, err, code)
			if h.bridge.count() != before {
				t.Fatal("denied operation reached the native bridge")
			}
		})
	}
}

func TestWriteResultWithheldAfterAccessDowngrade(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(_ string, _ map[string]any) (any, error) {
		if err := h.store.SetAccess(h.clientID, identity.Reminders, identity.AccessReadOnly); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"id": "r"}, nil
	}
	_, err := h.run(t, "reminders_complete_reminder", map[string]any{"reminder_id": "r", "completed": true})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if !strings.Contains(err.Message, "may already have been made") {
		t.Fatalf("unknown write outcome not reported: %s", err.Message)
	}
}

func (h *harness) run(t *testing.T, tool string, args any) (map[string]any, *tools.Error) {
	t.Helper()
	return h.runAs(t, h.principal, tool, args)
}

func (h *harness) runAs(t *testing.T, principal identity.Principal, tool string, args any) (map[string]any, *tools.Error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.executor.Execute(context.Background(), principal, tool, raw, "test")
	if err != nil {
		var structured *tools.Error
		if !errors.As(err, &structured) {
			t.Fatalf("%s: unstructured error %v", tool, err)
		}
		return nil, structured
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("%s: result is not an object: %s", tool, out)
	}
	return decoded, nil
}

func mustOK(t *testing.T, out map[string]any, err *tools.Error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error %s: %s", err.Code, err.Message)
	}
	return out
}

func wantCode(t *testing.T, err *tools.Error, code tools.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s, got success", code)
	}
	if err.Code != code {
		t.Fatalf("expected %s, got %s: %s", code, err.Code, err.Message)
	}
}

func TestRegisteredToolInventory(t *testing.T) {
	registry := tools.NewRegistry()
	Register(registry, Deps{Bridge: &fakeBridge{}})
	want := map[identity.Integration][]string{
		identity.Messages:  {"messages_get_chat", "messages_search_chats", "messages_search_messages", "messages_send_messages"},
		identity.WhatsApp:  {"whatsapp_get_attachment", "whatsapp_get_chat", "whatsapp_get_unread", "whatsapp_search_chats", "whatsapp_search_messages", "whatsapp_send_message"},
		identity.Mail:      {"mail_compose_message", "mail_delete_message", "mail_forward_message", "mail_get_attachment", "mail_get_messages", "mail_get_thread", "mail_list_accounts", "mail_list_mailboxes", "mail_move_message", "mail_open_message", "mail_reply_message", "mail_search_messages", "mail_update_read_state"},
		identity.Calendar:  {"calendar_cancel_event", "calendar_create_event", "calendar_find_available_times", "calendar_list_calendars", "calendar_open_event", "calendar_reschedule_event", "calendar_search_events", "calendar_update_event"},
		identity.Reminders: {"reminders_complete_reminder", "reminders_create_list", "reminders_create_reminder", "reminders_delete_list", "reminders_delete_reminder", "reminders_list_lists", "reminders_open_reminder", "reminders_search_reminders", "reminders_update_list", "reminders_update_reminder"},
		identity.Notes:     {"notes_delete_note", "notes_get_attachment", "notes_list_accounts", "notes_list_folders", "notes_open_note", "notes_read_note", "notes_restore_note", "notes_search_notes", "notes_write_note"},
		identity.Contacts:  {"contacts_create", "contacts_get_all", "contacts_search", "contacts_update"},
		identity.ICloudDrive: {
			"icloud_drive_copy_item", "icloud_drive_create_file", "icloud_drive_create_folder",
			"icloud_drive_download_file", "icloud_drive_get_download_link", "icloud_drive_get_metadata",
			"icloud_drive_get_upload_link", "icloud_drive_list_items", "icloud_drive_move_item",
			"icloud_drive_read_file", "icloud_drive_rename_item", "icloud_drive_search_files",
			"icloud_drive_share_file", "icloud_drive_stop_sharing", "icloud_drive_trash_item",
			"icloud_drive_upload_file",
		},
		identity.Shortcuts: {"shortcuts_get", "shortcuts_list", "shortcuts_run"},
		identity.Maps: {
			"maps_find_nearby_places", "maps_get_address", "maps_get_directions",
			"maps_get_travel_time", "maps_search_places",
		},
		identity.Location: {"location_get_current"},
		identity.Weather:  {"weather_get_current", "weather_get_forecast"},
	}
	got := map[identity.Integration][]string{}
	for _, tool := range registry.All() {
		got[tool.Integration] = append(got[tool.Integration], tool.Name)
		if tool.Description == "" || tool.Title == "" {
			t.Errorf("%s needs a title and description", tool.Name)
		}
		if tool.ReadOnly && tool.Destructive {
			t.Errorf("%s cannot be both read-only and destructive", tool.Name)
		}
	}

	total := 0
	for integration, names := range want {
		sort.Strings(got[integration])
		if strings.Join(got[integration], ",") != strings.Join(names, ",") {
			t.Errorf("%s tools = %v, want %v", integration, got[integration], names)
		}
		total += len(names)
	}
	if len(registry.All()) != total || total != 81 {
		t.Fatalf("registered %d tools, want 81", len(registry.All()))
	}
	for _, name := range []string{"messages_send_messages", "mail_compose_message", "mail_reply_message", "mail_forward_message", "shortcuts_run", "whatsapp_send_message"} {
		tool, _ := registry.Lookup(name)
		if tool.ReadOnly || tool.Idempotent || !tool.OpenWorld {
			t.Errorf("%s must be a non-idempotent open-world write", name)
		}
	}
}

func TestICloudDriveToolsUseEachClientsFoldersAndRequireGrant(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.store.SetICloudDriveFolders(h.clientID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}
	otherID, other := h.addClient(t, "Other", identity.ICloudDrive)
	if err := h.store.SetICloudDriveFolders(otherID, []string{"/drive/personal"}); err != nil {
		t.Fatal(err)
	}

	out, err := h.run(t, "icloud_drive_search_files", map[string]any{"query": "report"})
	mustOK(t, out, err)
	call := h.bridge.last(t)
	if call.op != "icloud_drive.search" || call.params["query"] != "report" {
		t.Fatalf("native call = %#v", call)
	}
	if roots, ok := call.params["allowed_roots"].([]any); !ok || len(roots) != 1 || roots[0] != "/drive/work" {
		t.Fatalf("primary allowed_roots = %#v", call.params["allowed_roots"])
	}
	out, err = h.runAs(t, other, "icloud_drive_list_items", map[string]any{})
	mustOK(t, out, err)
	if roots, ok := h.bridge.last(t).params["allowed_roots"].([]any); !ok || len(roots) != 1 || roots[0] != "/drive/personal" {
		t.Fatalf("other allowed_roots = %#v", h.bridge.last(t).params["allowed_roots"])
	}

	_, noFolders := h.addClient(t, "No folders", identity.ICloudDrive)
	_, err = h.runAs(t, noFolders, "icloud_drive_list_items", map[string]any{})
	wantCode(t, err, tools.CodeSourceUnavailable)
	_, mailOnly := h.addClient(t, "Mail only", identity.Mail)
	_, err = h.runAs(t, mailOnly, "icloud_drive_list_items", map[string]any{})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if h.bridge.count() != 2 {
		t.Fatalf("a client without folders or without the grant reached the native bridge: %d calls", h.bridge.count())
	}
}

func TestDeniedIntegrationNeverReachesBridge(t *testing.T) {
	h := newHarness(t, nil)
	_, mailOnly := h.addClient(t, "Mail only", identity.Mail)
	_, err := h.runAs(t, mailOnly, "messages_send_messages", map[string]any{"messages": []any{map[string]any{"to": "+15555550100", "text": "hi"}}})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, mailOnly, "contacts_search", map[string]any{"query": "Ann"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, mailOnly, "contacts_create", map[string]any{"given_name": "Test"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, mailOnly, "notes_read_note", map[string]any{"note_id": "n1", "format": "markdown"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, mailOnly, "notes_write_note", map[string]any{"title": "Plan", "content": "# Plan"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if h.bridge.count() != 0 {
		t.Fatalf("a denied call reached the native bridge %d time(s)", h.bridge.count())
	}
}

func TestContactsCreateAndUpdateValidateAndForwardOnlyExplicitFields(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(op string, _ map[string]any) (any, error) {
		if op == "contacts.create" {
			return map[string]any{"created": true, "contact": map[string]any{"id": "test-id"}}, nil
		}
		return map[string]any{"updated": true, "contact": map[string]any{"id": "test-id"}}, nil
	}

	created, err := h.run(t, "contacts_create", map[string]any{
		"given_name": "Footbridge Test", "family_name": "Contact",
		"emails":   []any{map[string]any{"label": "work", "value": "footbridge-test@example.invalid"}},
		"group_id": "test-group",
	})
	mustOK(t, created, err)
	createCall := h.bridge.last(t)
	if createCall.op != "contacts.create" || createCall.params["allow_duplicate"] != false ||
		createCall.params["group_id"] != "test-group" || createCall.opts.NonIdempotent != true {
		t.Fatalf("create call = %#v", createCall)
	}
	if _, ok := createCall.params["emails"].([]any); !ok {
		t.Fatalf("create emails = %#v", createCall.params["emails"])
	}

	_, err = h.run(t, "contacts_update", map[string]any{
		"contact_id": "test-id", "nickname": "Footbridge", "clear": []string{"department"},
	})
	if err != nil {
		t.Fatalf("contacts_update: %v", err)
	}
	updateCall := h.bridge.last(t)
	if updateCall.op != "contacts.update" || updateCall.params["contact_id"] != "test-id" ||
		updateCall.params["nickname"] != "Footbridge" || updateCall.params["clear"] == nil ||
		updateCall.opts.NonIdempotent != true {
		t.Fatalf("update call = %#v", updateCall)
	}
	if _, err := h.run(t, "contacts_update", map[string]any{
		"contact_id": "test-id", "emails": []any{}, "clear": []string{"emails"},
	}); err == nil || !strings.Contains(err.Message, "cannot be supplied and cleared") {
		t.Fatalf("conflicting field update error = %v", err)
	}
	if _, err := h.run(t, "contacts_create", map[string]any{
		"given_name": "Footbridge", "birthday": "--02-29",
	}); err != nil {
		t.Fatalf("valid yearless leap-day birthday rejected: %v", err)
	}
	if _, err := h.run(t, "contacts_create", map[string]any{
		"given_name": "Footbridge", "birthday": "--02-30",
	}); err == nil || !strings.Contains(err.Message, "birthday") {
		t.Fatalf("invalid birthday error = %v", err)
	}
}

func TestCursorPagingIsScopedToFilters(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		return map[string]any{"items": []any{map[string]any{"chat_id": "c1"}}, "has_more": true}, nil
	}
	out := mustOKPair(t)(h.run(t, "messages_search_chats", map[string]any{"query": "team", "limit": 5}))
	cursor, _ := out["next_cursor"].(string)
	if cursor == "" || out["has_more"] != nil {
		t.Fatalf("expected next_cursor and no has_more: %v", out)
	}
	if call := h.bridge.last(t); call.params["offset"] != 0.0 || call.params["limit"] != 5.0 {
		t.Fatalf("first page params = %v", call.params)
	}
	mustOKPair(t)(h.run(t, "messages_search_chats", map[string]any{"query": "team", "limit": 5, "cursor": cursor}))
	if call := h.bridge.last(t); call.params["offset"] != 5.0 {
		t.Fatalf("second page offset = %v", call.params["offset"])
	}
	_, err := h.run(t, "messages_search_chats", map[string]any{"query": "other", "limit": 5, "cursor": cursor})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "messages_search_chats", map[string]any{"limit": 101})
	wantCode(t, err, tools.CodeInvalidInput)
}

// mustOK adapts a (result, error) pair for inline use.
func mustOKPair(t *testing.T) func(map[string]any, *tools.Error) map[string]any {
	return func(out map[string]any, err *tools.Error) map[string]any { return mustOK(t, out, err) }
}

func TestMessagesContactsResolutionFollowsContactsGrant(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(string, map[string]any) (any, error) { return map[string]any{"items": []any{}}, nil }
	mustOKPair(t)(h.run(t, "messages_search_chats", map[string]any{"query": "Ann"}))
	if h.bridge.last(t).params["resolve_contacts"] != true {
		t.Fatal("a client with Contacts access should get contact names")
	}
	_, messagesOnly := h.addClient(t, "Messages only", identity.Messages)
	mustOKPair(t)(h.runAs(t, messagesOnly, "messages_search_chats", map[string]any{"query": "Ann"}))
	if h.bridge.last(t).params["resolve_contacts"] != false {
		t.Fatal("a client without Contacts access must not receive contact names")
	}
	mustOKPair(t)(h.runAs(t, messagesOnly, "messages_search_messages", map[string]any{"query": "lunch"}))
	if call := h.bridge.last(t); call.params["resolve_contacts"] != false || call.params["scan_limit"] != 20000.0 {
		t.Fatalf("search params = %v", call.params)
	}
}

func TestMessagesSendValidationAndOutcome(t *testing.T) {
	h := newHarness(t, nil)
	cases := []map[string]any{
		{"messages": []any{}},
		{"messages": []any{map[string]any{"text": "no target"}}},
		{"messages": []any{map[string]any{"to": "+15555550100", "chat_id": "c1", "text": "both"}}},
		{"messages": []any{map[string]any{"to": "+15555550100", "text": "  "}}},
		{"messages": []any{map[string]any{"to": "not a handle", "text": "hi"}}},
		{"messages": []any{map[string]any{"chat_id": "c1", "service": "SMS", "text": "hi"}}},
		{"messages": []any{map[string]any{"to": "+15555550100", "service": "fax", "text": "hi"}}},
	}
	for i, args := range cases {
		if _, err := h.run(t, "messages_send_messages", args); err == nil {
			t.Errorf("case %d: invalid send was accepted", i)
		}
	}
	if h.bridge.count() != 0 {
		t.Fatal("invalid sends reached the bridge")
	}
	h.bridge.respond = func(string, map[string]any) (any, error) {
		return map[string]any{"items": []any{map[string]any{"index": 0, "status": "accepted_locally"}}}, nil
	}
	out := mustOKPair(t)(h.run(t, "messages_send_messages", map[string]any{"messages": []any{map[string]any{"to": "+1 (555) 555-0100", "service": "sms", "text": "Hello"}}}))
	call := h.bridge.last(t)
	if call.op != "messages.send" || !call.opts.NonIdempotent || call.opts.Timeout < 30*time.Second {
		t.Fatalf("send call = %+v", call)
	}
	item := call.params["items"].([]any)[0].(map[string]any)
	if item["service"] != "SMS" || item["to"] != "+1 (555) 555-0100" {
		t.Fatalf("item = %v", item)
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "not confirmed delivery") {
		t.Fatalf("send result must say acceptance is not delivery: %v", out)
	}
}

func TestMessagesGetChatRequiresOneLookup(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.run(t, "messages_get_chat", map[string]any{})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "messages_get_chat", map[string]any{"chat_id": "a", "participant": "+15555550100"})
	wantCode(t, err, tools.CodeInvalidInput)
	h.bridge.respond = func(string, map[string]any) (any, error) {
		return nil, &tools.Error{Code: tools.CodeAmbiguous, Message: "several chats match"}
	}
	_, err = h.run(t, "messages_get_chat", map[string]any{"display_name": "Team"})
	wantCode(t, err, tools.CodeAmbiguous)
}

func TestDeleteListConfirmationIsBoundToClientTargetAndTime(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		if op == "reminders.list_snapshot" {
			return map[string]any{"list": map[string]any{"list_id": params["list_id"]}, "reminder_count": 3, "incomplete_count": 2, "fingerprint": "fp-1"}, nil
		}
		return map[string]any{"deleted": true}, nil
	}
	review := mustOKPair(t)(h.run(t, "reminders_delete_list", map[string]any{"list_id": "L1"}))
	token, _ := review["confirmation_token"].(string)
	if token == "" || review["deleted"] != false || !strings.Contains(review["consequence"].(string), "3 reminder") {
		t.Fatalf("review = %v", review)
	}
	if h.bridge.last(t).op != "reminders.list_snapshot" {
		t.Fatal("the review step must not delete")
	}

	_, other := h.addClient(t, "Other", identity.Reminders)
	_, err := h.runAs(t, other, "reminders_delete_list", map[string]any{"list_id": "L1", "confirmation_token": token})
	wantCode(t, err, tools.CodeConfirmation)
	_, err = h.run(t, "reminders_delete_list", map[string]any{"list_id": "L2", "confirmation_token": token})
	wantCode(t, err, tools.CodeConfirmation)
	payload, mac, _ := strings.Cut(token, ".")
	decoded, _ := base64.RawURLEncoding.DecodeString(payload)
	tampered := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(decoded), "L1", "L2", 1))) + "." + mac
	_, err = h.run(t, "reminders_delete_list", map[string]any{"list_id": "L2", "confirmation_token": tampered})
	wantCode(t, err, tools.CodeConfirmation)

	h.now = h.now.Add(11 * time.Minute)
	_, err = h.run(t, "reminders_delete_list", map[string]any{"list_id": "L1", "confirmation_token": token})
	wantCode(t, err, tools.CodeConfirmation)
	h.now = h.now.Add(-11 * time.Minute)

	before := h.bridge.count()
	mustOKPair(t)(h.run(t, "reminders_delete_list", map[string]any{"list_id": "L1", "confirmation_token": token}))
	call := h.bridge.last(t)
	if h.bridge.count() != before+1 || call.op != "reminders.delete_list" || call.params["expected_fingerprint"] != "fp-1" || !call.opts.NonIdempotent {
		t.Fatalf("delete call = %+v", call)
	}
}

func TestFreeSlots(t *testing.T) {
	loc := time.UTC
	from := time.Date(2026, 3, 2, 0, 0, 0, 0, loc) // Monday
	to := from.AddDate(0, 0, 7)
	opts := slotOptions{duration: 30 * time.Minute, dayStart: 9 * 60, dayEnd: 17 * 60, max: 100, loc: loc}
	events := []busyInterval{
		{Start: "2026-03-02T09:00:00Z", End: "2026-03-02T10:00:00Z", Availability: "busy"},
		{Start: "2026-03-02T09:30:00Z", End: "2026-03-02T11:00:00Z", Availability: "busy"}, // overlaps the first
		{Start: "2026-03-02T11:10:00Z", End: "2026-03-02T11:30:00Z", Availability: "busy"}, // leaves a 10-minute gap
		{Start: "2026-03-02T12:00:00Z", End: "2026-03-02T13:00:00Z", Availability: "free"},
		{Start: "2026-03-02T14:00:00Z", End: "2026-03-02T15:00:00Z", Availability: "tentative"},
		{Start: "2026-03-02T15:00:00Z", End: "2026-03-02T16:00:00Z", Availability: "busy", Status: "canceled"},
	}
	slots, truncated := freeSlots(events, from, to, opts)
	if truncated || len(slots) < 2 {
		t.Fatalf("slots = %v truncated=%v", slots, truncated)
	}
	if slots[0].Start != "2026-03-02T11:30:00Z" || slots[0].End != "2026-03-02T14:00:00Z" {
		t.Fatalf("first slot = %+v", slots[0])
	}
	if slots[1].Start != "2026-03-02T15:00:00Z" || slots[1].End != "2026-03-02T17:00:00Z" {
		t.Fatalf("second slot = %+v", slots[1])
	}
	for _, slot := range slots {
		start, _ := time.Parse(time.RFC3339, slot.Start)
		if start.Weekday() == time.Saturday || start.Weekday() == time.Sunday {
			t.Fatalf("weekend slot without include_weekends: %+v", slot)
		}
	}
	if len(slots) != 6 {
		t.Fatalf("expected 2 slots on Monday and 4 full weekdays, got %d", len(slots))
	}
	opts.tentativeFree = true
	slots, _ = freeSlots(events, from, to, opts)
	if slots[0].End != "2026-03-02T17:00:00Z" {
		t.Fatalf("tentative events should count as free: %+v", slots[0])
	}
	opts.max = 2
	slots, truncated = freeSlots(events, from, to, opts)
	if len(slots) != 2 || !truncated {
		t.Fatalf("max_slots not enforced: %d %v", len(slots), truncated)
	}
}

func TestNoteFormatting(t *testing.T) {
	html, err := noteHTML("# Plan\n\n- [link](https://example.com) and <script>alert(1)</script>\n- **bold**", "markdown", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "<script") || strings.Contains(html, "alert(1)</script>") {
		t.Fatalf("script survived: %s", html)
	}
	for _, want := range []string{"<h1>Plan</h1>", `href="https://example.com"`, "<strong>bold</strong>"} {
		if !strings.Contains(html, want) {
			t.Errorf("markdown HTML missing %q: %s", want, html)
		}
	}
	text, _ := noteHTML("a < b\n\nnext", "text", "Title & more")
	if !strings.HasPrefix(text, "<h1>Title &amp; more</h1>") || !strings.Contains(text, "<div>a &lt; b</div>") || !strings.Contains(text, "<div><br/></div>") && !strings.Contains(text, "<div><br></div>") {
		t.Fatalf("text HTML = %s", text)
	}
	unsafe := SanitizeHTML(`<p onclick="x()">Hi<img src="https://tracker.example/p.gif"><a href="javascript:alert(1)">x</a><iframe src="https://e"></iframe></p>`)
	for _, banned := range []string{"onclick", "<img", "javascript:", "<iframe"} {
		if strings.Contains(unsafe, banned) {
			t.Errorf("sanitizer kept %q: %s", banned, unsafe)
		}
	}
	md, err := formatNoteBody(`<div><h1>Title</h1></div><div><b>Bold</b> and <i>it</i></div><ul><li>one</li><li>two</li></ul><div><a href="https://example.com">site</a></div>`, "markdown", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Title", "**Bold**", "*it*", "- one", "- two", "[site](https://example.com)"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}
}

func TestShapeNote(t *testing.T) {
	locked, err := shapeNote(json.RawMessage(`{"note_id":"n1","password_protected":true,"plaintext":"secret","body_html":"<p>secret</p>"}`), "text", 100)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(locked["note"]), "secret") || !strings.Contains(string(locked["note"]), "the note is locked") {
		t.Fatalf("locked note leaked content: %s", locked["note"])
	}
	long, _ := shapeNote(json.RawMessage(`{"note_id":"n2","plaintext":"abcdef","body_html":"<div>abcdef</div>"}`), "text", 3)
	var note map[string]any
	_ = json.Unmarshal(long["note"], &note)
	if note["content"] != "abc" || note["truncated"] != true || note["body_html"] != nil {
		t.Fatalf("shaped note = %v", note)
	}
	_, err = shapeNote(json.RawMessage(`[]`), "text", 3)
	var structured *tools.Error
	if !errors.As(err, &structured) || structured.Code != tools.CodeUnsupportedSchema {
		t.Fatalf("unexpected note shape error = %v", err)
	}
}

func TestNoteTitleAndLinkRoundTrip(t *testing.T) {
	const title = "Build [guide]"
	const url = "https://example.test/guide)?v=2&lang=en"
	source := `<div><div><a href="https://example.test/home">Build [guide]</a></div>` +
		`<h2>Install</h2><h3>Mac</h3><div><a href="` + url + `"><strong>Read</strong> ] here</a></div></div>`
	raw := mustJSON(map[string]string{"title": title, "body_html": source})
	for _, format := range []string{"markdown", "html"} {
		t.Run(format, func(t *testing.T) {
			out, err := shapeNote(raw, format, 1000)
			if err != nil {
				t.Fatal(err)
			}
			var note struct{ Content string }
			if err := json.Unmarshal(out["note"], &note); err != nil {
				t.Fatal(err)
			}
			if format == "markdown" && (!strings.HasPrefix(note.Content, "# ") || !strings.Contains(note.Content, "\n## Install\n") || !strings.Contains(note.Content, "\n### Mac\n")) {
				t.Errorf("missing heading hierarchy: %s", note.Content)
			}
			if format == "html" && !strings.Contains(note.Content, `<h1><a `) {
				t.Errorf("missing linked title: %s", note.Content)
			}
			body, err := noteHTML(note.Content, format, title)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`<h1><a href="https://example.test/home"`, `>Build [guide]</a></h1>`, "<h2>Install</h2>", "<h3>Mac</h3>",
				`href="https://example.test/guide)?v=2&amp;lang=en"`, `><strong>Read</strong> ] here</a>`} {
				if !strings.Contains(body, want) {
					t.Errorf("round trip lost %q: %s", want, body)
				}
			}
			if strings.Count(body, title) != 1 {
				t.Errorf("title repeated: %s", body)
			}
		})
	}
}

func TestNoteTitleOnlyReusesMatchingFirstLine(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`<h2>Plan</h2>`, `<h2>Plan</h2>`},
		{`<h2>Tasks</h2><p>Plan</p>`, `<h1>Plan</h1><h2>Tasks</h2><p>Plan</p>`},
		{`<div>Plan<br>details</div>`, `<h1>Plan</h1><div>Plan<br/>details</div>`},
	} {
		got, err := noteHTML(tc.input, "html", "Plan")
		if err != nil || got != tc.want {
			t.Errorf("noteHTML(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
}

func TestMarkdownNoteLinkPolicy(t *testing.T) {
	raw := mustJSON(map[string]string{"body_html": `<h2><a href="file:///not-shared">Local</a></h2><a href="tel:123">tel:123</a>`})
	out, err := shapeNote(raw, "markdown", 500)
	if err != nil {
		t.Fatal(err)
	}
	var note struct{ Content string }
	if err := json.Unmarshal(out["note"], &note); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(note.Content, "## Local\n") || strings.Contains(note.Content, "file:") {
		t.Errorf("unsupported link should be text: %s", note.Content)
	}
	body, err := noteHTML(note.Content, "markdown", "")
	if err != nil || !strings.Contains(body, `href="tel:123"`) {
		t.Errorf("telephone link lost: %s (%v)", body, err)
	}
}

func TestResolveNoteByTitle(t *testing.T) {
	h := newHarness(t, nil)
	d := &Deps{Bridge: h.bridge}
	h.bridge.respond = func(string, map[string]any) (any, error) {
		return map[string]any{"items": []any{
			map[string]any{"note_id": "n1", "title": "Groceries", "folder": "Notes"},
			map[string]any{"note_id": "n2", "title": "groceries ", "folder": "Home"},
			map[string]any{"note_id": "n3", "title": "Groceries list", "folder": "Notes"},
			map[string]any{"note_id": "n4", "title": "Trip", "folder": "Notes"},
		}}, nil
	}
	_, err := d.resolveNote(context.Background(), noteLookup{Title: "Groceries"})
	var structured *tools.Error
	if !errors.As(err, &structured) || structured.Code != tools.CodeAmbiguous || len(structured.Details["candidates"].([]map[string]string)) != 2 {
		t.Fatalf("ambiguous title error = %v", err)
	}
	id, err := d.resolveNote(context.Background(), noteLookup{Title: "trip"})
	if err != nil || id != "n4" {
		t.Fatalf("resolve trip = %q %v", id, err)
	}
	_, err = d.resolveNote(context.Background(), noteLookup{Title: "Missing"})
	if !errors.As(err, &structured) || structured.Code != tools.CodeNotFound {
		t.Fatalf("missing title error = %v", err)
	}
}

const sampleMail = "From: Sender <sender@example.com>\r\n" +
	"To: you@example.com\r\n" +
	"Subject: =?UTF-8?B?Q2Fmw6k=?=\r\n" +
	"Reply-To: Desk <desk@example.com>\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"outer\"\r\n" +
	"\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=\"inner\"\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain; charset=iso-8859-1\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Caf=E9 menu is=\r\n" +
	" ready\r\n" +
	"--inner\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Caf\xc3\xa9 <b>menu</b></p><script>steal()</script>\r\n" +
	"--inner--\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf; name=\"=?UTF-8?Q?r=C3=A9sum=C3=A9.pdf?=\"\r\n" +
	"Content-Disposition: attachment; filename=\"../evil/r\xc3\xa9sum\xc3\xa9.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBE\r\nRi0x\r\nLjQK\r\n" +
	"--outer\r\n" +
	"Content-Type: image/png\r\n" +
	"Content-Disposition: inline\r\n" +
	"Content-ID: <logo@example>\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"iVBORw0KGgo=\r\n" +
	"--outer\r\n" +
	"Content-Type: application/octet-stream; name=\"broken.bin\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"QUJD=QUJD\r\n" +
	"--outer--\r\n"

func TestParseMail(t *testing.T) {
	parsed, err := parseMail(sampleMail)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "Café menu is ready" {
		t.Fatalf("text = %q", parsed.Text)
	}
	if !strings.Contains(parsed.HTML, "Café") {
		t.Fatalf("html = %q", parsed.HTML)
	}
	if parsed.Headers["reply_to"] != "Desk <desk@example.com>" {
		t.Fatalf("headers = %v", parsed.Headers)
	}
	if len(parsed.Attachments) < 2 {
		t.Fatalf("attachments = %+v", parsed.Attachments)
	}
	pdf := parsed.Attachments[0]
	if pdf.ID != "2" || pdf.Name != ".._evil_résumé.pdf" || pdf.MIMEType != "application/pdf" || pdf.SizeBytes != 9 {
		t.Fatalf("pdf = %+v", pdf)
	}
	logo := parsed.Attachments[1]
	if logo.ID != "3" || !logo.Inline || logo.ContentID != "logo@example" || logo.Name != "attachment.png" {
		t.Fatalf("logo = %+v", logo)
	}
	if len(parsed.Attachments) == 3 {
		t.Logf("lenient base64 decoder accepted the broken part: %+v", parsed.Attachments[2])
	} else if parsed.Unreadable != 1 {
		t.Fatalf("an undecodable part must be reported, got unreadable=%d", parsed.Unreadable)
	}

	meta, data, err := mailPart(sampleMail, "2")
	if err != nil || string(data) != "%PDF-1.4\n" || meta.Name != pdf.Name {
		t.Fatalf("mailPart = %+v %q %v", meta, data, err)
	}
	if _, _, err := mailPart(sampleMail, "9"); err == nil {
		t.Fatal("missing part should fail")
	}
}

func TestParseMailFallsBackToHTMLText(t *testing.T) {
	source := "Subject: x\r\nContent-Type: text/html; charset=windows-1252\r\n\r\n<html><head><title>T</title><style>p{}</style></head><body><p>Price \x80 5</p><ul><li>one</li></ul><a href=\"https://example.com\">site</a></body></html>"
	parsed, err := parseMail(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Price € 5", "- one", "https://example.com"} {
		if !strings.Contains(parsed.Text, want) {
			t.Errorf("text missing %q: %q", want, parsed.Text)
		}
	}
	if strings.Contains(parsed.Text, "p{}") || strings.Contains(parsed.Text, "T\n") {
		t.Errorf("head content leaked into text: %q", parsed.Text)
	}
}

func TestAttachmentPathPolicy(t *testing.T) {
	approved := t.TempDir()
	outside := t.TempDir()
	write := func(dir, name string, size int) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inside := write(approved, "report.pdf", 10)
	secret := write(outside, "secret.txt", 10)
	escape := filepath.Join(approved, "link.txt")
	if err := os.Symlink(secret, escape); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(approved, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(approved, "big.bin")
	f, _ := os.Create(big)
	_ = f.Truncate(maxOutgoingFile + 1)
	_ = f.Close()

	none := &Deps{}
	if _, err := none.attachmentPaths([]string{inside}); !isCode(err, tools.CodeAttachmentForbidden) {
		t.Fatalf("no approved folders: %v", err)
	}
	d := &Deps{AttachmentFolders: func() []string { return []string{approved} }}
	resolvedInside, _ := filepath.EvalSymlinks(inside)
	if got, err := d.attachmentPaths([]string{inside}); err != nil || len(got) != 1 || got[0] != resolvedInside {
		t.Fatalf("inside = %v %v", got, err)
	}
	for name, path := range map[string]string{
		"outside": secret, "symlink escape": escape, "relative": "report.pdf", "traversal": filepath.Join(approved, "..", filepath.Base(outside), "secret.txt"),
		"directory": filepath.Join(approved, "dir"), "root itself": approved, "missing": filepath.Join(approved, "nope"),
	} {
		if _, err := d.attachmentPaths([]string{path}); !isCode(err, tools.CodeAttachmentForbidden) {
			t.Errorf("%s: expected attachment_path_not_allowed, got %v", name, err)
		}
	}
	if _, err := d.attachmentPaths([]string{big}); !isCode(err, tools.CodeInvalidInput) {
		t.Errorf("oversized file: %v", err)
	}
	many := make([]string, maxMailAttachments+1)
	for i := range many {
		many[i] = inside
	}
	if _, err := d.attachmentPaths(many); !isCode(err, tools.CodeInvalidInput) {
		t.Errorf("too many files: %v", err)
	}
}

func isCode(err error, code tools.Code) bool {
	var structured *tools.Error
	return errors.As(err, &structured) && structured.Code == code
}

func TestMailComposeDefaultsToDraft(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(string, map[string]any) (any, error) { return map[string]any{"status": "draft_saved"}, nil }
	out := mustOKPair(t)(h.run(t, "mail_compose_message", map[string]any{"to": []string{"Ann <ann@example.com>"}, "subject": "Hi", "body": "Hello"}))
	call := h.bridge.last(t)
	if call.op != "mail.compose" || call.params["send"] == true || !call.opts.NonIdempotent {
		t.Fatalf("compose call = %+v", call)
	}
	if to := call.params["to"].([]any); len(to) != 1 || to[0] != "ann@example.com" {
		t.Fatalf("recipients = %v", call.params["to"])
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "Nothing was sent") {
		t.Fatalf("draft note = %v", out)
	}
	_, err := h.run(t, "mail_compose_message", map[string]any{"subject": "Hi", "send_immediately": true})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "mail_compose_message", map[string]any{"to": []string{"ann@example.com"}, "subject": "Hi\r\nBcc: x@example.com"})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "mail_compose_message", map[string]any{"to": []string{"ann@example.com"}, "attachment_paths": []string{"/etc/hosts"}})
	wantCode(t, err, tools.CodeAttachmentForbidden)
}

func TestShortcutsRunBoundsImageOutput(t *testing.T) {
	h := newHarness(t, nil)
	big := strings.Repeat("A", maxInlineImage*2)
	h.bridge.respond = func(string, map[string]any) (any, error) {
		return map[string]any{"shortcut": map[string]any{"id": "s"}, "output": map[string]any{"kind": "image", "mime_type": "image/png", "base64": big}}, nil
	}
	out := mustOKPair(t)(h.run(t, "shortcuts_run", map[string]any{"name": "Make chart"}))
	output := out["output"].(map[string]any)
	if output["kind"] != "unsupported" || output["base64"] != nil {
		t.Fatalf("oversized shortcut image was not bounded: kind=%v", output["kind"])
	}
	if call := h.bridge.last(t); !call.opts.NonIdempotent {
		t.Fatal("shortcuts_run must be non-idempotent")
	}
}

func TestShortcutsRunRejectsExplicitOutOfRangeTimeout(t *testing.T) {
	h := newHarness(t, nil)
	for _, timeout := range []int{0, -1, 301} {
		_, err := h.run(t, "shortcuts_run", map[string]any{"name": "Echo", "timeout_seconds": timeout})
		wantCode(t, err, tools.CodeInvalidInput)
	}
	if n := h.bridge.count(); n != 0 {
		t.Fatalf("an out-of-range timeout still ran the shortcut (%d native calls)", n)
	}
	mustOKPair(t)(h.run(t, "shortcuts_run", map[string]any{"name": "Echo"}))
	if got := h.bridge.last(t).params["timeout_seconds"]; got != float64(60) {
		t.Fatalf("omitted timeout_seconds should default to 60, got %v", got)
	}
}

func TestRevocationDuringCallWithholdsResult(t *testing.T) {
	h := newHarness(t, nil)
	h.bridge.respond = func(op string, _ map[string]any) (any, error) {
		if err := h.store.SetGrant(h.clientID, identity.Contacts, false); err != nil {
			return nil, err
		}
		return map[string]any{"items": []any{map[string]any{"name": "Fixture Person"}}}, nil
	}
	out, err := h.run(t, "contacts_search", map[string]any{"query": "Fixture"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if out != nil {
		t.Fatalf("result returned after revocation: %v", out)
	}
	h.bridge.respond = func(string, map[string]any) (any, error) {
		_ = h.store.SetGrant(h.clientID, identity.Mail, false)
		return map[string]any{"status": "draft_saved"}, nil
	}
	_, err = h.run(t, "mail_compose_message", map[string]any{"to": []string{"ann@example.com"}, "subject": "x"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if !strings.Contains(err.Message, "may already have been made") {
		t.Fatalf("write revocation message must disclose the commit boundary: %s", err.Message)
	}
}
