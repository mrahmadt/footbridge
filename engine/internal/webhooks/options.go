package webhooks

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
)

const maxChatOptions = 200

// FilterOption is one selectable filter value offered by Settings.
type FilterOption struct {
	ID     string  `json:"id"`
	Name   *string `json:"name"`
	Detail string  `json:"detail,omitempty"`
}

// FilterOptions lists the values a subscription filter can select. Lists
// are read from the same sources detection reads, so a selected value is
// exactly what the filter compares.
type FilterOptions struct {
	Accounts  []FilterOption `json:"accounts"`
	Mailboxes []FilterOption `json:"mailboxes"`
	Chats     []FilterOption `json:"chats"`
}

func (s *Service) opFilterOptions(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Integration identity.Integration `json:"integration"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	if s.bridge == nil {
		return nil, &daemon.ControlError{Code: "source_unavailable", Message: "the native helper is not available"}
	}
	out := FilterOptions{Accounts: []FilterOption{}, Mailboxes: []FilterOption{}, Chats: []FilterOption{}}
	switch in.Integration {
	case identity.Mail:
		return s.mailOptions(ctx, out)
	case identity.Messages:
		return s.chatOptions(ctx, out)
	case identity.WhatsApp:
		return s.whatsappOptions(ctx, out)
	default:
		return nil, daemon.Invalid(unsupportedIntegration)
	}
}

func (s *Service) mailOptions(ctx context.Context, out FilterOptions) (any, error) {
	var page struct {
		Items []struct {
			AccountID string `json:"account_id"`
			Mailbox   string `json:"mailbox"`
		} `json:"items"`
		Accounts []struct {
			AccountID      string   `json:"account_id"`
			Name           string   `json:"name"`
			EmailAddresses []string `json:"email_addresses"`
		} `json:"accounts"`
	}
	if err := s.bridge.Call(ctx, "mail.index_mailboxes", map[string]any{"account_names": true}, &page, native.WithTimeout(40*time.Second)); err != nil {
		return nil, err
	}
	names := map[string]FilterOption{}
	for _, a := range page.Accounts {
		id := strings.ToUpper(strings.TrimSpace(a.AccountID))
		if id == "" {
			continue
		}
		option := FilterOption{ID: id}
		if name := strings.TrimSpace(a.Name); name != "" {
			option.Name = &name
		}
		option.Detail = strings.Join(a.EmailAddresses, ", ")
		names[id] = option
	}
	accounts := map[string]FilterOption{}
	type box struct {
		path     string
		accounts map[string]bool
	}
	boxes := map[string]*box{}
	for _, item := range page.Items {
		id := strings.ToUpper(strings.TrimSpace(item.AccountID))
		path := strings.TrimSpace(item.Mailbox)
		if id == "" || path == "" || excludedMailboxes[mailboxLeaf(path)] {
			continue
		}
		if _, ok := accounts[id]; !ok {
			option, known := names[id]
			if !known {
				option = FilterOption{ID: id}
			}
			accounts[id] = option
		}
		key := strings.ToLower(path)
		b := boxes[key]
		if b == nil {
			b = &box{path: path, accounts: map[string]bool{}}
			boxes[key] = b
		}
		b.accounts[id] = true
	}
	for _, option := range accounts {
		out.Accounts = append(out.Accounts, option)
	}
	sort.Slice(out.Accounts, func(i, j int) bool {
		return optionLabel(out.Accounts[i]) < optionLabel(out.Accounts[j])
	})
	for _, b := range boxes {
		var labels []string
		for id := range b.accounts {
			labels = append(labels, optionLabel(accounts[id]))
		}
		sort.Strings(labels)
		out.Mailboxes = append(out.Mailboxes, FilterOption{ID: b.path, Detail: strings.Join(labels, ", ")})
	}
	sort.Slice(out.Mailboxes, func(i, j int) bool {
		return strings.ToLower(out.Mailboxes[i].ID) < strings.ToLower(out.Mailboxes[j].ID)
	})
	return out, nil
}

func (s *Service) chatOptions(ctx context.Context, out FilterOptions) (any, error) {
	var page struct {
		Items []struct {
			ChatID       string  `json:"chat_id"`
			DisplayName  *string `json:"display_name"`
			Service      *string `json:"service"`
			IsGroup      bool    `json:"is_group"`
			Participants []struct {
				Handle string  `json:"handle"`
				Name   *string `json:"name"`
			} `json:"participants"`
		} `json:"items"`
	}
	params := map[string]any{"offset": 0, "limit": maxChatOptions, "resolve_contacts": true}
	if err := s.bridge.Call(ctx, "messages.search_chats", params, &page, native.WithTimeout(40*time.Second)); err != nil {
		return nil, err
	}
	for _, chat := range page.Items {
		if chat.ChatID == "" {
			continue
		}
		var people []string
		for _, p := range chat.Participants {
			if p.Name != nil && strings.TrimSpace(*p.Name) != "" {
				people = append(people, strings.TrimSpace(*p.Name))
			} else if p.Handle != "" {
				people = append(people, p.Handle)
			}
		}
		option := FilterOption{ID: chat.ChatID}
		name := ""
		if chat.DisplayName != nil {
			name = strings.TrimSpace(*chat.DisplayName)
		}
		if name == "" {
			name = strings.Join(people, ", ")
		}
		if name != "" {
			option.Name = &name
		}
		var detail []string
		if chat.IsGroup {
			detail = append(detail, "Group")
		}
		if chat.Service != nil && *chat.Service != "" {
			detail = append(detail, *chat.Service)
		}
		option.Detail = strings.Join(detail, " · ")
		out.Chats = append(out.Chats, option)
	}
	return out, nil
}

// whatsappOptions lists the chats whatsapp.since reads, most recent first.
func (s *Service) whatsappOptions(ctx context.Context, out FilterOptions) (any, error) {
	var page struct {
		Items []struct {
			ChatID   string  `json:"chat_id"`
			Name     *string `json:"name"`
			Kind     string  `json:"kind"`
			Phone    *string `json:"phone"`
			Archived bool    `json:"archived"`
		} `json:"items"`
	}
	params := map[string]any{"offset": 0, "limit": maxChatOptions}
	if err := s.bridge.Call(ctx, "whatsapp.search_chats", params, &page, native.WithTimeout(40*time.Second)); err != nil {
		return nil, err
	}
	for _, chat := range page.Items {
		if chat.ChatID == "" {
			continue
		}
		option := FilterOption{ID: chat.ChatID, Name: nonEmpty(chat.Name)}
		var detail []string
		if chat.Kind == "group" {
			detail = append(detail, "Group")
		} else if chat.Phone != nil && *chat.Phone != "" {
			detail = append(detail, *chat.Phone)
		}
		if chat.Archived {
			detail = append(detail, "Archived")
		}
		option.Detail = strings.Join(detail, " · ")
		out.Chats = append(out.Chats, option)
	}
	return out, nil
}

func optionLabel(option FilterOption) string {
	if option.Name != nil {
		return *option.Name
	}
	return option.ID
}
