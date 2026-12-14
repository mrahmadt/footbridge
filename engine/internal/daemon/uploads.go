package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	uploadRoute          = "/uploads/"
	uploadDirName        = "uploads"
	maxConcurrentUploads = 2
)

// IssueUploadLink implements integrations.UploadLinks. The link accepts one
// PUT for linkTTL on the listener that received the request.
func (d *Daemon) IssueUploadLink(ctx context.Context, principal identity.Principal, target integrations.UploadTarget) (string, time.Time, error) {
	origin, via, err := linkOrigin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	token, expires, err := d.uploads.issue(d.Now(), principal, via, target)
	if err != nil {
		return "", time.Time{}, err
	}
	return origin + uploadRoute + token + "/" + url.PathEscape(target.Name), expires, nil
}

// serveUpload receives the body of a single-use upload link into a private
// temporary file and asks the native bridge to move it into iCloud Drive.
// Access is checked again when the link is used. Invalid links get 401 so
// network listeners count them toward the failed-attempt limit.
func (d *Daemon) serveUpload(w http.ResponseWriter, req *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	if req.Method != http.MethodPut {
		header.Set("Allow", http.MethodPut)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if req.ContentLength > integrations.MaxUploadLinkBytes {
		http.Error(w, "the file exceeds the maximum upload size", http.StatusRequestEntityTooLarge)
		return
	}
	if d.activeUploads.Add(1) > maxConcurrentUploads {
		d.activeUploads.Add(-1)
		header.Set("Retry-After", "30")
		http.Error(w, "too many uploads are in progress; try again shortly", http.StatusServiceUnavailable)
		return
	}
	defer d.activeUploads.Add(-1)

	token := linkToken(req.URL.Path, uploadRoute)
	endpoint, _ := mcpserver.EndpointFrom(req.Context())
	grant, ok := d.uploads.take(d.Now(), token, endpoint.Via)
	if !ok {
		http.Error(w, "this upload link is invalid, expired, or already used", http.StatusUnauthorized)
		return
	}
	client, err := d.store.AuthorizePrincipal(grant.principal, identity.ICloudDrive)
	if err != nil || client.Access(identity.ICloudDrive) != identity.AccessFull {
		http.Error(w, "this client may no longer change iCloud Drive files", http.StatusForbidden)
		return
	}
	d.activity.touch(client.ID, endpoint.Via)

	dir := filepath.Join(d.opts.SupportDir, uploadDirName)
	if err := ensurePrivateDir(dir); err != nil {
		http.Error(w, "uploads are unavailable", http.StatusServiceUnavailable)
		return
	}
	file, err := os.CreateTemp(dir, "upload-*")
	if err != nil {
		http.Error(w, "uploads are unavailable", http.StatusServiceUnavailable)
		return
	}
	defer os.Remove(file.Name())

	// The server's read timeout is sized for MCP requests, not file bodies.
	_ = http.NewResponseController(w).SetReadDeadline(d.Now().Add(linkTTL))
	_, copyErr := io.Copy(file, http.MaxBytesReader(w, req.Body, integrations.MaxUploadLinkBytes))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		var tooBig *http.MaxBytesError
		if errors.As(copyErr, &tooBig) {
			http.Error(w, "the file exceeds the maximum upload size", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "the upload did not complete", http.StatusBadRequest)
		}
		return
	}

	// Receiving a large body can take minutes; recheck before committing the write.
	client, err = d.store.AuthorizePrincipal(grant.principal, identity.ICloudDrive)
	if err != nil || client.Access(identity.ICloudDrive) != identity.AccessFull {
		http.Error(w, "this client may no longer change iCloud Drive files", http.StatusForbidden)
		return
	}
	item, err := integrations.CreateICloudDriveFileFromSource(req.Context(), d.bridge, client, grant.value, file.Name())
	if err != nil {
		toolErr := tools.AsError(err)
		http.Error(w, toolErr.Message, linkStatus(toolErr.Code))
		return
	}
	header.Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(item)
}

func linkToken(path, route string) string {
	rest := path[len(route):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			return rest[:i]
		}
	}
	return rest
}
