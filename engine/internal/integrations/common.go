// Package integrations defines the Apple-app tools exposed over MCP. Each tool
// validates its typed input, calls the bundled native bridge, and returns a
// bounded structured result. Authorization is enforced by tools.Executor
// before any handler runs.
package integrations

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// Deps are the collaborators shared by all integration tools.
type Deps struct {
	Bridge native.Caller
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
	// Location is used for dates without an explicit offset; defaults to time.Local.
	Location *time.Location
	// AttachmentFolders returns owner-approved folders from which outgoing
	// mail attachments may be read. Nil or empty means none are allowed.
	AttachmentFolders func() []string
	// ConfirmationKey signs confirmation tokens for destructive operations.
	ConfirmationKey []byte
	// DownloadLinks issues iCloud Drive download links; nil disables them.
	DownloadLinks DownloadLinks
	// UploadLinks issues iCloud Drive upload links; nil disables them.
	UploadLinks UploadLinks
	// ShareLinks issues public iCloud Drive share links; nil disables them.
	ShareLinks ShareLinks
	// CurrentLocation asks the Footbridge app for one location fix at the
	// given precision, because Location Services authorizes the app and not
	// its helper processes. Nil means no app is available.
	CurrentLocation func(ctx context.Context, precision identity.LocationPrecision) (map[string]json.RawMessage, error)
	// WhatsAppSend paces WhatsApp sends; Register creates one when nil.
	WhatsAppSend *WhatsAppSend
	// WhatsAppVoice transcribes voice messages; Register creates one when nil.
	WhatsAppVoice *WhatsAppVoice
}

// Register adds every integration tool to registry.
func Register(registry *tools.Registry, deps Deps) {
	d := &deps
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Location == nil {
		d.Location = time.Local
	}
	if d.WhatsAppSend == nil {
		d.WhatsAppSend = NewWhatsAppSend(d.Bridge, d.Now)
	}
	if d.WhatsAppVoice == nil {
		d.WhatsAppVoice = NewWhatsAppVoice(d.Bridge, nil)
	}
	registry.Register(contactsTools(d)...)
	registry.Register(calendarTools(d)...)
	registry.Register(remindersTools(d)...)
	registry.Register(notesTools(d)...)
	registry.Register(shortcutsTools(d)...)
	registry.Register(mailTools(d)...)
	registry.Register(messagesTools(d)...)
	registry.Register(whatsappTools(d)...)
	registry.Register(iCloudDriveTools(d)...)
	registry.Register(mapsTools(d)...)
	registry.Register(locationTools(d)...)
	registry.Register(weatherTools(d)...)
}

// Page is embedded in list inputs.
type Page struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of results to return."`
	Cursor string `json:"cursor,omitempty" jsonschema:"Opaque next_cursor value from a previous call with the same filters."`
}

// object is a bridge result whose fields are passed through to clients.
type object = map[string]json.RawMessage

func (d *Deps) call(ctx context.Context, op string, params map[string]any, opts ...native.Option) (object, error) {
	var out object
	if err := d.Bridge.Call(ctx, op, params, &out, opts...); err != nil {
		return nil, err
	}
	if out == nil {
		out = object{}
	}
	return out, nil
}

// list calls a paged bridge op and replaces has_more with a scoped cursor.
func (d *Deps) list(ctx context.Context, tool, op string, params map[string]any, page Page, def, max int, opts ...native.Option) (object, error) {
	limit, err := tools.Limit(page.Limit, def, max)
	if err != nil {
		return nil, err
	}
	scope := tools.ScopeOf(tool, params)
	offset, err := tools.DecodeCursor(page.Cursor, scope)
	if err != nil {
		return nil, err
	}
	params["offset"] = offset
	params["limit"] = limit
	out, err := d.call(ctx, op, params, opts...)
	if err != nil {
		return nil, err
	}
	var more bool
	if raw, ok := out["has_more"]; ok {
		_ = json.Unmarshal(raw, &more)
		delete(out, "has_more")
	}
	if _, ok := out["items"]; !ok {
		out["items"] = json.RawMessage("[]")
	}
	if more {
		out["next_cursor"] = mustJSON(tools.EncodeCursor(offset+limit, scope))
	}
	return out, nil
}

func mustJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

// set stores value under key when it is not the zero value.
func set(params map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v != "" {
			params[key] = v
		}
	case []string:
		if len(v) > 0 {
			params[key] = v
		}
	case *bool:
		if v != nil {
			params[key] = *v
		}
	case *int:
		if v != nil {
			params[key] = *v
		}
	case int:
		if v != 0 {
			params[key] = v
		}
	case bool:
		if v {
			params[key] = v
		}
	default:
		if value != nil {
			params[key] = value
		}
	}
}

// instant normalizes an optional timestamp or date to RFC 3339.
func (d *Deps) instant(field, value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	t, err := tools.ParseTime(field, value, d.Location)
	if err != nil {
		return "", err
	}
	return t.Format(time.RFC3339), nil
}

// dateOrInstant keeps YYYY-MM-DD dates (floating, no time) and normalizes timestamps.
func (d *Deps) dateOrInstant(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if len(value) == 10 {
		if _, err := time.Parse("2006-01-02", value); err == nil {
			return value, nil
		}
	}
	return d.instant(field, value)
}

// dateOnly validates a YYYY-MM-DD date.
func dateOnly(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if _, err := time.Parse("2006-01-02", value); err != nil {
		return "", tools.Invalid("%s must be a YYYY-MM-DD date for all-day events", field)
	}
	return value, nil
}

func checkClear(values []string, allowed ...string) error {
	permitted := map[string]bool{}
	for _, value := range allowed {
		permitted[value] = true
	}
	for _, value := range values {
		if !permitted[value] {
			return tools.Invalid("clear may contain only %s", strings.Join(allowed, ", "))
		}
	}
	return nil
}

func boundAll(fields map[string]string, max int) error {
	for name, value := range fields {
		if err := tools.BoundText(name, value, max); err != nil {
			return err
		}
	}
	return nil
}
