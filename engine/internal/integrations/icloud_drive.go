package integrations

import (
	"context"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type iCloudDriveListInput struct {
	FolderID string `json:"folder_id,omitempty" jsonschema:"List the children of this folder item_id. Omit to list owner-approved folders."`
	Page
}

type iCloudDriveSearchInput struct {
	Query    string `json:"query" jsonschema:"Case-insensitive match against file and folder names."`
	FolderID string `json:"folder_id,omitempty" jsonschema:"Limit the recursive search to this folder item_id."`
	Page
}

type iCloudDriveItemInput struct {
	ItemID string `json:"item_id" jsonschema:"Opaque item_id returned by an iCloud Drive tool."`
}

type iCloudDriveReadInput struct {
	iCloudDriveItemInput
	MaxChars int `json:"max_chars,omitempty" jsonschema:"Maximum text characters to return (default 100000, max 500000)."`
}

type iCloudDriveDownloadInput struct {
	iCloudDriveItemInput
	MaxBytes int `json:"max_bytes,omitempty" jsonschema:"Maximum file size to return as base64 (default 524288, max 1000000)."`
}

func iCloudDriveTools(d *Deps) []*tools.Tool {
	quick := native.WithTimeout(30 * time.Second)
	slow := native.WithTimeout(90 * time.Second)
	roots := func() []string {
		if d.ICloudDriveFolders == nil {
			return []string{}
		}
		return d.ICloudDriveFolders()
	}
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "icloud_drive_list_items", Integration: identity.ICloudDrive, Title: "Browse iCloud Drive folders",
			Description: "List the owner-approved iCloud Drive folders or the direct children of a folder item_id. Local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in iCloudDriveListInput) (any, error) {
			if err := tools.BoundText("folder_id", in.FolderID, 4096); err != nil {
				return nil, err
			}
			params := map[string]any{"allowed_roots": roots()}
			set(params, "folder_id", in.FolderID)
			return d.list(ctx, "icloud_drive_list_items", "icloud_drive.list", params, in.Page, 50, 200, quick)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_search_files", Integration: identity.ICloudDrive, Title: "Search iCloud Drive filenames",
			Description: "Search file and folder names recursively within owner-approved iCloud Drive folders. Content is not searched; local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in iCloudDriveSearchInput) (any, error) {
			query, err := tools.RequireText("query", in.Query, 256)
			if err != nil {
				return nil, err
			}
			if err := tools.BoundText("folder_id", in.FolderID, 4096); err != nil {
				return nil, err
			}
			params := map[string]any{"query": query, "allowed_roots": roots()}
			set(params, "folder_id", in.FolderID)
			return d.list(ctx, "icloud_drive_search_files", "icloud_drive.search", params, in.Page, 50, 200, slow)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_get_metadata", Integration: identity.ICloudDrive, Title: "Get iCloud Drive item metadata",
			Description: "Get metadata for an item_id returned by an iCloud Drive tool. Local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in iCloudDriveItemInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.metadata", map[string]any{"item_id": id, "allowed_roots": roots()}, quick)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_read_file", Integration: identity.ICloudDrive, Title: "Read iCloud Drive text file",
			Description: "Read UTF-8 text or extracted PDF text for an item_id. Source files are limited to 8 MiB and output to 500000 characters. Cloud-only files start downloading and must be requested again after sync completes.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in iCloudDriveReadInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			maxChars, err := tools.Limit(in.MaxChars, 100_000, 500_000)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.read", map[string]any{
				"item_id": id, "allowed_roots": roots(), "max_chars": maxChars,
			}, slow, native.WithMaxResponse(2<<20))
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_download_file", Integration: identity.ICloudDrive, Title: "Download iCloud Drive file content",
			Description: "Return a small file as base64, up to 1 MB. Larger files are refused; cloud-only files start downloading and must be requested again after sync completes.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in iCloudDriveDownloadInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			maxBytes, err := tools.Limit(in.MaxBytes, 512<<10, 1_000_000)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.download", map[string]any{
				"item_id": id, "allowed_roots": roots(), "max_bytes": maxBytes,
			}, slow, native.WithMaxResponse(2<<20))
		}),
	}
}
