package oauth

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
)

const (
	maxFormBytes     = 64 << 10
	maxRegisterBytes = 16 << 10
	maxRedirectURIs  = 10
	maxClientName    = 100
)

// Routes returns the HTTP handlers to mount on every MCP listener.
func (s *Server) Routes() map[string]http.Handler {
	return map[string]http.Handler{
		pathAuthorize: http.HandlerFunc(s.handleAuthorize),
		pathCallback:  http.HandlerFunc(s.handleCallback),
		pathToken:     http.HandlerFunc(s.handleToken),
		pathRevoke:    http.HandlerFunc(s.handleRevoke),
		pathRegister:  http.HandlerFunc(s.handleRegister),
		pathConsent:   http.HandlerFunc(s.handleConsent),
		pathASMeta:    http.HandlerFunc(s.handleASMetadata),
		pathPRM:       http.HandlerFunc(s.handlePRM),
		pathPRMMCP:    http.HandlerFunc(s.handlePRM),
	}
}

func (s *Server) listenerInfo(r *http.Request) (requestInfo, string, bool) {
	origin, ok := mcpserver.Origin(r)
	if !ok {
		return requestInfo{}, "", false
	}
	endpoint, _ := mcpserver.EndpointFrom(r.Context())
	return requestInfo{Resource: origin + "/mcp", Via: endpoint.Via}, origin, true
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	info, _, ok := s.listenerInfo(r)
	if !ok {
		http.Error(w, "unknown listener", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	info.Requested = slices.Clone(r.Form["resource"])
	if strings.TrimSpace(r.Form.Get("scope")) == "" {
		// The protocol library rejects an empty scope; MCP clients may omit it.
		r.Form.Set("scope", ScopeMCP)
		if r.Method == http.MethodGet {
			query := r.URL.Query()
			query.Set("scope", ScopeMCP)
			r.URL.RawQuery = query.Encode()
		} else {
			r.PostForm.Set("scope", ScopeMCP)
		}
	}
	s.provider.ServeHTTP(w, r.WithContext(withInfo(r.Context(), info)))
}

// handleCallback releases the authorization code only after the owner
// approved the request in the app.
func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	s.mu.Lock()
	req, ok := s.lookupPending(id)
	if !ok {
		s.mu.Unlock()
		writePage(w, http.StatusBadRequest, pageData{Title: "Request expired", Message: "This connection request is no longer valid. Start the connection again from your MCP client."})
		return
	}
	switch {
	case req.Status == statusDenied:
		snapshot := req.snapshot()
		delete(s.pending, id)
		s.mu.Unlock()
		origin, _ := mcpserver.Origin(r)
		ctx := op.ContextWithIssuer(r.Context(), origin)
		op.AuthRequestError(w, r.WithContext(ctx), snapshot, oidc.ErrAccessDenied().WithDescription("The connection was denied in Footbridge."), s.provider)
		return
	case req.Status == statusPending:
		s.mu.Unlock()
		http.Redirect(w, r, pathConsent+"?id="+url.QueryEscape(id), http.StatusFound)
		return
	case req.Claimed:
		s.mu.Unlock()
		writePage(w, http.StatusBadRequest, pageData{Title: "Already completed", Message: "This connection request was already completed."})
		return
	}
	req.Claimed = true
	s.mu.Unlock()
	s.provider.ServeHTTP(w, r)
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.provider.ServeHTTP(w, r)
		return
	}
	info, _, ok := s.listenerInfo(r)
	if !ok {
		http.Error(w, "unknown listener", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "The request body could not be read.")
		return
	}
	for _, requested := range r.PostForm["resource"] {
		if canonicalResource(requested) != info.Resource {
			writeOAuthError(w, http.StatusBadRequest, "invalid_target", "The resource must be "+info.Resource+".")
			return
		}
	}
	buffered := &bufferedResponse{header: http.Header{}}
	s.provider.ServeHTTP(buffered, r.WithContext(withInfo(r.Context(), info)))
	buffered.writeWithoutIDToken(w)
}

// bufferedResponse captures a token response so the ID token the protocol
// library always adds can be removed: Footbridge never grants the openid scope.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *bufferedResponse) writeWithoutIDToken(w http.ResponseWriter) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	body := b.body.Bytes()
	if b.status == http.StatusOK {
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) == nil {
			if _, ok := fields["id_token"]; ok {
				delete(fields, "id_token")
				if out, err := json.Marshal(fields); err == nil {
					body = out
				}
			}
		}
	}
	for key, values := range b.header {
		w.Header()[key] = values
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(b.status)
	_, _ = w.Write(body)
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodOptions {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	}
	s.provider.ServeHTTP(w, r)
}

// ---- consent page ----------------------------------------------------------

type pageData struct {
	Title     string
	Message   string
	MatchCode string
	Client    string
	Refresh   bool
	Nonce     string
}

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
{{if .Refresh}}<meta http-equiv="refresh" content="2">{{end}}
<title>{{.Title}} · Footbridge</title>
<style nonce="{{.Nonce}}">
:root { color-scheme: light dark; font-family: -apple-system, BlinkMacSystemFont, "Helvetica Neue", sans-serif; }
body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: Canvas; color: CanvasText; }
main { max-width: 26rem; padding: 2rem; text-align: center; }
h1 { font-size: 1.25rem; font-weight: 600; margin: 0 0 .75rem; }
p { line-height: 1.5; margin: .5rem 0; opacity: .85; }
.code { font: 600 2rem ui-monospace, SFMono-Regular, Menlo, monospace; letter-spacing: .12em; margin: 1.25rem 0; }
.client { font-weight: 600; }
</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
{{if .Client}}<p>Connection request from <span class="client">{{.Client}}</span> (name supplied by the client).</p>{{end}}
{{if .MatchCode}}<p>Open Footbridge on this Mac and approve the request showing this code:</p><div class="code">{{.MatchCode}}</div>{{end}}
<p>{{.Message}}</p>
</main>
</body>
</html>`))

func writePage(w http.ResponseWriter, status int, data pageData) {
	nonceBytes := make([]byte, 16)
	_, _ = rand.Read(nonceBytes)
	data.Nonce = base64.RawStdEncoding.EncodeToString(nonceBytes)
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", "default-src 'none'; style-src 'nonce-"+data.Nonce+"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, data)
}

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	s.mu.Lock()
	req, ok := s.lookupPending(id)
	var status, code, name string
	if ok {
		status, code, name = req.Status, req.MatchCode, req.ClientName
	}
	s.mu.Unlock()
	switch {
	case !ok:
		writePage(w, http.StatusNotFound, pageData{Title: "Request expired", Message: "This connection request is no longer valid. Start the connection again from your MCP client."})
	case status == statusPending:
		writePage(w, http.StatusOK, pageData{Title: "Approve in Footbridge", Client: name, MatchCode: code, Refresh: true,
			Message: "This page continues automatically after you approve or deny the request."})
	default:
		http.Redirect(w, r, pathCallback+"?id="+url.QueryEscape(id), http.StatusFound)
	}
}

// ---- dynamic client registration (RFC 7591) --------------------------------

type registrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

type registrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   *int64   `json:"client_secret_expires_at,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "POST")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use POST.")
		return
	}
	settings, err := s.db.settings()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Settings are unavailable.")
		return
	}
	if !settings.AllowNew {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "New connections are turned off in Footbridge.")
		return
	}
	if !s.allowRegistration() {
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many registrations. Try again later.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRegisterBytes))
	if err != nil {
		writeOAuthError(w, http.StatusRequestEntityTooLarge, "invalid_client_metadata", "The registration is too large.")
		return
	}
	var in registrationRequest
	if err := json.Unmarshal(body, &in); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "The registration must be a JSON object.")
		return
	}
	record, secret, problem := s.buildClient(in)
	if problem != "" {
		code := "invalid_client_metadata"
		if strings.HasPrefix(problem, "redirect") {
			code = "invalid_redirect_uri"
		}
		writeOAuthError(w, http.StatusBadRequest, code, problem)
		return
	}
	s.mu.Lock()
	busy := map[string]bool{}
	for _, req := range s.pending {
		busy[req.ClientID] = true
	}
	for _, entry := range s.codes {
		busy[entry.req.ClientID] = true
	}
	s.mu.Unlock()
	if err := s.db.addClient(record, maxClients, clientEvictionAge, s.now(), busy); err != nil {
		if errors.Is(err, errRegistryFull) {
			w.Header().Set("Retry-After", "600")
			writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Too many registered clients. Try again later.")
			return
		}
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "The client could not be registered.")
		return
	}
	out := registrationResponse{
		ClientID:                record.ID,
		ClientSecret:            secret,
		ClientIDIssuedAt:        record.CreatedAt.Unix(),
		RedirectURIs:            record.RedirectURIs,
		ClientName:              record.Name,
		TokenEndpointAuthMethod: string(record.AuthMethod),
		ResponseTypes:           []string{"code"},
	}
	for _, grant := range record.GrantTypes {
		out.GrantTypes = append(out.GrantTypes, string(grant))
	}
	if secret != "" {
		never := int64(0)
		out.ClientSecretExpiresAt = &never
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) allowRegistration() bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.registrations[:0]
	for _, at := range s.registrations {
		if now.Sub(at) < time.Minute {
			kept = append(kept, at)
		}
	}
	s.registrations = kept
	if len(kept) >= registrationsPerMin {
		return false
	}
	s.registrations = append(s.registrations, now)
	return true
}

func (s *Server) buildClient(in registrationRequest) (clientRecord, string, string) {
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > maxRedirectURIs {
		return clientRecord{}, "", "redirect_uris must list between 1 and 10 URIs."
	}
	for _, raw := range in.RedirectURIs {
		if problem := checkRedirectURI(raw); problem != "" {
			return clientRecord{}, "", problem
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxClientName {
		return clientRecord{}, "", "client_name must be valid text of at most 100 characters."
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return clientRecord{}, "", "client_name must not contain control characters."
		}
	}
	method := oidc.AuthMethod(in.TokenEndpointAuthMethod)
	switch method {
	case "":
		method = oidc.AuthMethodBasic
	case oidc.AuthMethodNone, oidc.AuthMethodBasic, oidc.AuthMethodPost:
	default:
		return clientRecord{}, "", "token_endpoint_auth_method must be none, client_secret_basic, or client_secret_post."
	}
	grants := []oidc.GrantType{oidc.GrantTypeCode}
	if len(in.GrantTypes) > 0 {
		grants = grants[:0]
		for _, grant := range in.GrantTypes {
			switch oidc.GrantType(grant) {
			case oidc.GrantTypeCode, oidc.GrantTypeRefreshToken:
				if !slices.Contains(grants, oidc.GrantType(grant)) {
					grants = append(grants, oidc.GrantType(grant))
				}
			default:
				return clientRecord{}, "", "grant_types may only include authorization_code and refresh_token."
			}
		}
		if !slices.Contains(grants, oidc.GrantTypeCode) {
			return clientRecord{}, "", "grant_types must include authorization_code."
		}
	}
	for _, responseType := range in.ResponseTypes {
		if responseType != "code" {
			return clientRecord{}, "", "response_types may only include code."
		}
	}
	id, err := randomToken(16)
	if err != nil {
		return clientRecord{}, "", "server error"
	}
	record := clientRecord{
		ID:           "yc_" + id,
		Name:         name,
		RedirectURIs: slices.Clone(in.RedirectURIs),
		AuthMethod:   method,
		GrantTypes:   grants,
		CreatedAt:    s.now(),
	}
	var secret string
	if method != oidc.AuthMethodNone {
		raw, err := randomToken(32)
		if err != nil {
			return clientRecord{}, "", "server error"
		}
		secret = "ys_" + raw
		record.SecretDigest = digest(secret)
	}
	return record, secret, ""
}

func checkRedirectURI(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || len(raw) > 2048 {
		return "redirect_uris must be absolute URIs."
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") {
		return "redirect_uris must not contain fragments."
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
		if parsed.Host == "" {
			return "redirect_uris must include a host."
		}
	case "http":
		if _, loopback := op.HTTPLoopbackOrLocalhost(raw); !loopback {
			return "redirect_uris may use http only for loopback addresses."
		}
	case "javascript", "data", "file", "vbscript", "about", "blob", "ftp", "ws", "wss":
		return "redirect_uris use a scheme that is not allowed."
	}
	// Any other scheme is a native app's private-use scheme (RFC 8252, 7.1).
	return ""
}

// ---- metadata --------------------------------------------------------------

type authServerMetadata struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RegistrationEndpoint                       string   `json:"registration_endpoint"`
	RevocationEndpoint                         string   `json:"revocation_endpoint"`
	ScopesSupported                            []string `json:"scopes_supported"`
	ResponseTypesSupported                     []string `json:"response_types_supported"`
	ResponseModesSupported                     []string `json:"response_modes_supported"`
	GrantTypesSupported                        []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported     []string `json:"revocation_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
}

type protectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
	ResourceName           string   `json:"resource_name"`
}

var authMethods = []string{"none", "client_secret_basic", "client_secret_post"}

func (s *Server) handleASMetadata(w http.ResponseWriter, r *http.Request) {
	origin, ok := s.metadataPreamble(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, authServerMetadata{
		Issuer:                                     origin,
		AuthorizationEndpoint:                      origin + pathAuthorize,
		TokenEndpoint:                              origin + pathToken,
		RegistrationEndpoint:                       origin + pathRegister,
		RevocationEndpoint:                         origin + pathRevoke,
		ScopesSupported:                            []string{ScopeMCP, oidc.ScopeOfflineAccess},
		ResponseTypesSupported:                     []string{"code"},
		ResponseModesSupported:                     []string{"query"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported:          authMethods,
		RevocationEndpointAuthMethodsSupported:     authMethods,
		CodeChallengeMethodsSupported:              []string{"S256"},
		AuthorizationResponseIssParameterSupported: true,
	})
}

func (s *Server) handlePRM(w http.ResponseWriter, r *http.Request) {
	origin, ok := s.metadataPreamble(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, protectedResourceMetadata{
		Resource:               origin + "/mcp",
		AuthorizationServers:   []string{origin},
		ScopesSupported:        []string{ScopeMCP},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Footbridge",
	})
}

func (s *Server) metadataPreamble(w http.ResponseWriter, r *http.Request) (string, bool) {
	setCORS(w)
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Access-Control-Allow-Methods", "GET")
		w.WriteHeader(http.StatusNoContent)
		return "", false
	case http.MethodGet, http.MethodHead:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", false
	}
	origin, ok := mcpserver.Origin(r)
	if !ok {
		http.Error(w, "unknown listener", http.StatusBadRequest)
		return "", false
	}
	w.Header().Set("Cache-Control", "no-store")
	return origin, true
}

// ---- helpers ---------------------------------------------------------------

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Vary", "Origin")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}
