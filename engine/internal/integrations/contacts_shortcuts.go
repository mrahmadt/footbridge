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

type contactsSearchInput struct {
	Query string `json:"query" jsonschema:"Name, organization, email address, or phone number to match."`
	Page
}

type contactsListInput struct {
	GroupID string `json:"group_id,omitempty" jsonschema:"Optional group identifier to browse; omit for all contacts."`
	Page
}

type contactValue struct {
	Label string `json:"label,omitempty" jsonschema:"Optional label such as home, work, or other."`
	Value string `json:"value" jsonschema:"Email address, phone number, or URL value."`
}

type contactAddress struct {
	Label      string `json:"label,omitempty" jsonschema:"Optional label such as home, work, or other."`
	Street     string `json:"street,omitempty" jsonschema:"Street address."`
	City       string `json:"city,omitempty" jsonschema:"City."`
	State      string `json:"state,omitempty" jsonschema:"State or region."`
	PostalCode string `json:"postal_code,omitempty" jsonschema:"Postal or ZIP code."`
	Country    string `json:"country,omitempty" jsonschema:"Country."`
	ISOCountry string `json:"iso_country_code,omitempty" jsonschema:"ISO 3166-1 alpha-2 country code."`
}

type contactFields struct {
	GivenName       *string           `json:"given_name,omitempty" jsonschema:"Given name."`
	MiddleName      *string           `json:"middle_name,omitempty" jsonschema:"Middle name."`
	FamilyName      *string           `json:"family_name,omitempty" jsonschema:"Family name."`
	Nickname        *string           `json:"nickname,omitempty" jsonschema:"Nickname."`
	Organization    *string           `json:"organization,omitempty" jsonschema:"Organization name."`
	Department      *string           `json:"department,omitempty" jsonschema:"Department."`
	JobTitle        *string           `json:"job_title,omitempty" jsonschema:"Job title."`
	ContactType     *string           `json:"contact_type,omitempty" jsonschema:"person or organization."`
	Emails          *[]contactValue   `json:"emails,omitempty" jsonschema:"Replace all email addresses when supplied; an empty array clears them."`
	Phones          *[]contactValue   `json:"phones,omitempty" jsonschema:"Replace all phone numbers when supplied; an empty array clears them."`
	PostalAddresses *[]contactAddress `json:"postal_addresses,omitempty" jsonschema:"Replace all postal addresses when supplied; an empty array clears them."`
	URLs            *[]contactValue   `json:"urls,omitempty" jsonschema:"Replace all URLs when supplied; an empty array clears them."`
	Birthday        *string           `json:"birthday,omitempty" jsonschema:"Gregorian birthday as YYYY-MM-DD or yearless --MM-DD."`
}

type contactsCreateInput struct {
	contactFields
	GroupID        string `json:"group_id,omitempty" jsonschema:"Optional group identifier from contacts_get_all; the contact is created in that group's account."`
	AllowDuplicate bool   `json:"allow_duplicate,omitempty" jsonschema:"Explicitly allow a contact when exact name, email, or phone duplicates are found. Defaults to false."`
}

type contactsUpdateInput struct {
	ContactID string `json:"contact_id" jsonschema:"Stable contact identifier from contacts_search or contacts_get_all."`
	contactFields
	Clear []string `json:"clear,omitempty" jsonschema:"Explicitly clear fields; accepts given_name, middle_name, family_name, nickname, organization, department, job_title, emails, phones, postal_addresses, urls, birthday."`
}

var contactClearFields = []string{
	"given_name", "middle_name", "family_name", "nickname", "organization",
	"department", "job_title", "emails", "phones", "postal_addresses", "urls", "birthday",
}

func (f contactFields) params() (map[string]any, error) {
	params := map[string]any{}
	for name, value := range map[string]*string{
		"given_name": f.GivenName, "middle_name": f.MiddleName, "family_name": f.FamilyName,
		"nickname": f.Nickname, "organization": f.Organization, "department": f.Department,
		"job_title": f.JobTitle, "contact_type": f.ContactType, "birthday": f.Birthday,
	} {
		if value == nil {
			continue
		}
		if name == "contact_type" {
			if *value != "person" && *value != "organization" {
				return nil, tools.Invalid("contact_type must be person or organization")
			}
			params[name] = *value
			continue
		}
		max := 500
		if name == "birthday" {
			max = 10
			valid := false
			if len(*value) == 10 {
				_, err := time.Parse("2006-01-02", *value)
				valid = err == nil
			} else if len(*value) == 7 && strings.HasPrefix(*value, "--") {
				_, err := time.Parse("2006-01-02", "2000-"+(*value)[2:])
				valid = err == nil
			}
			if !valid {
				return nil, tools.Invalid("birthday must be YYYY-MM-DD or --MM-DD")
			}
		}
		if err := tools.BoundText(name, *value, max); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*value) == "" {
			return nil, tools.Invalid("%s must not be empty; use clear when updating", name)
		}
		params[name] = *value
	}
	if f.Emails != nil {
		if values, err := contactValueParams("emails", *f.Emails); err != nil {
			return nil, err
		} else {
			params["emails"] = values
		}
	}
	if f.Phones != nil {
		if values, err := contactValueParams("phones", *f.Phones); err != nil {
			return nil, err
		} else {
			params["phones"] = values
		}
	}
	if f.URLs != nil {
		if values, err := contactValueParams("urls", *f.URLs); err != nil {
			return nil, err
		} else {
			params["urls"] = values
		}
	}
	if f.PostalAddresses != nil {
		if len(*f.PostalAddresses) > 100 {
			return nil, tools.Invalid("postal_addresses accepts at most 100 entries")
		}
		values := make([]map[string]string, 0, len(*f.PostalAddresses))
		for i, address := range *f.PostalAddresses {
			if err := boundAll(map[string]string{
				"postal_addresses.label": address.Label, "postal_addresses.street": address.Street,
				"postal_addresses.city": address.City, "postal_addresses.state": address.State,
				"postal_addresses.postal_code": address.PostalCode, "postal_addresses.country": address.Country,
				"postal_addresses.iso_country_code": address.ISOCountry,
			}, 2000); err != nil {
				return nil, err
			}
			if address.Street == "" && address.City == "" && address.State == "" && address.PostalCode == "" && address.Country == "" {
				return nil, tools.Invalid("postal_addresses[%d] needs at least one address field", i)
			}
			values = append(values, map[string]string{
				"label": address.Label, "street": address.Street, "city": address.City,
				"state": address.State, "postal_code": address.PostalCode, "country": address.Country,
				"iso_country_code": address.ISOCountry,
			})
		}
		params["postal_addresses"] = values
	}
	return params, nil
}

func contactValueParams(field string, values []contactValue) ([]map[string]string, error) {
	if len(values) > 100 {
		return nil, tools.Invalid("%s accepts at most 100 entries", field)
	}
	out := make([]map[string]string, 0, len(values))
	for i, value := range values {
		if _, err := tools.RequireText(field+".value", value.Value, 2000); err != nil {
			return nil, tools.Invalid("%s[%d].value must be 1-2000 characters", field, i)
		}
		if err := tools.BoundText(field+".label", value.Label, 100); err != nil {
			return nil, err
		}
		out = append(out, map[string]string{"label": value.Label, "value": value.Value})
	}
	return out, nil
}

func contactsTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "contacts_search", Integration: identity.Contacts, Title: "Search contacts",
			Description: "Search Contacts by name, organization, email address, or phone number. Read-only.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in contactsSearchInput) (any, error) {
			query, err := tools.RequireText("query", in.Query, 200)
			if err != nil {
				return nil, err
			}
			return d.list(ctx, "contacts_search", "contacts.search", map[string]any{"query": query}, in.Page, 25, 100)
		}),
		tools.New(tools.Spec{
			Name: "contacts_get_all", Integration: identity.Contacts, Title: "Browse contacts",
			Description: "Browse contacts in name order, optionally within one group, one page at a time. Also returns available groups on the first page. Read-only.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in contactsListInput) (any, error) {
			if err := tools.BoundText("group_id", in.GroupID, 200); err != nil {
				return nil, err
			}
			params := map[string]any{}
			set(params, "group_id", in.GroupID)
			out, err := d.list(ctx, "contacts_get_all", "contacts.list", params, in.Page, 50, 200)
			if err != nil {
				return nil, err
			}
			if in.Cursor == "" {
				groups, err := d.call(ctx, "contacts.groups", map[string]any{})
				if err == nil {
					out["groups"] = groups["items"]
				}
			}
			return out, nil
		}),
		tools.New(tools.Spec{
			Name: "contacts_create", Integration: identity.Contacts, Title: "Create contact",
			Description: "Create a contact with optional phone, email, postal address, URL, birthday, and group membership. Exact duplicate candidates are returned without creating; set allow_duplicate=true only when a duplicate is intentional.",
			Enums:       map[string][]string{"contact_type": {"person", "organization"}},
		}, func(ctx context.Context, _ tools.Call, in contactsCreateInput) (any, error) {
			if err := tools.BoundText("group_id", in.GroupID, 500); err != nil {
				return nil, err
			}
			params, err := in.contactFields.params()
			if err != nil {
				return nil, err
			}
			hasContent := false
			for _, name := range []string{"given_name", "middle_name", "family_name", "organization", "emails", "phones"} {
				if value, ok := params[name]; ok {
					if list, ok := value.([]map[string]string); ok {
						hasContent = hasContent || len(list) > 0
					} else if text, ok := value.(string); ok {
						hasContent = hasContent || strings.TrimSpace(text) != ""
					}
				}
			}
			if !hasContent {
				return nil, tools.Invalid("a contact needs a name, organization, email, or phone")
			}
			set(params, "group_id", in.GroupID)
			params["allow_duplicate"] = in.AllowDuplicate
			return d.call(ctx, "contacts.create", params, native.WithTimeout(30*time.Second), native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "contacts_update", Integration: identity.Contacts, Title: "Update contact",
			Description: "Update only the supplied contact fields. Supplied email, phone, postal-address, or URL arrays replace that entire field; use clear to remove fields. Group membership is unchanged.",
			Enums: map[string][]string{
				"contact_type": {"person", "organization"},
				"clear":        contactClearFields,
			},
		}, func(ctx context.Context, _ tools.Call, in contactsUpdateInput) (any, error) {
			if _, err := tools.RequireText("contact_id", in.ContactID, 500); err != nil {
				return nil, err
			}
			params, err := in.contactFields.params()
			if err != nil {
				return nil, err
			}
			if err := checkClear(in.Clear, contactClearFields...); err != nil {
				return nil, err
			}
			for _, field := range in.Clear {
				if _, exists := params[field]; exists {
					return nil, tools.Invalid("%s cannot be supplied and cleared in the same request", field)
				}
			}
			if len(params) == 0 && len(in.Clear) == 0 {
				return nil, tools.Invalid("provide at least one contact field to update")
			}
			params["contact_id"] = in.ContactID
			set(params, "clear", in.Clear)
			return d.call(ctx, "contacts.update", params, native.WithTimeout(30*time.Second), native.NonIdempotent())
		}),
	}
}

type shortcutsListInput struct {
	Query  string `json:"query,omitempty" jsonschema:"Optional text to match against shortcut names."`
	Folder string `json:"folder,omitempty" jsonschema:"Optional exact folder name."`
	Page
}

type shortcutRef struct {
	ShortcutID string `json:"shortcut_id,omitempty" jsonschema:"Shortcut identifier from shortcuts_list (preferred)."`
	Name       string `json:"name,omitempty" jsonschema:"Exact shortcut name, used when shortcut_id is omitted. Duplicate names are reported as ambiguous."`
}

type shortcutsRunInput struct {
	shortcutRef
	InputText      string `json:"input_text,omitempty" jsonschema:"Optional text passed to the shortcut as input."`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty" jsonschema:"Maximum seconds to wait for the shortcut (1-300, default 60)."`
}

const shortcutsTrust = " Shortcuts can perform actions in any app, file, or network service the shortcut itself uses; Footbridge's per-app permissions do not restrict what a shortcut does."

func (r shortcutRef) params() (map[string]any, error) {
	if r.ShortcutID == "" && r.Name == "" {
		return nil, tools.Invalid("shortcut_id or name is required")
	}
	if err := boundAll(map[string]string{"shortcut_id": r.ShortcutID, "name": r.Name}, 500); err != nil {
		return nil, err
	}
	params := map[string]any{}
	set(params, "name", r.Name)
	set(params, "shortcut_id", r.ShortcutID)
	return params, nil
}

func shortcutsTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "shortcuts_list", Integration: identity.Shortcuts, Title: "List shortcuts",
			Description: "List the owner's shortcuts with identifiers and folders, optionally filtered by name or folder.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in shortcutsListInput) (any, error) {
			if err := boundAll(map[string]string{"query": in.Query, "folder": in.Folder}, 200); err != nil {
				return nil, err
			}
			params := map[string]any{}
			set(params, "query", in.Query)
			set(params, "folder", in.Folder)
			return d.list(ctx, "shortcuts_list", "shortcuts.list", params, in.Page, 50, 200, native.WithTimeout(45*time.Second))
		}),
		tools.New(tools.Spec{
			Name: "shortcuts_get", Integration: identity.Shortcuts, Title: "Get shortcut details",
			Description: "Get a shortcut's metadata: identifier, folder, whether it accepts input, and action count. Does not return the shortcut's actions.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in shortcutRef) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "shortcuts.get", params, native.WithTimeout(45*time.Second))
		}),
		tools.New(tools.Spec{
			Name: "shortcuts_run", Integration: identity.Shortcuts, Title: "Run a shortcut",
			Description: "Run a shortcut with optional text input and return its text or image output. A timed-out run may already have performed actions and is never retried automatically." + shortcutsTrust,
			Destructive: true, OpenWorld: true,
		}, func(ctx context.Context, _ tools.Call, in shortcutsRunInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			timeout := 60
			if in.TimeoutSeconds != nil {
				timeout = *in.TimeoutSeconds
			}
			if timeout < 1 || timeout > 300 {
				return nil, tools.Invalid("timeout_seconds must be between 1 and 300")
			}
			if len(in.InputText) > 1_000_000 {
				return nil, tools.Invalid("input_text must not exceed 1,000,000 bytes")
			}
			params["timeout_seconds"] = timeout
			set(params, "input_text", in.InputText)
			out, err := d.call(ctx, "shortcuts.run", params, native.NonIdempotent(), native.WithTimeout(time.Duration(timeout+30)*time.Second), native.WithMaxResponse(8<<20))
			if err != nil {
				return nil, err
			}
			var output object
			if json.Unmarshal(out["output"], &output) == nil && output != nil {
				out["output"] = mustJSON(boundInlineImage(output))
			}
			return out, nil
		}),
	}
}
