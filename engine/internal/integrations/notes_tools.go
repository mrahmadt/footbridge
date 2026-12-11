package integrations

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type notesFoldersInput struct {
	AccountID string `json:"account_id,omitempty" jsonschema:"Only list folders in this account."`
}

type notesSearchInput struct {
	Query                  string `json:"query,omitempty" jsonschema:"Text matched against note titles and bodies; omit to list recent notes."`
	AccountID              string `json:"account_id,omitempty" jsonschema:"Only search this account."`
	FolderID               string `json:"folder_id,omitempty" jsonschema:"Only search this folder."`
	IncludeRecentlyDeleted bool   `json:"include_recently_deleted,omitempty" jsonschema:"Include notes in Recently Deleted."`
	Page
}

type noteLookup struct {
	NoteID string `json:"note_id,omitempty" jsonschema:"Note identifier from notes_search_notes (preferred)."`
	Title  string `json:"title,omitempty" jsonschema:"Exact note title, used when note_id is omitted. Duplicate titles are reported as ambiguous."`
}

type notesReadInput struct {
	noteLookup
	Format   string `json:"format,omitempty" jsonschema:"text (default), markdown, or html (sanitized)."`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"Maximum characters of note content to return (default 100000, max 500000)."`
}

type notesWriteInput struct {
	NoteID           string `json:"note_id,omitempty" jsonschema:"Note to update; omit to create a new note."`
	Title            string `json:"title,omitempty" jsonschema:"Title placed on the first line. A matching leading paragraph or heading is reused."`
	Content          string `json:"content,omitempty" jsonschema:"Note body. When updating, replaces the whole body."`
	Format           string `json:"format,omitempty" jsonschema:"Format of content: markdown (default), html, or text."`
	FolderID         string `json:"folder_id,omitempty" jsonschema:"Folder for a new note, or folder to move an existing note to."`
	AccountID        string `json:"account_id,omitempty" jsonschema:"Account whose default folder receives a new note when folder_id is omitted."`
	ExpectedModified string `json:"expected_modified,omitempty" jsonschema:"modified value from notes_read_note; the update is refused if the note changed since."`
}

type noteRef struct {
	NoteID string `json:"note_id" jsonschema:"Note identifier."`
}

type notesRestoreInput struct {
	noteRef
	FolderID string `json:"folder_id,omitempty" jsonschema:"Destination folder; defaults to the account's default folder."`
}

type notesAttachmentInput struct {
	noteRef
	AttachmentID string `json:"attachment_id" jsonschema:"Attachment identifier from notes_read_note."`
}

const (
	maxNoteContent   = 2_000_000
	maxInlineImage   = 1_400_000
	maxAttachmentRaw = 10_000_000
)

func (r noteRef) params() (map[string]any, error) {
	id, err := tools.RequireText("note_id", r.NoteID, 500)
	if err != nil {
		return nil, err
	}
	return map[string]any{"note_id": id}, nil
}

func notesTools(d *Deps) []*tools.Tool {
	quick := native.WithTimeout(70 * time.Second)
	slow := native.WithTimeout(135 * time.Second)
	formats := map[string][]string{"format": {"text", "markdown", "html"}}
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "notes_list_accounts", Integration: identity.Notes, Title: "List Notes accounts",
			Description: "List Notes accounts (iCloud, On My Mac, and others) and their default folders.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, _ struct{}) (any, error) {
			return d.call(ctx, "notes.list_accounts", map[string]any{}, quick)
		}),
		tools.New(tools.Spec{
			Name: "notes_list_folders", Integration: identity.Notes, Title: "List Notes folders",
			Description: "List folders, including nested and Recently Deleted folders, optionally for one account.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in notesFoldersInput) (any, error) {
			if err := tools.BoundText("account_id", in.AccountID, 500); err != nil {
				return nil, err
			}
			params := map[string]any{}
			set(params, "account_id", in.AccountID)
			return d.call(ctx, "notes.list_folders", params, quick)
		}),
		tools.New(tools.Spec{
			Name: "notes_search_notes", Integration: identity.Notes, Title: "Search notes",
			Description: "Search notes by title and body text, newest first. Returns short snippets; locked notes show no snippet. Use notes_read_note for full content.",
			ReadOnly:    true, Idempotent: true, UIResource: uiNotes,
		}, func(ctx context.Context, _ tools.Call, in notesSearchInput) (any, error) {
			if err := tools.BoundText("query", in.Query, 256); err != nil {
				return nil, err
			}
			if err := boundAll(map[string]string{"account_id": in.AccountID, "folder_id": in.FolderID}, 500); err != nil {
				return nil, err
			}
			params := map[string]any{}
			set(params, "query", strings.TrimSpace(in.Query))
			set(params, "account_id", in.AccountID)
			set(params, "folder_id", in.FolderID)
			set(params, "include_recently_deleted", in.IncludeRecentlyDeleted)
			return d.list(ctx, "notes_search_notes", "notes.search", params, in.Page, 20, 50, slow)
		}),
		tools.New(tools.Spec{
			Name: "notes_read_note", Integration: identity.Notes, Title: "Read note",
			Description: "Read a note's content as plain text, Markdown, or sanitized HTML, with its attachment list. Locked notes are reported as locked; their content is never returned.",
			ReadOnly:    true, Idempotent: true, UIResource: uiNotes, Enums: formats,
		}, func(ctx context.Context, _ tools.Call, in notesReadInput) (any, error) {
			id, err := d.resolveNote(ctx, in.noteLookup, slow)
			if err != nil {
				return nil, err
			}
			maxChars, err := tools.Limit(in.MaxChars, 100_000, 500_000)
			if err != nil {
				return nil, err
			}
			out, err := d.call(ctx, "notes.read", map[string]any{"note_id": id}, quick)
			if err != nil {
				return nil, err
			}
			return shapeNote(out["note"], in.Format, maxChars)
		}),
		tools.New(tools.Spec{
			Name: "notes_write_note", Integration: identity.Notes, Title: "Create or update note",
			Description: "Create a note, or replace an existing note's body and optionally move it, from Markdown, HTML, or plain text. Content is sanitized; images and scripts are removed. Notes with attachments or locks cannot be rewritten.",
			UIResource:  uiNotes, Enums: map[string][]string{"format": {"markdown", "html", "text"}},
		}, func(ctx context.Context, _ tools.Call, in notesWriteInput) (any, error) {
			if err := boundAll(map[string]string{"note_id": in.NoteID, "folder_id": in.FolderID, "account_id": in.AccountID, "expected_modified": in.ExpectedModified}, 500); err != nil {
				return nil, err
			}
			if err := tools.BoundText("title", in.Title, 1000); err != nil {
				return nil, err
			}
			if len(in.Content) > maxNoteContent {
				return nil, tools.Invalid("content must be at most %d bytes", maxNoteContent)
			}
			if !utf8.ValidString(in.Content) {
				return nil, tools.Invalid("content must be valid UTF-8")
			}
			hasBody := in.Content != "" || in.Title != ""
			var body string
			if hasBody {
				converted, err := noteHTML(in.Content, in.Format, strings.TrimSpace(in.Title))
				if err != nil {
					return nil, tools.Invalid("content could not be converted")
				}
				body = converted
			}
			if in.NoteID == "" {
				if !hasBody {
					return nil, tools.Invalid("a new note needs a title or content")
				}
				if in.ExpectedModified != "" {
					return nil, tools.Invalid("expected_modified applies only when updating")
				}
				params := map[string]any{"html": body}
				set(params, "folder_id", in.FolderID)
				set(params, "account_id", in.AccountID)
				out, err := d.call(ctx, "notes.create", params, quick, native.NonIdempotent())
				if err != nil {
					return nil, err
				}
				out["created"] = json.RawMessage("true")
				return out, nil
			}
			if !hasBody && in.FolderID == "" {
				return nil, tools.Invalid("provide content, title, or folder_id to update a note")
			}
			if in.AccountID != "" {
				return nil, tools.Invalid("account_id applies only when creating; use folder_id to move a note")
			}
			params := map[string]any{"note_id": in.NoteID}
			if hasBody {
				params["html"] = body
			}
			set(params, "folder_id", in.FolderID)
			set(params, "expected_modified", in.ExpectedModified)
			out, err := d.call(ctx, "notes.update", params, quick, native.NonIdempotent())
			if err != nil {
				return nil, err
			}
			out["created"] = json.RawMessage("false")
			return out, nil
		}),
		tools.New(tools.Spec{
			Name: "notes_delete_note", Integration: identity.Notes, Title: "Delete note",
			Description: "Move a note to Recently Deleted, where Notes keeps it for about 30 days and notes_restore_note can recover it. Never deletes permanently.",
			Destructive: true,
		}, func(ctx context.Context, _ tools.Call, in noteRef) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "notes.delete", params, quick, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "notes_restore_note", Integration: identity.Notes, Title: "Restore note",
			Description: "Move a note out of Recently Deleted into a folder.",
		}, func(ctx context.Context, _ tools.Call, in notesRestoreInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			if err := tools.BoundText("folder_id", in.FolderID, 500); err != nil {
				return nil, err
			}
			set(params, "folder_id", in.FolderID)
			return d.call(ctx, "notes.restore", params, quick, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "notes_open_note", Integration: identity.Notes, Title: "Open note in Notes",
			Description: "Show a note in the Notes app on the Mac.",
			Idempotent:  true,
		}, func(ctx context.Context, _ tools.Call, in noteRef) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "notes.open", params, native.WithTimeout(30*time.Second))
		}),
		tools.New(tools.Spec{
			Name: "notes_get_attachment", Integration: identity.Notes, Title: "Get note attachment",
			Description: "Retrieve one note attachment: extracted text for text and PDF files, image data for images, or the link for URL attachments. Other types are reported as unsupported. Local file paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in notesAttachmentInput) (any, error) {
			params, err := in.params()
			if err != nil {
				return nil, err
			}
			attachment, err := tools.RequireText("attachment_id", in.AttachmentID, 500)
			if err != nil {
				return nil, err
			}
			params["attachment_id"] = attachment
			params["max_bytes"] = maxAttachmentRaw
			out, err := d.call(ctx, "notes.get_attachment", params, slow, native.WithMaxResponse(16<<20))
			if err != nil {
				return nil, err
			}
			return boundInlineImage(out), nil
		}),
	}
}

// resolveNote returns the note ID, looking it up by exact title if needed.
func (d *Deps) resolveNote(ctx context.Context, in noteLookup, opts ...native.Option) (string, error) {
	if in.NoteID != "" {
		return tools.RequireText("note_id", in.NoteID, 500)
	}
	title, err := tools.RequireText("title", in.Title, 256)
	if err != nil {
		return "", tools.Invalid("provide note_id or title")
	}
	out, err := d.call(ctx, "notes.search", map[string]any{"query": title, "offset": 0, "limit": 200}, opts...)
	if err != nil {
		return "", err
	}
	var items []struct {
		NoteID string `json:"note_id"`
		Title  string `json:"title"`
		Folder string `json:"folder"`
	}
	_ = json.Unmarshal(out["items"], &items)
	var matches []map[string]string
	for _, item := range items {
		if strings.EqualFold(strings.TrimSpace(item.Title), title) {
			matches = append(matches, map[string]string{"note_id": item.NoteID, "folder": item.Folder})
		}
	}
	switch len(matches) {
	case 0:
		return "", tools.NotFound("note")
	case 1:
		return matches[0]["note_id"], nil
	default:
		if len(matches) > 10 {
			matches = matches[:10]
		}
		return "", &tools.Error{Code: tools.CodeAmbiguous, Message: "several notes have this title; use note_id", Details: map[string]any{"candidates": matches}}
	}
}

// shapeNote replaces the raw note body with content in the requested format.
func shapeNote(raw json.RawMessage, format string, maxChars int) (object, error) {
	var note object
	if err := json.Unmarshal(raw, &note); err != nil || note == nil {
		return nil, &tools.Error{Code: tools.CodeUnsupportedSchema, Message: "Notes returned an unexpected note format"}
	}
	var bodyHTML, plain *string
	_ = json.Unmarshal(note["body_html"], &bodyHTML)
	_ = json.Unmarshal(note["plaintext"], &plain)
	delete(note, "body_html")
	delete(note, "plaintext")
	if format == "" {
		format = "text"
	}
	note["format"] = mustJSON(format)
	var locked bool
	_ = json.Unmarshal(note["password_protected"], &locked)
	if locked {
		note["content"] = json.RawMessage("null")
		note["content_unavailable"] = mustJSON("the note is locked")
		return object{"note": mustJSON(note)}, nil
	}
	if _, omitted := note["body_omitted"]; omitted && format != "text" {
		bodyHTML = nil
	}
	var content string
	var title string
	_ = json.Unmarshal(note["title"], &title)
	switch format {
	case "text":
		if plain != nil {
			content = *plain
		}
	case "markdown", "html":
		if bodyHTML != nil {
			var err error
			content, err = formatNoteBody(*bodyHTML, format, title, false)
			if err != nil {
				return nil, &tools.Error{Code: tools.CodeUnsupportedFormat, Message: "the note body could not be converted; request text"}
			}
		} else if format == "html" {
			note["content"] = json.RawMessage("null")
			note["content_unavailable"] = mustJSON("the note body is too large to return as HTML; request text")
			return object{"note": mustJSON(note)}, nil
		} else if plain != nil {
			content = *plain
			note["format"] = mustJSON("text")
		}
	}
	content, truncated := truncateRunes(content, maxChars)
	note["content"] = mustJSON(content)
	note["truncated"] = mustJSON(truncated)
	return object{"note": mustJSON(note)}, nil
}

func truncateRunes(s string, max int) (string, bool) {
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	count := 0
	for i := range s {
		if count == max {
			return s[:i], true
		}
		count++
	}
	return s, false
}

// boundInlineImage keeps image attachments within the tool-result size limit.
func boundInlineImage(out object) object {
	var kind string
	_ = json.Unmarshal(out["kind"], &kind)
	if kind != "image" {
		return out
	}
	if len(out["base64"]) > maxInlineImage*4/3+16 {
		delete(out, "base64")
		out["kind"] = mustJSON("unsupported")
		out["reason"] = mustJSON("images larger than 1.4 MB cannot be returned inline")
	}
	return out
}
