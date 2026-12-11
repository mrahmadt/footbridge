package daemon

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const downloadRoute = "/files/"

// IssueDownloadLink implements integrations.DownloadLinks. The link is valid
// once, for linkTTL, on the listener that received the request.
func (d *Daemon) IssueDownloadLink(ctx context.Context, principal identity.Principal, itemID, name string) (string, time.Time, error) {
	origin, via, err := linkOrigin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	token, expires, err := d.downloads.issue(d.Now(), principal, via, itemID)
	if err != nil {
		return "", time.Time{}, err
	}
	return origin + downloadRoute + token + "/" + url.PathEscape(name), expires, nil
}

func linkOrigin(ctx context.Context) (origin, via string, err error) {
	origin, hasOrigin := mcpserver.OriginFrom(ctx)
	endpoint, hasEndpoint := mcpserver.EndpointFrom(ctx)
	if !hasOrigin || !hasEndpoint {
		return "", "", &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "links are available only for requests received over HTTP"}
	}
	return origin, endpoint.Via, nil
}

// serveDownload streams the file behind a single-use link. Invalid links get
// 401 so network listeners count them toward the failed-attempt limit.
func (d *Daemon) serveDownload(w http.ResponseWriter, req *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	if req.Method != http.MethodGet {
		header.Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := linkToken(req.URL.Path, downloadRoute)
	endpoint, _ := mcpserver.EndpointFrom(req.Context())
	grant, ok := d.downloads.take(d.Now(), token, endpoint.Via)
	if !ok {
		http.Error(w, "this download link is invalid, expired, or already used", http.StatusUnauthorized)
		return
	}
	client, err := d.store.AuthorizePrincipal(grant.principal, identity.ICloudDrive)
	if err != nil {
		http.Error(w, "this client may no longer use iCloud Drive", http.StatusForbidden)
		return
	}
	d.activity.touch(client.ID, endpoint.Via)
	file, err := integrations.ResolveICloudDriveFile(req.Context(), d.bridge, client, grant.value)
	if err != nil {
		toolErr := tools.AsError(err)
		http.Error(w, toolErr.Message, linkStatus(toolErr.Code))
		return
	}
	f, err := os.OpenFile(file.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		http.Error(w, "iCloud Drive file was not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > integrations.MaxDownloadLinkBytes {
		http.Error(w, "iCloud Drive file was not found", http.StatusNotFound)
		return
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": file.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	header.Set("Content-Type", file.MIMEType)
	header.Set("Content-Disposition", disposition)
	header.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(http.StatusOK)
	if _, err := io.CopyN(w, f, info.Size()); err != nil && !errors.Is(err, io.EOF) {
		d.Logf("download link: transfer ended early")
	}
}

// linkStatus maps a tool error to the HTTP status of a link request.
func linkStatus(code tools.Code) int {
	switch code {
	case tools.CodeNotFound:
		return http.StatusNotFound
	case tools.CodeContentUnavailable, tools.CodeConflict:
		return http.StatusConflict
	case tools.CodeInvalidInput:
		return http.StatusBadRequest
	case tools.CodeReadOnly, tools.CodeUnsupportedFeature, tools.CodeIntegrationDenied:
		return http.StatusForbidden
	case tools.CodeSourceUnavailable, tools.CodeTimeout:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
