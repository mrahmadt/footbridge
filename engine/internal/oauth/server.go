// Package oauth implements the engine's OAuth 2.1 authorization server for
// MCP HTTP clients. Every new connection is approved by the Mac owner in the
// Footbridge app and is bound to one Footbridge client, so OAuth access tokens
// carry exactly the same integration grants as that client's API key.
package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/cors"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
)

const (
	// ScopeMCP is the single resource scope: access to the MCP endpoint with
	// the linked client's integration grants.
	ScopeMCP = "mcp"

	accessTokenTTL      = time.Hour
	refreshTokenTTL     = 30 * 24 * time.Hour
	pendingTTL          = 10 * time.Minute
	maxPending          = 10
	codeTTL             = 2 * time.Minute
	codeTombstoneTTL    = 10 * time.Minute
	maxCodeAttempts     = 5
	refreshTombstoneTTL = 7 * 24 * time.Hour
	unusedClientTTL     = 24 * time.Hour
	maxClients          = 100
	clientEvictionAge   = 10 * time.Minute
	registrationsPerMin = 20
	touchInterval       = time.Minute
	pruneInterval       = time.Minute

	pathAuthorize = "/oauth/authorize"
	pathCallback  = "/oauth/authorize/callback"
	pathToken     = "/oauth/token"
	pathRevoke    = "/oauth/revoke"
	pathRegister  = "/oauth/register"
	pathConsent   = "/oauth/consent"
	pathASMeta    = "/.well-known/oauth-authorization-server"
	pathPRM       = "/.well-known/oauth-protected-resource"
	pathPRMMCP    = "/.well-known/oauth-protected-resource/mcp"

	statusPending  = "pending"
	statusApproved = "approved"
	statusDenied   = "denied"
)

var errRegistryFull = errors.New("too many registered OAuth clients")

// Options configures the authorization server.
type Options struct {
	// Path is the bbolt database file (for example <support>/oauth.db).
	Path     string
	Identity *identity.Store
	// Notify sends events to the app; Register installs the daemon's.
	Notify func(event string, data any)
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// Server is the OAuth authorization server and bearer-token resolver.
type Server struct {
	db       *db
	store    *identity.Store
	provider *op.Provider
	key      signingKey
	now      func() time.Time
	logf     func(string, ...any)

	mu            sync.Mutex
	notify        func(string, any)
	pending       map[string]*authRequest
	codes         map[string]*codeEntry
	registrations []time.Time
	touched       map[string]time.Time

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
	started  bool
}

type codeEntry struct {
	req      authRequest
	expires  time.Time
	attempts int
	consumed bool
	reused   bool
	grantID  string
}

// New opens the database and builds the protocol handlers.
func New(opts Options) (*Server, error) {
	if opts.Identity == nil || opts.Path == "" {
		return nil, errors.New("oauth: identity store and database path are required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Notify == nil {
		opts.Notify = func(string, any) {}
	}
	database, err := openDB(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("open OAuth database: %w", err)
	}
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		database.close()
		return nil, err
	}
	kid, err := randomToken(8)
	if err != nil {
		database.close()
		return nil, err
	}
	s := &Server{
		db:      database,
		store:   opts.Identity,
		key:     signingKey{id: kid, key: private},
		now:     opts.Now,
		logf:    opts.Logf,
		notify:  opts.Notify,
		pending: map[string]*authRequest{},
		codes:   map[string]*codeEntry{},
		touched: map[string]time.Time{},
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	config := &op.Config{
		CodeMethodS256:        true,
		AuthMethodPost:        true,
		GrantTypeRefreshToken: true,
		SupportedScopes:       []string{ScopeMCP, oidc.ScopeOfflineAccess},
		AuthorizationResponseIssParameterSupported: true,
	}
	issuer := func(bool) (op.IssuerFromRequest, error) {
		return func(r *http.Request) string {
			origin, _ := mcpserver.Origin(r)
			return origin
		}, nil
	}
	provider, err := op.NewProvider(config, &storage{s: s}, issuer,
		op.WithAllowInsecure(),
		op.WithCrypto(opaqueCrypto{}),
		op.WithCustomAuthEndpoint(op.NewEndpoint(pathAuthorize)),
		op.WithCustomTokenEndpoint(op.NewEndpoint(pathToken)),
		op.WithCustomRevocationEndpoint(op.NewEndpoint(pathRevoke)),
		op.WithCORSOptions(&cors.Options{
			AllowOriginFunc: func(string) bool { return true },
			AllowedMethods:  []string{http.MethodGet, http.MethodPost},
			AllowedHeaders:  []string{"Authorization", "Content-Type", "Accept"},
		}),
	)
	if err != nil {
		database.close()
		return nil, err
	}
	s.provider = provider
	return s, nil
}

// Start runs periodic cleanup of expired requests, codes, and tokens.
func (s *Server) Start(context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	s.mu.Unlock()
	s.prune()
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(pruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.prune()
			}
		}
	}()
	return nil
}

// Close stops cleanup and closes the database.
func (s *Server) Close() error {
	s.stopOnce.Do(func() { close(s.stop) })
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		<-s.done
	}
	return s.db.close()
}

func (s *Server) setNotify(notify func(string, any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notify = notify
}

func (s *Server) emit(event string, data any) {
	s.mu.Lock()
	notify := s.notify
	s.mu.Unlock()
	notify(event, data)
}

func (s *Server) prune() {
	now := s.now()
	s.mu.Lock()
	for id, req := range s.pending {
		if !now.Before(req.ExpiresAt) {
			delete(s.pending, id)
		}
	}
	for code, entry := range s.codes {
		if !now.Before(entry.expires) {
			delete(s.codes, code)
		}
	}
	for id, at := range s.touched {
		if now.Sub(at) > touchInterval {
			delete(s.touched, id)
		}
	}
	s.mu.Unlock()
	if err := s.db.prune(now, refreshTombstoneTTL, unusedClientTTL); err != nil {
		s.logf("oauth: prune failed: %v", err)
	}
}

// Authenticate resolves an OAuth access token for the MCP endpoint. It returns
// false for anything that is not a currently valid token for this resource,
// leaving other credential types to the next resolver.
func (s *Server) Authenticate(req *http.Request, token string) (identity.Principal, bool) {
	plain, err := opaqueCrypto{}.Decrypt(token)
	if err != nil {
		return identity.Principal{}, false
	}
	tokenID, subject, ok := strings.Cut(plain, ":")
	if !ok || !strings.HasPrefix(tokenID, "at_") || subject == "" {
		return identity.Principal{}, false
	}
	access, grant, err := s.db.access(digest(tokenID))
	if err != nil || !s.now().Before(access.ExpiresAt) || grant.FootbridgeClientID != subject {
		return identity.Principal{}, false
	}
	origin, ok := mcpserver.Origin(req)
	if !ok || grant.Resource != origin+"/mcp" {
		return identity.Principal{}, false
	}
	principal, err := s.store.OAuthPrincipal(grant.FootbridgeClientID, grant.Generation)
	if err != nil {
		return identity.Principal{}, false
	}
	s.touch(grant.ID)
	return principal, true
}

func (s *Server) touch(grantID string) {
	now := s.now()
	s.mu.Lock()
	last, seen := s.touched[grantID]
	if seen && now.Sub(last) < touchInterval {
		s.mu.Unlock()
		return
	}
	s.touched[grantID] = now
	s.mu.Unlock()
	if err := s.db.touchGrant(grantID, now); err != nil {
		s.logf("oauth: record connection use failed: %v", err)
	}
}

// ResourceMetadataURL is advertised in 401 challenges from the MCP endpoint.
func (s *Server) ResourceMetadataURL(req *http.Request) string {
	origin, ok := mcpserver.Origin(req)
	if !ok {
		return ""
	}
	return origin + pathPRMMCP
}

// ---- pending requests and codes -------------------------------------------

func (s *Server) lookupPending(id string) (*authRequest, bool) {
	req, ok := s.pending[id]
	if !ok || !s.now().Before(req.ExpiresAt) {
		return nil, false
	}
	return req, true
}

func (s *Server) addPending(req *authRequest) error {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	live := 0
	for id, existing := range s.pending {
		if now.Before(existing.ExpiresAt) {
			live++
		} else {
			delete(s.pending, id)
		}
	}
	if live >= maxPending {
		return oidc.ErrAccessDenied().WithDescription("Too many connection requests are waiting for approval. Try again later.")
	}
	s.pending[req.ID] = req
	return nil
}

// consumeCode marks a code as redeemed exactly once.
func (s *Server) consumeCode(code string) error {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.codes[code]
	if !ok || entry.consumed || !now.Before(entry.expires) {
		return oidc.ErrInvalidGrant().WithDescription("invalid code")
	}
	entry.consumed = true
	entry.expires = now.Add(codeTombstoneTTL)
	return nil
}

// finishCode links the redeemed code to its connection so a later replay can
// revoke it. A replay that raced the redemption revokes the new connection.
func (s *Server) finishCode(code, grantID string) error {
	s.mu.Lock()
	entry, ok := s.codes[code]
	reused := ok && entry.reused
	if ok {
		entry.grantID = grantID
	}
	s.mu.Unlock()
	if reused {
		if _, err := s.db.deleteGrant(grantID); err != nil {
			s.logf("oauth: revoke replayed connection failed: %v", err)
		}
		return oidc.ErrInvalidGrant().WithDescription("authorization code was replayed")
	}
	return nil
}

func (s *Server) revokeGrant(id string) {
	existed, err := s.db.deleteGrant(id)
	if err != nil {
		s.logf("oauth: revoke connection failed: %v", err)
		return
	}
	if existed {
		s.emit("oauth.changed", nil)
	}
}

// ---- helpers ---------------------------------------------------------------

func randomToken(bytes int) (string, error) {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

const matchAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// matchCode is shown both in the browser and in the app so the owner can
// confirm they are approving the request they started.
func matchCode() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, 0, 7)
	for i, b := range buf {
		if i == 3 {
			out = append(out, '-')
		}
		out = append(out, matchAlphabet[int(b)%len(matchAlphabet)])
	}
	return string(out), nil
}

func redirectHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if parsed.Host != "" {
		return parsed.Hostname()
	}
	return parsed.Scheme + ":"
}

func canonicalResource(value string) string { return strings.TrimSuffix(value, "/") }

func cloneStrings(values []string) []string { return slices.Clone(values) }
