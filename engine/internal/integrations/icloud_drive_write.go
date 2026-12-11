package integrations

import (
	"context"
	"path/filepath"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// MaxUploadLinkBytes is the largest file an iCloud Drive upload link accepts.
const MaxUploadLinkBytes = 100_000_000

// MaxInlineWriteBytes bounds text and base64 content passed inside a tool call.
const MaxInlineWriteBytes = 1_000_000

// UploadTarget is where an upload link stores the file it receives.
type UploadTarget struct {
	ParentID   string
	Name       string
	OnConflict string
}

// UploadLinks issues single-use HTTP links that accept one file upload.
type UploadLinks interface {
	// IssueUploadLink returns a link for one PUT by principal on the listener
	// that received ctx.
	IssueUploadLink(ctx context.Context, principal identity.Principal, target UploadTarget) (url string, expires time.Time, err error)
}

// iCloudDriveWriteFolders returns the client's iCloud Drive folders when the
// client is allowed to change files in them.
func iCloudDriveWriteFolders(client identity.Client) ([]string, error) {
	if !client.ICloudDriveWrite {
		return nil, &tools.Error{Code: tools.CodeReadOnly, Message: "this client can read iCloud Drive but is not allowed to change files; turn on Allow changes for it in Footbridge Settings › Clients"}
	}
	return iCloudDriveFolders(client)
}

// CreateICloudDriveFileFromSource stores the file at sourcePath, which the
// engine wrote itself, as a new file in the client's iCloud Drive folders.
// The native bridge moves the source into place. The result is the new item's
// metadata as JSON.
func CreateICloudDriveFileFromSource(ctx context.Context, bridge native.Caller, client identity.Client, target UploadTarget, sourcePath string) (map[string]any, error) {
	folders, err := iCloudDriveWriteFolders(client)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(sourcePath) {
		return nil, &tools.Error{Code: tools.CodeInternal, Message: "upload source must be an absolute path"}
	}
	params := map[string]any{
		"allowed_roots": folders, "parent_id": target.ParentID, "name": target.Name,
		"source_path": sourcePath,
	}
	set(params, "on_conflict", target.OnConflict)
	var out map[string]any
	if err := bridge.Call(ctx, "icloud_drive.create_file", params, &out, native.WithTimeout(2*time.Minute), native.NonIdempotent()); err != nil {
		return nil, err
	}
	return out, nil
}

type iCloudDriveParentInput struct {
	ParentID   string `json:"parent_id" jsonschema:"item_id of the folder to create the item in."`
	Name       string `json:"name" jsonschema:"Name of the new item. No slashes, colons, control characters, or leading dot; at most 255 bytes."`
	OnConflict string `json:"on_conflict,omitempty" jsonschema:"What to do when the name is taken: fail (default) or keep_both, which numbers the new name like Finder (name 2). Existing items are never replaced."`
}

type iCloudDriveNewFileInput struct {
	ParentID   string `json:"parent_id" jsonschema:"item_id of the folder to save the file in."`
	Name       string `json:"name" jsonschema:"Name of the file. No slashes, colons, control characters, or leading dot; at most 255 bytes."`
	OnConflict string `json:"on_conflict,omitempty" jsonschema:"What to do when the name is taken: fail (default); keep_both, which numbers the new name like Finder (name 2); or replace, which moves the existing file to the Trash and saves the new file in its place. Folders and packages are never replaced."`
}

type iCloudDriveCreateFileInput struct {
	iCloudDriveNewFileInput
	Text string `json:"text" jsonschema:"UTF-8 text content of the new file, up to 1000000 bytes. May be empty."`
}

type iCloudDriveUploadFileInput struct {
	iCloudDriveNewFileInput
	ContentBase64 string `json:"content_base64" jsonschema:"Base64 content of the new file, up to 1000000 bytes decoded. Use icloud_drive_get_upload_link for larger files."`
}

type iCloudDriveRenameInput struct {
	ItemID     string `json:"item_id" jsonschema:"item_id of the file or folder to rename."`
	NewName    string `json:"new_name" jsonschema:"New name. No slashes, colons, control characters, or leading dot; at most 255 bytes."`
	OnConflict string `json:"on_conflict,omitempty" jsonschema:"What to do when the name is taken: fail (default) or keep_both. Existing items are never replaced."`
}

type iCloudDriveTransferInput struct {
	ItemID              string `json:"item_id" jsonschema:"item_id of the file or folder."`
	DestinationFolderID string `json:"destination_folder_id" jsonschema:"item_id of the folder to put it in."`
	NewName             string `json:"new_name,omitempty" jsonschema:"Optional name to use in the destination. Defaults to the current name."`
	OnConflict          string `json:"on_conflict,omitempty" jsonschema:"What to do when the name is taken: fail (default for move) or keep_both (default for copy). Existing items are never replaced."`
}

var iCloudDriveConflictEnums = map[string][]string{"on_conflict": {"fail", "keep_both"}}

// iCloudDriveFileConflictEnums adds replace for tools that save a new file.
var iCloudDriveFileConflictEnums = map[string][]string{"on_conflict": {"fail", "keep_both", "replace"}}

func iCloudDriveWriteTools(d *Deps) []*tools.Tool {
	write := native.WithTimeout(60 * time.Second)
	copying := native.WithTimeout(5 * time.Minute)
	// Native writes are never retried: an unknown outcome is reported instead.
	submit := func(ctx context.Context, op string, params map[string]any, opts ...native.Option) (object, error) {
		return d.call(ctx, op, params, append(opts, native.NonIdempotent())...)
	}
	parentParams := func(call tools.Call, parentID, name, onConflict string) (map[string]any, error) {
		id, err := tools.RequireText("parent_id", parentID, 4096)
		if err != nil {
			return nil, err
		}
		if err := tools.BoundText("name", name, 255); err != nil {
			return nil, err
		}
		if err := tools.BoundText("on_conflict", onConflict, 16); err != nil {
			return nil, err
		}
		folders, err := iCloudDriveWriteFolders(call.Client)
		if err != nil {
			return nil, err
		}
		params := map[string]any{"allowed_roots": folders, "parent_id": id, "name": name}
		set(params, "on_conflict", onConflict)
		return params, nil
	}
	transferParams := func(call tools.Call, in iCloudDriveTransferInput) (map[string]any, error) {
		item, err := tools.RequireText("item_id", in.ItemID, 4096)
		if err != nil {
			return nil, err
		}
		destination, err := tools.RequireText("destination_folder_id", in.DestinationFolderID, 4096)
		if err != nil {
			return nil, err
		}
		if err := tools.BoundText("new_name", in.NewName, 255); err != nil {
			return nil, err
		}
		if err := tools.BoundText("on_conflict", in.OnConflict, 16); err != nil {
			return nil, err
		}
		folders, err := iCloudDriveWriteFolders(call.Client)
		if err != nil {
			return nil, err
		}
		params := map[string]any{"allowed_roots": folders, "item_id": item, "destination_id": destination}
		set(params, "new_name", in.NewName)
		set(params, "on_conflict", in.OnConflict)
		return params, nil
	}

	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "icloud_drive_create_folder", Integration: identity.ICloudDrive, Title: "Create iCloud Drive folder",
			Description: "Create a folder inside an iCloud Drive folder selected for this client. Needs Allow changes. Never replaces an existing item.",
			Enums:       iCloudDriveConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveParentInput) (any, error) {
			params, err := parentParams(call, in.ParentID, in.Name, in.OnConflict)
			if err != nil {
				return nil, err
			}
			return submit(ctx, "icloud_drive.create_folder", params, write)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_create_file", Integration: identity.ICloudDrive, Title: "Create iCloud Drive text file",
			Description: "Create a UTF-8 text file (up to 1 MB) inside an iCloud Drive folder selected for this client. Needs Allow changes. With on_conflict replace, an existing file with the name is moved to the Trash and the new file takes its place; otherwise existing files are never changed.",
			Destructive: true,
			Enums:       iCloudDriveFileConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveCreateFileInput) (any, error) {
			if len(in.Text) > MaxInlineWriteBytes {
				return nil, tools.Invalid("text must not exceed %d bytes; use icloud_drive_get_upload_link for larger files", MaxInlineWriteBytes)
			}
			params, err := parentParams(call, in.ParentID, in.Name, in.OnConflict)
			if err != nil {
				return nil, err
			}
			params["text"] = in.Text
			return submit(ctx, "icloud_drive.create_file", params, write)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_upload_file", Integration: identity.ICloudDrive, Title: "Upload file to iCloud Drive",
			Description: "Create a file from base64 content (up to 1 MB decoded) inside an iCloud Drive folder selected for this client. Needs Allow changes. Use icloud_drive_get_upload_link for larger files. With on_conflict replace, an existing file with the name is moved to the Trash and the new file takes its place; otherwise existing files are never changed.",
			Destructive: true,
			Enums:       iCloudDriveFileConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveUploadFileInput) (any, error) {
			if in.ContentBase64 == "" {
				return nil, tools.Invalid("content_base64 is required")
			}
			if len(in.ContentBase64) > MaxInlineWriteBytes*4/3+8 {
				return nil, tools.Invalid("content_base64 must not exceed %d bytes decoded; use icloud_drive_get_upload_link for larger files", MaxInlineWriteBytes)
			}
			params, err := parentParams(call, in.ParentID, in.Name, in.OnConflict)
			if err != nil {
				return nil, err
			}
			params["base64"] = in.ContentBase64
			return submit(ctx, "icloud_drive.create_file", params, write, native.WithMaxResponse(1<<20))
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_get_upload_link", Integration: identity.ICloudDrive, Title: "Get iCloud Drive upload link",
			Description: "Create a private link that accepts one file up to 100 MB, saved with the given name in an iCloud Drive folder selected for this client. Needs Allow changes. Send the bytes in the body of a single HTTP PUT (with a Content-Length header) to the returned url within 10 minutes, through the same Footbridge address this request used. The link works once. With on_conflict replace, an existing file with the name is moved to the Trash when the upload arrives.",
			Destructive: true,
			Enums:       iCloudDriveFileConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveNewFileInput) (any, error) {
			params, err := parentParams(call, in.ParentID, in.Name, in.OnConflict)
			if err != nil {
				return nil, err
			}
			if d.UploadLinks == nil {
				return nil, &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "upload links are not available"}
			}
			// Refuse early when the destination is invalid or the name is taken.
			if _, err := submit(ctx, "icloud_drive.check_destination", params, write); err != nil {
				return nil, err
			}
			url, expires, err := d.UploadLinks.IssueUploadLink(ctx, call.Principal, UploadTarget{ParentID: in.ParentID, Name: in.Name, OnConflict: in.OnConflict})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"url": url, "method": "PUT", "expires_at": expires.UTC().Format(time.RFC3339), "single_use": true,
				"max_bytes": MaxUploadLinkBytes, "name": in.Name,
			}, nil
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_rename_item", Integration: identity.ICloudDrive, Title: "Rename iCloud Drive file or folder",
			Description: "Rename a file or folder inside the iCloud Drive folders selected for this client. Needs Allow changes. The selected folders themselves cannot be renamed, and items inside packages such as Pages or Numbers documents cannot be changed. Never replaces an existing item.",
			Enums:       iCloudDriveConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveRenameInput) (any, error) {
			item, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			if err := tools.BoundText("new_name", in.NewName, 255); err != nil {
				return nil, err
			}
			if err := tools.BoundText("on_conflict", in.OnConflict, 16); err != nil {
				return nil, err
			}
			folders, err := iCloudDriveWriteFolders(call.Client)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"allowed_roots": folders, "item_id": item, "new_name": in.NewName}
			set(params, "on_conflict", in.OnConflict)
			return submit(ctx, "icloud_drive.rename", params, write)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_move_item", Integration: identity.ICloudDrive, Title: "Move iCloud Drive file or folder",
			Description: "Move a file or folder into another folder inside the iCloud Drive folders selected for this client, optionally renaming it. Needs Allow changes. A folder cannot be moved into itself. Never replaces an existing item.",
			Enums:       iCloudDriveConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveTransferInput) (any, error) {
			params, err := transferParams(call, in)
			if err != nil {
				return nil, err
			}
			return submit(ctx, "icloud_drive.move", params, write)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_copy_item", Integration: identity.ICloudDrive, Title: "Copy iCloud Drive file or folder",
			Description: "Copy a file or folder (up to 2 GB and 5000 items) into a folder inside the iCloud Drive folders selected for this client, optionally renaming the copy. Needs Allow changes. Cloud-only files start downloading and the call must be repeated after they finish. If the name is taken the copy is numbered (name 2) unless on_conflict is fail. Never replaces an existing item.",
			Enums:       iCloudDriveConflictEnums,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveTransferInput) (any, error) {
			params, err := transferParams(call, in)
			if err != nil {
				return nil, err
			}
			return submit(ctx, "icloud_drive.copy", params, copying)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_trash_item", Integration: identity.ICloudDrive, Title: "Move iCloud Drive item to Trash",
			Description: "Move a file or folder, including everything in a folder, to the Trash. Needs Allow changes. It does not permanently erase anything: the item can be recovered from the Trash. The selected folders themselves and items inside packages cannot be trashed.",
			Destructive: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveItemInput) (any, error) {
			item, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			folders, err := iCloudDriveWriteFolders(call.Client)
			if err != nil {
				return nil, err
			}
			return submit(ctx, "icloud_drive.trash", map[string]any{"allowed_roots": folders, "item_id": item}, write)
		}),
	}
}
