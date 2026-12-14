package integrations

import (
	"context"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	// DefaultShareMinutes is how long a share link works unless the caller asks otherwise.
	DefaultShareMinutes = 30
	// MaxShareMinutes is the longest a share link may work: seven days.
	MaxShareMinutes = 7 * 24 * 60
	// MaxShareBytes is the largest file a share link serves: 1 GB, the most
	// the native bridge will resolve.
	MaxShareBytes = 1_000_000_000
)

// ShareLinks issues public, reusable HTTP links to single files.
type ShareLinks interface {
	// IssueShareLink returns a public link to itemID for principal's client.
	// It fails unless the request arrived over Footbridge's public address.
	IssueShareLink(ctx context.Context, principal identity.Principal, itemID, name string, ttl time.Duration) (url string, expires time.Time, err error)
	// RevokeShareLink withdraws a link the same client issued. It reports
	// whether a live link was found.
	RevokeShareLink(principal identity.Principal, url string) (bool, error)
}

type iCloudDriveShareInput struct {
	ItemID           string `json:"item_id" jsonschema:"item_id of the file to share. Folders cannot be shared."`
	ExpiresInMinutes int    `json:"expires_in_minutes,omitempty" jsonschema:"How long the link works, from 1 to 10080 minutes (7 days). Default 30."`
}

type iCloudDriveStopSharingInput struct {
	URL string `json:"url" jsonschema:"The share link url returned by icloud_drive_share_file."`
}

func iCloudDriveShareTools(d *Deps) []*tools.Tool {
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "icloud_drive_share_file", Integration: identity.ICloudDrive, Title: "Share iCloud Drive file with a public link",
			Description:        "Create a public link to one file up to 1 GB that anyone who has the URL can download, any number of times, until it expires. Default expiry is 30 minutes; set expires_in_minutes up to 10080 (7 days). Use it when the user wants to send a file to someone else or hand it to another service. The link works only through Footbridge's public remote address, so this fails if the request did not arrive that way. Needs Allow sharing. The file is served as it is when downloaded, so later edits show up; use icloud_drive_stop_sharing to withdraw the link early. Cloud-only files start downloading and must be requested again after sync completes.",
			OpenWorld:          true,
			ICloudDriveSharing: true,
		}, func(ctx context.Context, call tools.Call, in iCloudDriveShareInput) (any, error) {
			id, err := tools.RequireText("item_id", in.ItemID, 4096)
			if err != nil {
				return nil, err
			}
			if !call.Client.ICloudDriveShare {
				return nil, &tools.Error{Code: tools.CodePermissionDenied, Message: "this client is not allowed to share iCloud Drive files publicly; turn on Allow sharing for it in Footbridge Settings › Clients"}
			}
			minutes := in.ExpiresInMinutes
			if minutes == 0 {
				minutes = DefaultShareMinutes
			}
			if minutes < 1 || minutes > MaxShareMinutes {
				return nil, tools.Invalid("expires_in_minutes must be between 1 and %d", MaxShareMinutes)
			}
			if d.ShareLinks == nil {
				return nil, &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "share links are not available"}
			}
			file, err := ResolveICloudDriveFileUpTo(ctx, d.Bridge, call.Client, id, MaxShareBytes)
			if err != nil {
				return nil, err
			}
			url, expires, err := d.ShareLinks.IssueShareLink(ctx, call.Principal, id, file.Name, time.Duration(minutes)*time.Minute)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"url": url, "expires_at": expires.UTC().Format(time.RFC3339), "expires_in_minutes": minutes,
				"public": true, "name": file.Name, "size_bytes": file.Size, "mime_type": file.MIMEType,
			}, nil
		}),
		tools.New(tools.Spec{
			Name: "icloud_drive_stop_sharing", Integration: identity.ICloudDrive, Title: "Stop sharing iCloud Drive file",
			Description:    "Withdraw a public link made by icloud_drive_share_file so it stops working immediately. Only links this client created can be withdrawn. Returns revoked false if the link was unknown or had already expired.",
			Idempotent:     true,
			RequiredAccess: identity.AccessReadOnly,
		}, func(_ context.Context, call tools.Call, in iCloudDriveStopSharingInput) (any, error) {
			link, err := tools.RequireText("url", in.URL, 4096)
			if err != nil {
				return nil, err
			}
			if d.ShareLinks == nil {
				return nil, &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "share links are not available"}
			}
			revoked, err := d.ShareLinks.RevokeShareLink(call.Principal, link)
			if err != nil {
				return nil, err
			}
			return map[string]any{"revoked": revoked}, nil
		}),
	}
}
