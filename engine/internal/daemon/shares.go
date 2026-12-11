package daemon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	shareRoute          = "/shares/"
	shareFileName       = "shares.json"
	viaRemote           = "remote"
	maxShares           = 256
	maxSharesPerClient  = 32
	maxConcurrentShares = 8
	// A share download may last up to shareMaxDuration, as long as the
	// receiver keeps reading: a write that stalls for shareIdleTimeout ends it.
	shareIdleTimeout = time.Minute
	shareMaxDuration = time.Hour
	shareFileVersion = 1
)

type shareRecord struct {
	ClientID string    `json:"client_id"`
	ItemID   string    `json:"item_id"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
}

type shareFile struct {
	Version int                    `json:"version"`
	Shares  map[string]shareRecord `json:"shares"`
}

// shareStore holds public share links. Unlike single-use links these outlive
// an engine restart, so they are saved to a private file keyed by the SHA-256
// of each token; the file never contains a usable link.
type shareStore struct {
	mu    sync.Mutex
	path  string
	items map[string]shareRecord
}

func openShareStore(path string, now time.Time) (*shareStore, error) {
	s := &shareStore{path: path, items: map[string]shareRecord{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var stored shareFile
	// A damaged file fails closed: no links work, and the next save replaces it.
	if json.Unmarshal(data, &stored) == nil && stored.Version == shareFileVersion {
		for key, record := range stored.Shares {
			if now.Before(record.Expires) {
				s.items[key] = record
			}
		}
	}
	return s, nil
}

func (s *shareStore) saveLocked() error {
	return writePrivateJSON(s.path, shareFile{Version: shareFileVersion, Shares: s.items})
}

func (s *shareStore) pruneLocked(now time.Time) {
	for key, record := range s.items {
		if !now.Before(record.Expires) {
			delete(s.items, key)
		}
	}
}

func (s *shareStore) issue(now time.Time, clientID, itemID string, ttl time.Duration) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, &tools.Error{Code: tools.CodeInternal, Message: "could not create a link"}
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := now.Add(ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	mine := 0
	for _, record := range s.items {
		if record.ClientID == clientID {
			mine++
		}
	}
	if mine >= maxSharesPerClient || len(s.items) >= maxShares {
		return "", time.Time{}, &tools.Error{Code: tools.CodeRateLimited, Message: "too many active share links; withdraw some with icloud_drive_stop_sharing or let them expire, then try again"}
	}
	key := linkKey(token)
	s.items[key] = shareRecord{ClientID: clientID, ItemID: itemID, Created: now, Expires: expires}
	if err := s.saveLocked(); err != nil {
		delete(s.items, key)
		return "", time.Time{}, &tools.Error{Code: tools.CodeInternal, Message: "could not save the share link"}
	}
	return token, expires, nil
}

func (s *shareStore) lookup(now time.Time, token string) (shareRecord, bool) {
	if token == "" {
		return shareRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.items[linkKey(token)]
	if !ok || !now.Before(record.Expires) {
		return shareRecord{}, false
	}
	return record, true
}

// revoke removes a live link that belongs to clientID.
func (s *shareStore) revoke(now time.Time, clientID, token string) (bool, error) {
	if token == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := linkKey(token)
	record, ok := s.items[key]
	if !ok || record.ClientID != clientID || !now.Before(record.Expires) {
		return false, nil
	}
	delete(s.items, key)
	if err := s.saveLocked(); err != nil {
		s.items[key] = record
		return false, &tools.Error{Code: tools.CodeInternal, Message: "could not save the change"}
	}
	return true, nil
}

// IssueShareLink implements integrations.ShareLinks. A share link is public,
// so it is only offered when the request arrived over the remote address.
func (d *Daemon) IssueShareLink(ctx context.Context, principal identity.Principal, itemID, name string, ttl time.Duration) (string, time.Time, error) {
	origin, via, err := linkOrigin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if via != viaRemote {
		return "", time.Time{}, &tools.Error{Code: tools.CodeUnsupportedFeature, Message: "a share link must be public, but this request did not arrive over Footbridge's public remote address; turn on Remote access in Footbridge and connect through it"}
	}
	if ttl < time.Minute || ttl > integrations.MaxShareMinutes*time.Minute {
		return "", time.Time{}, tools.Invalid("expires_in_minutes must be between 1 and %d", integrations.MaxShareMinutes)
	}
	token, expires, err := d.shares.issue(d.Now(), principal.ClientID, itemID, ttl)
	if err != nil {
		return "", time.Time{}, err
	}
	return origin + shareRoute + token + "/" + url.PathEscape(name), expires, nil
}

// RevokeShareLink implements integrations.ShareLinks.
func (d *Daemon) RevokeShareLink(principal identity.Principal, rawURL string) (bool, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false, tools.Invalid("url is not a valid share link")
	}
	at := strings.Index(parsed.Path, shareRoute)
	if at < 0 {
		return false, tools.Invalid("url is not a share link")
	}
	return d.shares.revoke(d.Now(), principal.ClientID, linkToken(parsed.Path[at:], shareRoute))
}

// serveShare streams the file behind a public share link, as often as asked
// until the link expires or is withdrawn. Access is checked again on every
// request. Invalid links get 401 so the failed-attempt limit applies.
func (d *Daemon) serveShare(w http.ResponseWriter, req *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		header.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	endpoint, _ := mcpserver.EndpointFrom(req.Context())
	record, ok := d.shares.lookup(d.Now(), linkToken(req.URL.Path, shareRoute))
	if !ok || endpoint.Via != viaRemote {
		http.Error(w, "this link is invalid, expired, or was withdrawn", http.StatusUnauthorized)
		return
	}
	client, err := d.store.AuthorizeClient(record.ClientID, identity.ICloudDrive)
	if err != nil || !client.ICloudDriveShare {
		http.Error(w, "this file is no longer shared", http.StatusForbidden)
		return
	}
	if d.activeShares.Add(1) > maxConcurrentShares {
		d.activeShares.Add(-1)
		header.Set("Retry-After", "10")
		http.Error(w, "too many downloads are in progress; try again shortly", http.StatusServiceUnavailable)
		return
	}
	defer d.activeShares.Add(-1)

	file, err := integrations.ResolveICloudDriveFileUpTo(req.Context(), d.bridge, client, record.ItemID, integrations.MaxShareBytes)
	if err != nil {
		toolErr := tools.AsError(err)
		message := "this file is not available right now"
		if toolErr.Code == tools.CodeNotFound {
			message = "this file is no longer available"
		}
		http.Error(w, message, linkStatus(toolErr.Code))
		return
	}
	f, err := os.OpenFile(file.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		http.Error(w, "this file is no longer available", http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > integrations.MaxShareBytes {
		http.Error(w, "this file is no longer available", http.StatusNotFound)
		return
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": file.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	// The public address also serves Footbridge's own pages, so a shared file
	// must never be rendered by a browser: download only, sandboxed, no sniffing.
	header.Set("Content-Type", file.MIMEType)
	header.Set("Content-Disposition", disposition)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "sandbox")
	// No modification time is sent, so the file's date is not disclosed.
	http.ServeContent(&shareWriter{ResponseWriter: w, rc: http.NewResponseController(w), stop: time.Now().Add(shareMaxDuration)}, req, "", time.Time{}, f)
}

// shareWriter replaces the server's fixed write timeout, which is sized for
// small MCP responses, with one that moves forward while data is flowing.
type shareWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	stop time.Time
}

func (w *shareWriter) Write(p []byte) (int, error) {
	deadline := time.Now().Add(shareIdleTimeout)
	if deadline.After(w.stop) {
		deadline = w.stop
	}
	_ = w.rc.SetWriteDeadline(deadline)
	return w.ResponseWriter.Write(p)
}

func (w *shareWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
