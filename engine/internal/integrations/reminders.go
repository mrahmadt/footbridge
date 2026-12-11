package integrations

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type reminderLocation struct {
	Title        string   `json:"title" jsonschema:"Place name shown with the reminder."`
	Latitude     float64  `json:"latitude" jsonschema:"Latitude in degrees."`
	Longitude    float64  `json:"longitude" jsonschema:"Longitude in degrees."`
	RadiusMeters *float64 `json:"radius_meters,omitempty" jsonschema:"Geofence radius in meters (10-100000, default 100)."`
	Proximity    string   `json:"proximity,omitempty" jsonschema:"arriving (default) or leaving."`
}

type reminderFields struct {
	ListID     string            `json:"list_id,omitempty" jsonschema:"List identifier; moves the reminder when updating."`
	Notes      string            `json:"notes,omitempty" jsonschema:"Reminder notes."`
	Due        string            `json:"due,omitempty" jsonschema:"Due date (YYYY-MM-DD) or date and time."`
	Start      string            `json:"start,omitempty" jsonschema:"Start date (YYYY-MM-DD) or date and time."`
	Priority   string            `json:"priority,omitempty" jsonschema:"none, low, medium, or high."`
	URL        string            `json:"url,omitempty" jsonschema:"Link attached to the reminder."`
	RemindAt   string            `json:"remind_at,omitempty" jsonschema:"Time to show an alert (replaces an existing timed alert)."`
	Location   *reminderLocation `json:"location,omitempty" jsonschema:"Location-based alert (replaces an existing one)."`
	Recurrence *Recurrence       `json:"recurrence,omitempty" jsonschema:"Repeat rule; requires a due date."`
}

func (d *Deps) reminderParams(params map[string]any, f reminderFields) error {
	if err := boundAll(map[string]string{"list_id": f.ListID, "url": f.URL}, 2000); err != nil {
		return err
	}
	if err := tools.BoundText("notes", f.Notes, 100000); err != nil {
		return err
	}
	set(params, "list_id", f.ListID)
	set(params, "notes", f.Notes)
	set(params, "priority", f.Priority)
	set(params, "url", f.URL)
	for field, value := range map[string]string{"due": f.Due, "start": f.Start} {
		normalized, err := d.dateOrInstant(field, value)
		if err != nil {
			return err
		}
		set(params, field, normalized)
	}
	remind, err := d.instant("remind_at", f.RemindAt)
	if err != nil {
		return err
	}
	set(params, "remind_at", remind)
	if l := f.Location; l != nil {
		if _, err := tools.RequireText("location.title", l.Title, 500); err != nil {
			return err
		}
		if l.Latitude < -90 || l.Latitude > 90 || l.Longitude < -180 || l.Longitude > 180 {
			return tools.Invalid("location latitude or longitude is out of range")
		}
		loc := map[string]any{"title": l.Title, "latitude": l.Latitude, "longitude": l.Longitude}
		if l.RadiusMeters != nil {
			if *l.RadiusMeters < 10 || *l.RadiusMeters > 100000 {
				return tools.Invalid("location.radius_meters must be between 10 and 100000")
			}
			loc["radius_meters"] = *l.RadiusMeters
		}
		switch l.Proximity {
		case "", "arriving", "leaving":
			set(loc, "proximity", l.Proximity)
		default:
			return tools.Invalid("location.proximity must be arriving or leaving")
		}
		params["location"] = loc
	}
	rule, err := d.recurrence(f.Recurrence)
	if err != nil {
		return err
	}
	set(params, "recurrence", rule)
	return nil
}

type listRef struct {
	ListID string `json:"list_id" jsonschema:"Reminder list identifier from reminders_list_lists."`
}

type createListInput struct {
	Title     string `json:"title" jsonschema:"List name."`
	AccountID string `json:"account_id,omitempty" jsonschema:"Account identifier; defaults to the default reminders account."`
	Color     string `json:"color,omitempty" jsonschema:"Color as #RRGGBB."`
}

type updateListInput struct {
	listRef
	Title string `json:"title,omitempty" jsonschema:"New list name."`
	Color string `json:"color,omitempty" jsonschema:"New color as #RRGGBB."`
}

type deleteListInput struct {
	listRef
	ConfirmationToken string `json:"confirmation_token,omitempty" jsonschema:"Token returned by a previous call after reviewing what will be deleted."`
}

type searchRemindersInput struct {
	Query           string   `json:"query,omitempty" jsonschema:"Text matched against title and notes."`
	ListIDs         []string `json:"list_ids,omitempty" jsonschema:"Lists to search; omit for all lists."`
	Status          string   `json:"status,omitempty" jsonschema:"incomplete (default), completed, or all."`
	DueAfter        string   `json:"due_after,omitempty" jsonschema:"Only reminders due at or after this time."`
	DueBefore       string   `json:"due_before,omitempty" jsonschema:"Only reminders due before this time."`
	CompletedAfter  string   `json:"completed_after,omitempty" jsonschema:"With status completed: completed at or after this time."`
	CompletedBefore string   `json:"completed_before,omitempty" jsonschema:"With status completed: completed before this time."`
	Page
}

type reminderRef struct {
	ReminderID string `json:"reminder_id" jsonschema:"Reminder identifier from reminders_search_reminders."`
}

type createReminderInput struct {
	Title string `json:"title" jsonschema:"Reminder title."`
	reminderFields
}

type updateReminderInput struct {
	reminderRef
	Title     string `json:"title,omitempty" jsonschema:"New title."`
	Completed *bool  `json:"completed,omitempty" jsonschema:"Mark complete (true) or incomplete (false)."`
	reminderFields
	Clear []string `json:"clear,omitempty" jsonschema:"Fields to remove: notes, due, start, url, recurrence, location, alarms."`
}

type completeReminderInput struct {
	reminderRef
	Completed *bool `json:"completed,omitempty" jsonschema:"true (default) to complete, false to mark incomplete again."`
}

var reminderClear = []string{"notes", "due", "start", "url", "recurrence", "location", "alarms"}

func (r reminderRef) params() (map[string]any, error) {
	id, err := tools.RequireText("reminder_id", r.ReminderID, 500)
	if err != nil {
		return nil, err
	}
	return map[string]any{"reminder_id": id}, nil
}

func (r listRef) params() (map[string]any, error) {
	id, err := tools.RequireText("list_id", r.ListID, 500)
	if err != nil {
		return nil, err
	}
	return map[string]any{"list_id": id}, nil
}

func remindersTools(d *Deps) []*tools.Tool {
	ek := native.WithTimeout(45 * time.Second)
	key := d.ConfirmationKey
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			panic(err)
		}
	}
	priority := map[string][]string{"priority": {"none", "low", "medium", "high"}}
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "reminders_list_lists", Integration: identity.Reminders, Title: "List reminder lists",
			Description: "List reminder lists with their account, color, and whether they can be changed.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, _ struct{}) (any, error) {
			return d.call(ctx, "reminders.list_lists", map[string]any{}, ek)
		}),
		tools.New(tools.Spec{
			Name: "reminders_create_list", Integration: identity.Reminders, Title: "Create reminder list",
			Description: "Create a reminder list in the default account or a chosen account.",
		}, func(ctx context.Context, _ tools.Call, in createListInput) (any, error) {
			title, err := tools.RequireText("title", in.Title, 500)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"title": title}
			set(params, "account_id", in.AccountID)
			set(params, "color", in.Color)
			return d.call(ctx, "reminders.create_list", params, ek, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "reminders_update_list", Integration: identity.Reminders, Title: "Rename or recolor list",
			Description: "Change a reminder list's name or color.",
			Idempotent:  true,
		}, func(ctx context.Context, _ tools.Call, in updateListInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			if in.Title == "" && in.Color == "" {
				return nil, tools.Invalid("title or color is required")
			}
			if err := tools.BoundText("title", in.Title, 500); err != nil {
				return nil, err
			}
			set(params, "title", in.Title)
			set(params, "color", in.Color)
			return d.call(ctx, "reminders.update_list", params, ek)
		}),
		tools.New(tools.Spec{
			Name: "reminders_delete_list", Integration: identity.Reminders, Title: "Delete reminder list",
			Description: "Permanently delete a reminder list and every reminder in it. Call first without confirmation_token to see how many reminders would be deleted; then repeat with the returned token to delete. The token expires after 10 minutes and is rejected if the list changes.",
			Destructive: true,
		}, func(ctx context.Context, call tools.Call, in deleteListInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			if in.ConfirmationToken != "" {
				fingerprint, err := verifyConfirmation(key, in.ConfirmationToken, "reminders_delete_list", call.Principal.ClientID, in.ListID, d.Now())
				if err != nil {
					return nil, err
				}
				params["expected_fingerprint"] = fingerprint
				return d.call(ctx, "reminders.delete_list", params, ek, native.NonIdempotent())
			}
			var snap struct {
				List            json.RawMessage `json:"list"`
				ReminderCount   int             `json:"reminder_count"`
				IncompleteCount int             `json:"incomplete_count"`
				Fingerprint     string          `json:"fingerprint"`
			}
			if err := d.Bridge.Call(ctx, "reminders.list_snapshot", params, &snap, ek); err != nil {
				return nil, err
			}
			expires := d.Now().Add(10 * time.Minute)
			return map[string]any{
				"deleted":               false,
				"confirmation_required": true,
				"list":                  snap.List,
				"reminder_count":        snap.ReminderCount,
				"incomplete_count":      snap.IncompleteCount,
				"consequence":           fmt.Sprintf("Deleting this list permanently deletes it and %d reminder(s), %d of them incomplete. Footbridge cannot undo this.", snap.ReminderCount, snap.IncompleteCount),
				"confirmation_token":    signConfirmation(key, "reminders_delete_list", call.Principal.ClientID, in.ListID, snap.Fingerprint, expires),
				"expires_at":            expires.UTC().Format(time.RFC3339),
			}, nil
		}),
		tools.New(tools.Spec{
			Name: "reminders_search_reminders", Integration: identity.Reminders, Title: "Search reminders",
			Description: "Find reminders by text, list, completion status, and due or completion dates. Results are ordered by due date.",
			ReadOnly:    true, Idempotent: true, UIResource: uiReminders,
			Enums: map[string][]string{"status": {"incomplete", "completed", "all"}},
		}, func(ctx context.Context, _ tools.Call, in searchRemindersInput) (any, error) {
			if err := tools.BoundText("query", in.Query, 200); err != nil {
				return nil, err
			}
			if (in.CompletedAfter != "" || in.CompletedBefore != "") && in.Status != "completed" {
				return nil, tools.Invalid("completed_after and completed_before require status completed")
			}
			params := map[string]any{}
			set(params, "query", in.Query)
			set(params, "list_ids", in.ListIDs)
			set(params, "status", in.Status)
			for field, value := range map[string]string{"due_after": in.DueAfter, "due_before": in.DueBefore, "completed_after": in.CompletedAfter, "completed_before": in.CompletedBefore} {
				normalized, err := d.instant(field, value)
				if err != nil {
					return nil, err
				}
				set(params, field, normalized)
			}
			return d.list(ctx, "reminders_search_reminders", "reminders.search", params, in.Page, 50, 200, ek)
		}),
		tools.New(tools.Spec{
			Name: "reminders_create_reminder", Integration: identity.Reminders, Title: "Create reminder",
			Description: "Create a reminder with optional notes, due and start dates, priority, URL, timed or location alert, and repeat rule. Uses the default list unless list_id is given.",
			UIResource:  uiReminders, Enums: priority,
		}, func(ctx context.Context, _ tools.Call, in createReminderInput) (any, error) {
			title, err := tools.RequireText("title", in.Title, 1000)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"title": title}
			if err := d.reminderParams(params, in.reminderFields); err != nil {
				return nil, err
			}
			return d.call(ctx, "reminders.create", params, ek, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "reminders_update_reminder", Integration: identity.Reminders, Title: "Update reminder",
			Description: "Change a reminder's details, move it to another list, or clear fields.",
			UIResource:  uiReminders, Enums: mergeEnums(priority, map[string][]string{"clear": reminderClear}),
		}, func(ctx context.Context, _ tools.Call, in updateReminderInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			if in.Title != "" {
				if _, err := tools.RequireText("title", in.Title, 1000); err != nil {
					return nil, err
				}
			}
			if err := checkClear(in.Clear, reminderClear...); err != nil {
				return nil, err
			}
			set(params, "title", in.Title)
			set(params, "completed", in.Completed)
			if err := d.reminderParams(params, in.reminderFields); err != nil {
				return nil, err
			}
			set(params, "clear", in.Clear)
			return d.call(ctx, "reminders.update", params, ek)
		}),
		tools.New(tools.Spec{
			Name: "reminders_delete_reminder", Integration: identity.Reminders, Title: "Delete reminder",
			Description: "Permanently delete one reminder.",
			Destructive: true,
		}, func(ctx context.Context, _ tools.Call, in reminderRef) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "reminders.delete", params, ek, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "reminders_complete_reminder", Integration: identity.Reminders, Title: "Complete reminder",
			Description: "Mark a reminder complete, or incomplete again with completed=false.",
			Idempotent:  true, UIResource: uiReminders,
		}, func(ctx context.Context, _ tools.Call, in completeReminderInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			params["completed"] = in.Completed == nil || *in.Completed
			return d.call(ctx, "reminders.complete", params, ek)
		}),
		tools.New(tools.Spec{
			Name: "reminders_open_reminder", Integration: identity.Reminders, Title: "Open reminder",
			Description: "Show a reminder in the Reminders app on the Mac.",
			Idempotent:  true,
		}, func(ctx context.Context, _ tools.Call, in reminderRef) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "reminders.open", params, ek)
		}),
	}
}

func mergeEnums(maps ...map[string][]string) map[string][]string {
	out := map[string][]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

type confirmation struct {
	Action      string `json:"a"`
	Client      string `json:"c"`
	Target      string `json:"t"`
	Fingerprint string `json:"f"`
	Expires     int64  `json:"e"`
}

func signConfirmation(key []byte, action, client, target, fingerprint string, expires time.Time) string {
	payload, _ := json.Marshal(confirmation{action, client, target, fingerprint, expires.Unix()})
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyConfirmation checks a token issued to the same client for the same
// action and target, and returns the bound fingerprint.
func verifyConfirmation(key []byte, token, action, client, target string, now time.Time) (string, error) {
	invalid := &tools.Error{Code: tools.CodeConfirmation, Message: "confirmation_token is invalid or expired; call again without it to review the deletion"}
	payloadPart, macPart, ok := strings.Cut(token, ".")
	if !ok {
		return "", invalid
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(payloadPart)
	sum, err2 := base64.RawURLEncoding.DecodeString(macPart)
	if err1 != nil || err2 != nil {
		return "", invalid
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	if !hmac.Equal(sum, mac.Sum(nil)) {
		return "", invalid
	}
	var c confirmation
	if err := json.Unmarshal(payload, &c); err != nil {
		return "", invalid
	}
	if c.Action != action || c.Client != client || c.Target != target || now.Unix() > c.Expires {
		return "", invalid
	}
	return c.Fingerprint, nil
}
