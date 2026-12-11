package integrations

import (
	"context"
	"path/filepath"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type iCloudDriveListInput struct {
	FolderID string `json:"folder_id,omitempty" jsonschema:"List the children of this folder item_id. Omit to list the folders selected for this client."`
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

// MaxDownloadLinkBytes is the largest file an iCloud Drive download link serves.
const MaxDownloadLinkBytes = 100_000_000

// DownloadLinks issues single-use HTTP links for files too large to return inline.
type DownloadLinks interface {
	// IssueDownloadLink returns a link for one GET of itemID by principal on
	// the listener that received ctx.
	IssueDownloadLink(ctx context.Context, principal identity.Principal, itemID, name string) (url string, expires time.Time, err error)
}

// ICloudDriveFile is a file resolved for an engine-served download. Path is
// local and must never be returned to clients.
type ICloudDriveFile struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size_bytes"`
	MIMEType string `json:"mime_type"`
}

// ResolveICloudDriveFile checks that client may read itemID through its
// selected folders and returns the file. A cloud-only file starts downloading
// and yields content_unavailable.
func ResolveICloudDriveFile(ctx context.Context, bridge native.Caller, client identity.Client, itemID string) (ICloudDriveFile, error) {
	return ResolveICloudDriveFileUpTo(ctx, bridge, client, itemID, MaxDownloadLinkBytes)
}

// ResolveICloudDriveFileUpTo is ResolveICloudDriveFile with a caller-chosen
// size limit, for links that allow larger files than a download link.
func ResolveICloudDriveFileUpTo(ctx context.Context, bridge native.Caller, client identity.Client, itemID string, maxBytes int64) (ICloudDriveFile, error) {
	var file ICloudDriveFile
	folders, err := iCloudDriveFolders(client)
	if err != nil {
		return file, err
	}
	err = bridge.Call(ctx, "icloud_drive.resolve", map[string]any{
		"item_id": itemID, "allowed_roots": folders, "max_bytes": maxBytes,
	}, &file, native.WithTimeout(90*time.Second))
	if err != nil {
		return ICloudDriveFile{}, err
	}
	if !filepath.IsAbs(file.Path) || filepath.Clean(file.Path) != file.Path || file.Name == "" ||
		file.Size < 0 || file.Size > maxBytes {
		return ICloudDriveFile{}, &tools.Error{Code: tools.CodeInternal, Message: "iCloud Drive returned an invalid file description"}
	}
	if file.MIMEType == "" {
		file.MIMEType = "application/octet-stream"
	}
	return file, nil
}

func iCloudDriveFolders(client identity.Client) ([]string, error) {
	if len(client.ICloudDriveFolders) == 0 {
		return nil, &tools.Error{Code: tools.CodeSourceUnavailable, Message: "no iCloud Drive folders are selected for this client; choose folders in Footbridge Settings › Clients"}
	}
	return append([]string(nil), client.ICloudDriveFolders...), nil
}

type iCloudDriveDownloadInput struct {
	iCloudDriveItemInput
	MaxBytes int `json:"max_bytes,omitempty" jsonschema:"Maximum file size to return as base64 (default 524288, max 1000000)."`
}

func iCloudDriveTools(d *Deps) []*tools.Tool {
	read := append(iCloudDriveReadTools(d), iCloudDriveWriteTools(d)...)
	return append(read, iCloudDriveShareTools(d)...)
}

func iCloudDriveReadTools(d *Deps) []*tools.Tool {
	quick := native.WithTimeout(30 * time.Second)
	slow := native.WithTimeout(90 * time.Second)
	roots := func(call tools.Call) ([]string, error) { return iCloudDriveFolders(call.Client) }
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "icloud_drive_list_items", Integration: identity.ICloudDrive, Title: "Browse iCloud Drive folders",
			Description: "List the iCloud Drive folders selected for this client, or the direct children of a folder item_id. Local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveListInput) (any, error) {
			if err := tools.BoundText("folder_id", in.FolderID, 4096); err != nil {
				return nil, err
			}
			allowed, err := roots(call)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"allowed_roots": allowed}
			set(params, "folder_id", in.FolderID)
			return d.list(ctx, "icloud_drive_list_items", "icloud_drive.list", params, in.Page, 50, 200, quick)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_search_files", Integration: identity.ICloudDrive, Title: "Search iCloud Drive filenames",
			Description: "Search file and folder names recursively within the iCloud Drive folders selected for this client. Content is not searched; local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveSearchInput) (any, error) {
			query, err := tools.RequireText("query", in.Query, 256)
			if err != nil {
				return nil, err
			}
			if err := tools.BoundText("folder_id", in.FolderID, 4096); err != nil {
				return nil, err
			}
			allowed, err := roots(call)
			if err != nil {
				return nil, err
			}
			params := map[string]any{"query": query, "allowed_roots": allowed}
			set(params, "folder_id", in.FolderID)
			return d.list(ctx, "icloud_drive_search_files", "icloud_drive.search", params, in.Page, 50, 200, slow)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_get_metadata", Integration: identity.ICloudDrive, Title: "Get iCloud Drive item metadata",
			Description: "Get metadata for an item_id returned by an iCloud Drive tool. Local paths are never returned.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveItemInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			allowed, err := roots(call)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.metadata", map[string]any{"item_id": id, "allowed_roots": allowed}, quick)
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_read_file", Integration: identity.ICloudDrive, Title: "Read iCloud Drive text file",
			Description: "Read UTF-8 text or extracted PDF text for an item_id. Source files are limited to 8 MiB and output to 500000 characters. Cloud-only files start downloading and must be requested again after sync completes.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveReadInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			maxChars, err := tools.Limit(in.MaxChars, 100_000, 500_000)
			if err != nil {
				return nil, err
			}
			allowed, err := roots(call)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.read", map[string]any{
				"item_id": id, "allowed_roots": allowed, "max_chars": maxChars,
			}, slow, native.WithMaxResponse(2<<20))
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_download_file", Integration: identity.ICloudDrive, Title: "Download iCloud Drive file content",
			Description: "Return a small file as base64, up to 1 MB. For larger files use icloud_drive_get_download_link. Cloud-only files start downloading and must be requested again after sync completes.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveDownloadInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			maxBytes, err := tools.Limit(in.MaxBytes, 512<<10, 1_000_000)
			if err != nil {
				return nil, err
			}
			allowed, err := roots(call)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "icloud_drive.download", map[string]any{
				"item_id": id, "allowed_roots": allowed, "max_bytes": maxBytes,
			}, slow, native.WithMaxResponse(2<<20))
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_get_download_link", Integration: identity.ICloudDrive, Title: "Get iCloud Drive download link",
			Description: "Create a private link that downloads one file up to 100 MB. The link works for a single HTTP GET within 10 minutes, only through the same Footbridge address this request used. Fetch it with an HTTP tool or share it with the user rather than reading the file into the conversation. Cloud-only files start downloading and must be requested again after sync completes.",
			ReadOnly:    true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveItemInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			if d.DownloadLinks == nil {
				return nil, &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "download links are not available"}
			}
			file, err := ResolveICloudDriveFile(ctx, d.Bridge, call.Client, id)
			if err != nil {
				return nil, err
			}
			url, expires, err := d.DownloadLinks.IssueDownloadLink(ctx, call.Principal, id, file.Name)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"url": url, "expires_at": expires.UTC().Format(time.RFC3339), "single_use": true,
				"name": file.Name, "size_bytes": file.Size, "mime_type": file.MIMEType,
			}, nil
		}),
	}
}
