package oauth

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const testRedirect = "http://127.0.0.1:53682/callback"

type emptyBridge struct{}

func (emptyBridge) Call(_ context.Context, _ string, _ any, out any, _ ...native.Option) error {
	return json.Unmarshal([]byte(`{"items":[],"has_more":false}`), out)
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type harness struct {
	t      *testing.T
	d      *daemon.Daemon
	s      *Server
	srv    *httptest.Server
	clock  *clock
	http   *http.Client
	origin string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "support")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	clk := &clock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	d, err := daemon.Open(daemon.Options{SupportDir: dir, Bridge: emptyBridge{}, Version: "test", Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Path: filepath.Join(dir, "oauth.db"), Identity: d.Store(), Now: clk.Now})
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	Register(d, s)
	for _, integration := range []identity.Integration{identity.Contacts, identity.Mail} {
		if err := d.Store().SetIntegrationEnabled(integration, true); err != nil {
			d.Close()
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(d.ListenerHandler("local", "http", nil))
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return &harness{
		t: t, d: d, s: s, srv: srv, clock: clk, origin: srv.URL,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (h *harness) do(req *http.Request) (*http.Response, []byte) {
	h.t.Helper()
	resp, err := h.http.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func (h *harness) get(path string) (*http.Response, []byte) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.origin+path, nil)
	return h.do(req)
}

func (h *harness) postForm(path string, form url.Values) (*http.Response, map[string]any) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.origin+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, body := h.do(req)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return resp, out
}

func (h *harness) register(metadata map[string]any) (*http.Response, map[string]any) {
	h.t.Helper()
	raw, _ := json.Marshal(metadata)
	req, _ := http.NewRequest(http.MethodPost, h.origin+pathRegister, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	resp, body := h.do(req)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return resp, out
}

func (h *harness) publicClient() string {
	h.t.Helper()
	resp, out := h.register(map[string]any{
		"client_name":                "Test Client",
		"redirect_uris":              []string{testRedirect},
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
	})
	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("register: %d %v", resp.StatusCode, out)
	}
	return out["client_id"].(string)
}

func pkce() (verifier, challenge string) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	verifier = base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func (h *harness) authorizeParams(clientID, challenge string) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {testRedirect},
		"state":                 {"state-123"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {h.origin + "/mcp"},
		"scope":                 {"mcp offline_access"},
	}
}

// startAuthorize begins an authorization request and returns the pending
// request ID from the consent redirect.
func (h *harness) startAuthorize(params url.Values) string {
	h.t.Helper()
	resp, body := h.get(pathAuthorize + "?" + params.Encode())
	if resp.StatusCode != http.StatusFound {
		h.t.Fatalf("authorize: %d %s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || location.Path != pathConsent {
		h.t.Fatalf("authorize redirected to %q", resp.Header.Get("Location"))
	}
	return location.Query().Get("id")
}

// authorizeError expects the authorization endpoint to redirect an error
// back to the client's registered redirect URI, with the RFC 9207 issuer.
func (h *harness) authorizeError(params url.Values) url.Values {
	h.t.Helper()
	resp, body := h.get(pathAuthorize + "?" + params.Encode())
	if resp.StatusCode != http.StatusFound {
		h.t.Fatalf("authorize: %d %s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(location.String(), testRedirect) {
		h.t.Fatalf("authorize redirected to %q", resp.Header.Get("Location"))
	}
	if got := location.Query().Get("iss"); got != h.origin {
		h.t.Fatalf("error redirect iss = %q, want %q", got, h.origin)
	}
	return location.Query()
}

func (h *harness) approve(params map[string]any) (map[string]any, error) {
	raw, _ := json.Marshal(params)
	out, err := h.s.opApprove(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

func TestApprovalPreservesSelectedAccessLevels(t *testing.T) {
	h := newHarness(t)
	clientID := h.publicClient()
	_, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(clientID, challenge))
	if _, err := h.approve(map[string]any{
		"request_id": id, "name": "Invalid", "access": map[string]string{"mail": "write"},
	}); err == nil {
		t.Fatal("invalid access was accepted")
	}
	if len(h.d.Store().Clients()) != 0 {
		t.Fatal("invalid approval created a client")
	}
	out, err := h.approve(map[string]any{
		"request_id": id, "name": "Mixed", "access": map[string]string{"mail": "read_only", "contacts": "full"},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := h.d.Store().Clients()[0]
	if client.ID != out["client_id"] || client.Access(identity.Mail) != identity.AccessReadOnly || client.Access(identity.Contacts) != identity.AccessFull {
		t.Fatalf("approval lost access levels: %+v", client)
	}
}

// finish follows the consent page to the client's redirect URI.
func (h *harness) finish(id string) url.Values {
	h.t.Helper()
	path := pathConsent + "?id=" + url.QueryEscape(id)
	for range 4 {
		resp, body := h.get(path)
		if resp.StatusCode != http.StatusFound {
			h.t.Fatalf("GET %s: %d %s", path, resp.StatusCode, body)
		}
		location := resp.Header.Get("Location")
		if strings.HasPrefix(location, testRedirect) {
			parsed, _ := url.Parse(location)
			return parsed.Query()
		}
		path = location
	}
	h.t.Fatal("too many redirects")
	return nil
}

func (h *harness) codeFor(clientID string, grants ...string) (code, verifier, footbridgeClient string) {
	h.t.Helper()
	verifier, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(clientID, challenge))
	out, err := h.approve(map[string]any{"request_id": id, "name": "OAuth connection", "grants": grants})
	if err != nil {
		h.t.Fatal(err)
	}
	result := h.finish(id)
	if result.Get("state") != "state-123" || result.Get("iss") != h.origin || result.Get("code") == "" {
		h.t.Fatalf("callback: %v", result)
	}
	return result.Get("code"), verifier, out["client_id"].(string)
}

func (h *harness) exchange(clientID, code, verifier string) (*http.Response, map[string]any) {
	h.t.Helper()
	return h.postForm(pathToken, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"redirect_uri":  {testRedirect},
		"code_verifier": {verifier},
		"resource":      {h.origin + "/mcp"},
	})
}

func (h *harness) refresh(clientID, token string) (*http.Response, map[string]any) {
	h.t.Helper()
	return h.postForm(pathToken, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {token},
		"resource":      {h.origin + "/mcp"},
	})
}

type tokens struct{ access, refresh string }

func (h *harness) connect(grants ...string) (clientID string, tok tokens, footbridgeClient string) {
	h.t.Helper()
	clientID = h.publicClient()
	code, verifier, footbridgeClient := h.codeFor(clientID, grants...)
	resp, out := h.exchange(clientID, code, verifier)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("token: %d %v", resp.StatusCode, out)
	}
	access, _ := out["access_token"].(string)
	refresh, _ := out["refresh_token"].(string)
	if access == "" || refresh == "" || out["token_type"] != "Bearer" {
		h.t.Fatalf("token response: %v", out)
	}
	if _, ok := out["id_token"]; ok {
		h.t.Fatalf("token response includes an ID token: %v", out)
	}
	return clientID, tokens{access, refresh}, footbridgeClient
}

// mcpStatus sends an initialize request with a bearer token.
func (h *harness) mcpStatus(token, host string) int {
	h.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	req, _ := http.NewRequest(http.MethodPost, h.origin+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if host != "" {
		req.Host = host
	}
	resp, _ := h.do(req)
	return resp.StatusCode
}

func TestSDKClientEndToEnd(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var approvedClient string
	fetcher := func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		authURL, err := url.Parse(args.URL)
		if err != nil {
			return nil, err
		}
		if got := authURL.Query().Get("resource"); got != h.origin+"/mcp" {
			return nil, fmt.Errorf("authorization request resource = %q", got)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, args.URL, nil)
		resp, err := h.http.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		consent, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || consent.Path != pathConsent {
			return nil, fmt.Errorf("authorize: %d %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		id := consent.Query().Get("id")
		pending := h.s.pendingViews()
		if len(pending) != 1 || pending[0].ID != id || pending[0].ClientName != "SDK Test" || pending[0].RedirectHost != "127.0.0.1" {
			return nil, fmt.Errorf("pending = %+v", pending)
		}
		out, err := h.approve(map[string]any{"request_id": id, "name": "SDK client", "grants": []string{"contacts"}})
		if err != nil {
			return nil, err
		}
		approvedClient = out["client_id"].(string)
		result := h.finish(id)
		return &auth.AuthorizationResult{Code: result.Get("code"), State: result.Get("state"), Iss: result.Get("iss")}, nil
	}
	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName:              "SDK Test",
			RedirectURIs:            []string{testRedirect},
			TokenEndpointAuthMethod: "none",
			GrantTypes:              []string{"authorization_code", "refresh_token"},
		}},
		RedirectURL:              testRedirect,
		AuthorizationCodeFetcher: fetcher,
		RequestRefreshToken:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "oauth-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.origin + "/mcp", OAuthHandler: handler}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, "contacts_search") || slices.Contains(names, "mail_search_messages") {
		t.Fatalf("tools reflect the linked client's grants: %v", names)
	}
	if approvedClient == "" {
		t.Fatal("approval did not run")
	}
	connections, err := h.s.opConnections(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	list := connections.(map[string]any)["connections"].([]ConnectionView)
	if len(list) != 1 || list[0].ClientID != approvedClient || !list[0].Refreshable || list[0].Resource != h.origin+"/mcp" {
		t.Fatalf("connections = %+v", list)
	}
}

func TestTokenLifecycle(t *testing.T) {
	h := newHarness(t)
	clientID, tok, _ := h.connect("contacts")
	if status := h.mcpStatus(tok.access, ""); status != http.StatusOK {
		t.Fatalf("access token rejected: %d", status)
	}
	// Tokens are bound to the listener origin they were issued for.
	if status := h.mcpStatus(tok.access, "localhost:"+strings.Split(h.srv.Listener.Addr().String(), ":")[1]); status != http.StatusUnauthorized {
		t.Fatalf("token accepted for another origin: %d", status)
	}

	// Expiry, then refresh rotation.
	h.clock.advance(accessTokenTTL + time.Minute)
	if status := h.mcpStatus(tok.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("expired token accepted: %d", status)
	}
	resp, out := h.refresh(clientID, tok.refresh)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh: %d %v", resp.StatusCode, out)
	}
	if _, ok := out["id_token"]; ok {
		t.Fatalf("refresh response includes an ID token: %v", out)
	}
	rotated := tokens{out["access_token"].(string), out["refresh_token"].(string)}
	if rotated.refresh == tok.refresh {
		t.Fatal("refresh token was not rotated")
	}
	if status := h.mcpStatus(rotated.access, ""); status != http.StatusOK {
		t.Fatalf("refreshed token rejected: %d", status)
	}

	// Reusing a consumed refresh token revokes the whole connection.
	resp, out = h.refresh(clientID, tok.refresh)
	if resp.StatusCode != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("refresh reuse: %d %v", resp.StatusCode, out)
	}
	if status := h.mcpStatus(rotated.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("connection survived refresh reuse: %d", status)
	}
	if resp, _ := h.refresh(clientID, rotated.refresh); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh after revocation: %d", resp.StatusCode)
	}
}

func TestCodeReplayRevokesConnection(t *testing.T) {
	h := newHarness(t)
	clientID := h.publicClient()
	code, verifier, _ := h.codeFor(clientID, "contacts")
	resp, out := h.exchange(clientID, code, verifier)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token: %d %v", resp.StatusCode, out)
	}
	access := out["access_token"].(string)
	resp, out = h.exchange(clientID, code, verifier)
	if resp.StatusCode != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("code replay: %d %v", resp.StatusCode, out)
	}
	if status := h.mcpStatus(access, ""); status != http.StatusUnauthorized {
		t.Fatalf("connection survived code replay: %d", status)
	}
}

func TestPKCEAndResourceRequired(t *testing.T) {
	h := newHarness(t)
	clientID := h.publicClient()
	verifier, challenge := pkce()

	params := h.authorizeParams(clientID, challenge)
	params.Del("code_challenge")
	params.Del("code_challenge_method")
	if got := h.authorizeError(params); got.Get("error") != "invalid_request" || got.Get("state") != "state-123" {
		t.Fatalf("missing PKCE: %v", got)
	}
	params = h.authorizeParams(clientID, verifier)
	params.Set("code_challenge_method", "plain")
	if got := h.authorizeError(params); got.Get("error") != "invalid_request" {
		t.Fatalf("plain PKCE: %v", got)
	}
	params = h.authorizeParams(clientID, challenge)
	params.Set("resource", "https://elsewhere.example/mcp")
	if got := h.authorizeError(params); got.Get("error") != "invalid_target" {
		t.Fatalf("foreign resource: %v", got)
	}
	params = h.authorizeParams(clientID, challenge)
	params.Set("prompt", "none")
	if got := h.authorizeError(params); got.Get("error") != "login_required" {
		t.Fatalf("prompt=none: %v", got)
	}

	// An unregistered redirect URI is never redirected to.
	params = h.authorizeParams(clientID, challenge)
	params.Set("redirect_uri", "https://attacker.example/cb")
	resp, _ := h.get(pathAuthorize + "?" + params.Encode())
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
		t.Fatalf("unregistered redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// A wrong verifier or resource fails at the token endpoint.
	code, verifier, _ := h.codeFor(clientID, "contacts")
	other, _ := pkce()
	if resp, out := h.exchange(clientID, code, other); resp.StatusCode != http.StatusBadRequest || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", resp.StatusCode, out)
	}
	resp, out := h.postForm(pathToken, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"redirect_uri": {testRedirect}, "code_verifier": {verifier}, "resource": {"https://elsewhere.example/mcp"},
	})
	if resp.StatusCode != http.StatusBadRequest || out["error"] != "invalid_target" {
		t.Fatalf("token resource: %d %v", resp.StatusCode, out)
	}
}

func TestDenyAndPendingState(t *testing.T) {
	h := newHarness(t)
	clientID := h.publicClient()
	_, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(clientID, challenge))

	// Before a decision the consent page shows the match code and waits.
	resp, body := h.get(pathConsent + "?id=" + url.QueryEscape(id))
	pending := h.s.pendingViews()
	if resp.StatusCode != http.StatusOK || len(pending) != 1 || !strings.Contains(string(body), pending[0].MatchCode) {
		t.Fatalf("consent page: %d pending=%+v", resp.StatusCode, pending)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("consent CSP = %q", csp)
	}
	resp, _ = h.get(pathCallback + "?id=" + url.QueryEscape(id))
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), pathConsent) {
		t.Fatalf("callback before approval: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	raw, _ := json.Marshal(map[string]any{"request_id": id})
	if _, err := h.s.opDeny(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	result := h.finish(id)
	if result.Get("error") != "access_denied" || result.Get("state") != "state-123" || result.Get("code") != "" || result.Get("iss") != h.origin {
		t.Fatalf("denied callback: %v", result)
	}
	if _, err := h.approve(map[string]any{"request_id": id, "name": "late"}); err == nil {
		t.Fatal("approved a denied request")
	}
	if len(h.d.Store().Clients()) != 0 {
		t.Fatal("denial created a client")
	}
}

func TestClientCredentialChangesEndConnections(t *testing.T) {
	h := newHarness(t)
	store := h.d.Store()

	clientID, tok, footbridge := h.connect("contacts")
	if _, err := store.RotateCredential(footbridge); err != nil {
		t.Fatal(err)
	}
	if status := h.mcpStatus(tok.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("token survived key rotation: %d", status)
	}
	if resp, _ := h.refresh(clientID, tok.refresh); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh survived key rotation: %d", resp.StatusCode)
	}

	_, tok, footbridge = h.connect("contacts")
	if err := store.RevokeCredential(footbridge); err != nil {
		t.Fatal(err)
	}
	if status := h.mcpStatus(tok.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("token survived revocation: %d", status)
	}
	h.s.AuthorizationChanged()
	if h.s.Status().Connections != 0 {
		t.Fatalf("connections after revocation = %d", h.s.Status().Connections)
	}

	// A revoked client cannot be linked; grants cannot ride along with a link.
	verifierClient := h.publicClient()
	_, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(verifierClient, challenge))
	if _, err := h.approve(map[string]any{"request_id": id, "client_id": footbridge}); err == nil {
		t.Fatal("linked a revoked client")
	}
	active, _, err := store.CreateClient("Existing")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.approve(map[string]any{"request_id": id, "client_id": active.ID, "grants": []string{"mail"}}); err == nil {
		t.Fatal("grants were accepted while linking an existing client")
	}
	out, err := h.approve(map[string]any{"request_id": id, "client_id": active.ID})
	if err != nil || out["created"] != false {
		t.Fatalf("link existing: %v %v", out, err)
	}
}

// control drives the daemon's control channel, which runs the registered
// authorization hooks exactly as the app does.
func (h *harness) control(op string, params any) map[string]any {
	h.t.Helper()
	requests, requestWriter := io.Pipe()
	responses, responseWriter := io.Pipe()
	go func() {
		_ = h.d.ServeControl(context.Background(), requests, responseWriter)
		responseWriter.Close()
	}()
	defer requestWriter.Close()
	line, _ := json.Marshal(map[string]any{"id": 1, "op": op, "params": params})
	if _, err := requestWriter.Write(append(line, '\n')); err != nil {
		h.t.Fatal(err)
	}
	scanner := bufio.NewScanner(responses)
	for scanner.Scan() {
		var message map[string]any
		if json.Unmarshal(scanner.Bytes(), &message) == nil && message["id"] != nil {
			if message["ok"] != true {
				h.t.Fatalf("%s: %v", op, message)
			}
			go func() { _, _ = io.Copy(io.Discard, responses) }()
			return message
		}
	}
	h.t.Fatalf("%s: no response", op)
	return nil
}

func TestClientRevocationAndDeletionHooks(t *testing.T) {
	h := newHarness(t)
	_, tok, footbridge := h.connect("contacts")

	// An approved but unredeemed code for the same client.
	pendingClient := h.publicClient()
	verifier, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(pendingClient, challenge))
	if _, err := h.approve(map[string]any{"request_id": id, "client_id": footbridge}); err != nil {
		t.Fatal(err)
	}
	code := h.finish(id).Get("code")

	h.control("clients.revoke", map[string]any{"id": footbridge})
	if h.s.Status().Connections != 0 {
		t.Fatal("connection survived client revocation")
	}
	if status := h.mcpStatus(tok.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("token survived revocation: %d", status)
	}
	h.control("clients.delete", map[string]any{"id": footbridge})
	h.s.mu.Lock()
	codes := len(h.s.codes)
	h.s.mu.Unlock()
	if codes != 0 {
		t.Fatal("authorization code survived client deletion")
	}
	if resp, out := h.exchange(pendingClient, code, verifier); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("exchange after deletion: %d %v", resp.StatusCode, out)
	}
}

func TestRevocationEndpoint(t *testing.T) {
	h := newHarness(t)
	clientID, tok, _ := h.connect("contacts")
	other := h.publicClient()
	resp, _ := h.postForm(pathRevoke, url.Values{"token": {tok.refresh}, "client_id": {other}})
	if resp.StatusCode == http.StatusOK && h.mcpStatus(tok.access, "") != http.StatusOK {
		t.Fatal("another client revoked the connection")
	}
	resp, out := h.postForm(pathRevoke, url.Values{"token": {tok.refresh}, "client_id": {clientID}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: %d %v", resp.StatusCode, out)
	}
	if status := h.mcpStatus(tok.access, ""); status != http.StatusUnauthorized {
		t.Fatalf("token survived revocation: %d", status)
	}
}

func TestNewConnectionsSwitch(t *testing.T) {
	h := newHarness(t)
	clientID := h.publicClient()
	_, challenge := pkce()
	id := h.startAuthorize(h.authorizeParams(clientID, challenge))

	raw, _ := json.Marshal(map[string]any{"allow_new": false})
	if _, err := h.s.opSetSettings(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if len(h.s.pendingViews()) != 0 {
		t.Fatal("pending request survived turning new connections off")
	}
	if _, err := h.approve(map[string]any{"request_id": id, "name": "late"}); err == nil {
		t.Fatal("approved after new connections were turned off")
	}
	if resp, out := h.register(map[string]any{"redirect_uris": []string{testRedirect}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("registration while off: %d %v", resp.StatusCode, out)
	}
	if got := h.authorizeError(h.authorizeParams(clientID, challenge)); got.Get("error") != "access_denied" {
		t.Fatalf("authorize while off: %v", got)
	}
}

func TestRegistrationValidation(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name     string
		metadata map[string]any
		want     int
	}{
		{"remote http", map[string]any{"redirect_uris": []string{"http://example.com/cb"}}, http.StatusBadRequest},
		{"javascript", map[string]any{"redirect_uris": []string{"javascript:alert(1)"}}, http.StatusBadRequest},
		{"fragment", map[string]any{"redirect_uris": []string{"https://app.example/cb#x"}}, http.StatusBadRequest},
		{"none", map[string]any{"redirect_uris": []string{}}, http.StatusBadRequest},
		{"control name", map[string]any{"redirect_uris": []string{testRedirect}, "client_name": "bad\u0007name"}, http.StatusBadRequest},
		{"implicit grant", map[string]any{"redirect_uris": []string{testRedirect}, "grant_types": []string{"implicit"}}, http.StatusBadRequest},
		{"private scheme", map[string]any{"redirect_uris": []string{"com.example.app:/oauth"}, "token_endpoint_auth_method": "none"}, http.StatusCreated},
		{"confidential", map[string]any{"redirect_uris": []string{"https://app.example/cb"}}, http.StatusCreated},
	}
	for _, tc := range cases {
		resp, out := h.register(tc.metadata)
		if resp.StatusCode != tc.want {
			t.Errorf("%s: %d %v", tc.name, resp.StatusCode, out)
		}
		if tc.name == "confidential" && (out["client_secret"] == nil || out["token_endpoint_auth_method"] != "client_secret_basic") {
			t.Errorf("confidential registration: %v", out)
		}
	}
}

func TestMetadataAndHostGuard(t *testing.T) {
	h := newHarness(t)
	resp, body := h.get(pathASMeta)
	var meta authServerMetadata
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &meta) != nil {
		t.Fatalf("metadata: %d %s", resp.StatusCode, body)
	}
	if meta.Issuer != h.origin || meta.TokenEndpoint != h.origin+pathToken || !slices.Equal(meta.CodeChallengeMethodsSupported, []string{"S256"}) {
		t.Fatalf("metadata = %+v", meta)
	}
	resp, body = h.get(pathPRMMCP)
	var prm protectedResourceMetadata
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &prm) != nil || prm.Resource != h.origin+"/mcp" {
		t.Fatalf("resource metadata: %d %s", resp.StatusCode, body)
	}

	req, _ := http.NewRequest(http.MethodGet, h.origin+pathASMeta, nil)
	req.Host = "rebind.attacker.example"
	if resp, _ := h.do(req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host: %d", resp.StatusCode)
	}

	// Unauthenticated MCP requests advertise the resource metadata.
	req, _ = http.NewRequest(http.MethodPost, h.origin+"/mcp", strings.NewReader("{}"))
	resp, _ = h.do(req)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), h.origin+pathPRMMCP) {
		t.Fatalf("challenge: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}
