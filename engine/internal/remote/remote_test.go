package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/oauth"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

const testDomain = "footbridge.example-tailnet.ts.net"

type emptyBridge struct{}

func (emptyBridge) Call(_ context.Context, _ string, _ any, out any, _ ...native.Option) error {
	return json.Unmarshal([]byte(`{"items":[],"has_more":false}`), out)
}

// fakeProvider stands in for the remote provider. Each node it creates
// reports states pushed by the test; the "public" listener is a loopback
// TCP listener so requests travel through the real HTTP stack.
type fakeProvider struct {
	mu        sync.Mutex
	nodes     []*fakeNode
	initial   nodeState
	info      nodeInfo
	infoErr   error
	certErr   error
	logouts   int
	listeners []net.Listener
	// client is the address the provider reports for public connections.
	client netip.AddrPort
}

// funnelListener wraps accepted connections the way the provider does,
// reporting the public client's address alongside the relay connection.
type funnelListener struct {
	net.Listener
	p *fakeProvider
}

func (l funnelListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.p.mu.Lock()
	src := l.p.client
	l.p.mu.Unlock()
	return &ipn.FunnelConn{Conn: c, Src: src}, nil
}

type fakeNode struct {
	p       *fakeProvider
	opts    nodeOptions
	states  chan nodeState
	mu      sync.Mutex
	started bool
	closed  bool
}

func (p *fakeProvider) factory(opts nodeOptions) (node, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := &fakeNode{p: p, opts: opts, states: make(chan nodeState, 16)}
	if p.initial.State != "" {
		n.states <- p.initial
	}
	p.nodes = append(p.nodes, n)
	return n, nil
}

func (p *fakeProvider) latest() *fakeNode {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.nodes) == 0 {
		return nil
	}
	return p.nodes[len(p.nodes)-1]
}

func (p *fakeProvider) push(t *testing.T, st nodeState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for p.latest() == nil {
		if time.Now().After(deadline) {
			t.Fatal("no provider node was created")
		}
		time.Sleep(5 * time.Millisecond)
	}
	p.latest().states <- st
}

func (p *fakeProvider) pushAfter(t *testing.T, previous *fakeNode, st nodeState) *fakeNode {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if latest := p.latest(); latest != nil && latest != previous {
			latest.states <- st
			return latest
		}
		if time.Now().After(deadline) {
			t.Fatal("new provider node was not created")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *fakeProvider) set(fn func(p *fakeProvider)) {
	p.mu.Lock()
	fn(p)
	p.mu.Unlock()
}

func (p *fakeProvider) listenerAddr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listeners[len(p.listeners)-1].Addr().String()
}

func (p *fakeProvider) listenerCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.listeners)
}

func (n *fakeNode) Start() error {
	n.mu.Lock()
	n.started = true
	n.mu.Unlock()
	return nil
}

func (n *fakeNode) Watch(ctx context.Context, fn func(nodeState)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case st := <-n.states:
			fn(st)
		}
	}
}

func (n *fakeNode) Info(context.Context) (nodeInfo, error) {
	n.p.mu.Lock()
	defer n.p.mu.Unlock()
	return n.p.info, n.p.infoErr
}

func (n *fakeNode) WarmCertificate(_ context.Context, domain string) error {
	n.p.mu.Lock()
	defer n.p.mu.Unlock()
	if domain != testDomain {
		return errors.New("unexpected domain")
	}
	return n.p.certErr
}

func (n *fakeNode) ListenFunnel(context.Context) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	n.p.mu.Lock()
	n.p.listeners = append(n.p.listeners, ln)
	n.p.mu.Unlock()
	return funnelListener{Listener: ln, p: n.p}, nil
}

func (n *fakeNode) Logout(context.Context) error {
	n.p.mu.Lock()
	n.p.logouts++
	n.p.mu.Unlock()
	return nil
}

func (n *fakeNode) Close() error {
	n.mu.Lock()
	n.closed = true
	n.mu.Unlock()
	return nil
}

func (n *fakeNode) isClosed() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.closed
}

type harness struct {
	t   *testing.T
	d   *daemon.Daemon
	s   *Service
	p   *fakeProvider
	dir string
}

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, seal.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// newHarness opens an engine with remote access registered. seed edits the
// configuration saved by an earlier launch; signedIn records that the device
// completed sign-in during an earlier launch.
func newHarness(t *testing.T, seed func(*daemon.Config), signedIn bool) *harness {
	t.Helper()
	return newHarnessWith(t, seed, signedIn, nil)
}

// newHarnessWith also lets the test register more engine subsystems before
// the engine starts.
func newHarnessWith(t *testing.T, seed func(*daemon.Config), signedIn bool, extra func(*daemon.Daemon)) *harness {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "support")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Save the earlier launch's configuration with a free loopback port.
	d, err := daemon.Open(daemon.Options{SupportDir: dir, Bridge: emptyBridge{}, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	config := d.Config()
	d.Close()
	config.LocalPort = freePort(t)
	if seed != nil {
		seed(&config)
	}
	raw, _ := json.Marshal(config)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if signedIn {
		if err := os.MkdirAll(filepath.Join(dir, "remote"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeAtomic(filepath.Join(dir, "remote", "signed-in"), []byte("1\n")); err != nil {
			t.Fatal(err)
		}
	}

	d, err = daemon.Open(daemon.Options{SupportDir: dir, Bridge: emptyBridge{}, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Sealer().Unlock(testKey(t)); err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{info: nodeInfo{Domain: testDomain + "."}, client: netip.MustParseAddrPort("203.0.113.9:50000")}
	s := New(d)
	s.newNode = p.factory
	s.retry = 50 * time.Millisecond
	Register(d, s)
	if extra != nil {
		extra(d)
	}
	if err := d.Start(context.Background()); err != nil {
		d.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return &harness{t: t, d: d, s: s, p: p, dir: dir}
}

func (h *harness) set(params map[string]any) Status {
	h.t.Helper()
	raw, _ := json.Marshal(params)
	out, err := h.s.opSet(context.Background(), raw)
	if err != nil {
		h.t.Fatalf("remote.set: %v", err)
	}
	return out.(Status)
}

func (h *harness) waitState(want string) Status {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status := h.s.Status()
		if status.State == want {
			return status
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("state is %q (%s %s), want %q", status.State, status.Problem, status.Message, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) goOnline() Status {
	h.t.Helper()
	h.set(map[string]any{"enabled": true})
	h.p.push(h.t, nodeState{State: "Running"})
	return h.waitState(StateOnline)
}

// post sends an MCP initialize request to the public listener with the
// given Host header.
func (h *harness) post(host, key string) int {
	h.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	req, _ := http.NewRequest(http.MethodPost, "http://"+h.p.listenerAddr()+"/mcp", strings.NewReader(body))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	// A new connection per request lets tests change the reported client.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestOffByDefault(t *testing.T) {
	h := newHarness(t, nil, false)
	status := h.s.Status()
	if status.State != StateOff || status.Enabled || status.AutoStart || status.SignedIn || status.HasIdentity {
		t.Fatalf("unexpected default status %+v", status)
	}
	if status.Hostname != "footbridge" {
		t.Fatalf("hostname %q", status.Hostname)
	}
	if h.p.latest() != nil {
		t.Fatal("a provider node started while remote access was off")
	}
}

func TestLaunchRunsOnlyWithAutoStartAfterSignIn(t *testing.T) {
	seed := func(enabled, autoStart bool) func(*daemon.Config) {
		return func(c *daemon.Config) { c.Remote.Enabled, c.Remote.AutoStart = enabled, autoStart }
	}
	// Enabled at the last shutdown, but auto-start is off: stays off.
	h := newHarness(t, seed(true, false), true)
	if h.d.Config().Remote.Enabled || h.s.Status().State != StateOff || h.p.latest() != nil {
		t.Fatalf("remote access resumed without auto-start: %+v", h.s.Status())
	}
	// Auto-start without a completed sign-in: stays off.
	h = newHarness(t, seed(false, true), false)
	if h.d.Config().Remote.Enabled || h.p.latest() != nil {
		t.Fatal("remote access auto-started before the device ever signed in")
	}
	// Auto-start after sign-in: starts.
	h = newHarness(t, seed(false, true), true)
	if !h.d.Config().Remote.Enabled {
		t.Fatal("auto-start did not enable remote access")
	}
	h.p.push(t, nodeState{State: "Running"})
	h.waitState(StateOnline)
}

func TestSignInFlowPublishesEndpoint(t *testing.T) {
	h := newHarness(t, nil, false)
	h.set(map[string]any{"enabled": true})
	const authURL = "https://login.example.test/a/0123456789"
	h.p.push(t, nodeState{State: "NeedsLogin", AuthURL: authURL})
	status := h.waitState(StateNeedsLogin)
	if status.AuthURL != authURL || status.URL != "" {
		t.Fatalf("needs_login status %+v", status)
	}
	if status.SignedIn {
		t.Fatal("signed in before approval")
	}
	h.p.push(t, nodeState{State: "Running"})
	status = h.waitState(StateOnline)
	if status.URL != "https://"+testDomain+"/mcp" || status.AuthURL != "" {
		t.Fatalf("online status %+v", status)
	}
	if !status.SignedIn {
		t.Fatal("sign-in was not recorded")
	}
	if n := h.p.latest(); n.opts.Hostname != "footbridge" || n.opts.Dir != filepath.Join(h.dir, "remote", "node") {
		t.Fatalf("node options %+v", n.opts)
	}
}

func TestPublicEndpointRequiresClientCredentials(t *testing.T) {
	h := newHarness(t, nil, false)
	if err := h.d.Store().SetIntegrationEnabled(identity.Contacts, true); err != nil {
		t.Fatal(err)
	}
	_, key, err := h.d.Store().CreateClient("Remote test")
	if err != nil {
		t.Fatal(err)
	}
	h.goOnline()
	if code := h.post(testDomain, ""); code != http.StatusUnauthorized {
		t.Fatalf("no credential: %d", code)
	}
	if code := h.post(testDomain, key); code != http.StatusOK {
		t.Fatalf("valid credential: %d", code)
	}
	if code := h.post(testDomain+":443", key); code != http.StatusOK {
		t.Fatalf("valid credential with explicit port: %d", code)
	}
	// Loopback names are never genuine on the public listener.
	for _, host := range []string{"localhost", "127.0.0.1", "evil.example.com"} {
		if code := h.post(host, key); code != http.StatusForbidden {
			t.Fatalf("host %q: %d", host, code)
		}
	}
}

// OAuth clients discover the authorization server from the public origin
// they connected to, never from a loopback address.
func TestPublicOAuthDiscoveryUsesPublicOrigin(t *testing.T) {
	h := newHarnessWith(t, nil, false, func(d *daemon.Daemon) {
		server, err := oauth.New(oauth.Options{Path: filepath.Join(d.SupportDir(), "oauth.db"), Identity: d.Store(), Now: d.Now})
		if err != nil {
			t.Fatal(err)
		}
		oauth.Register(d, server)
	})
	h.goOnline()
	origin := "https://" + testDomain
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(path string) (*http.Response, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "http://"+h.p.listenerAddr()+path, nil)
		req.Host = testDomain
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp, body
	}

	req, _ := http.NewRequest(http.MethodPost, "http://"+h.p.listenerAddr()+"/mcp", strings.NewReader(`{}`))
	req.Host = testDomain
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	challenge := resp.Header.Get("WWW-Authenticate")
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(challenge, origin+"/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("challenge %d %q", resp.StatusCode, challenge)
	}

	resp, prm := get("/.well-known/oauth-protected-resource/mcp")
	servers, _ := prm["authorization_servers"].([]any)
	if resp.StatusCode != http.StatusOK || prm["resource"] != origin+"/mcp" || len(servers) != 1 || servers[0] != origin {
		t.Fatalf("protected resource metadata %d %+v", resp.StatusCode, prm)
	}
	resp, as := get("/.well-known/oauth-authorization-server")
	if resp.StatusCode != http.StatusOK || as["issuer"] != origin || !strings.HasPrefix(fmt.Sprint(as["authorization_endpoint"]), origin+"/") {
		t.Fatalf("authorization server metadata %d %+v", resp.StatusCode, as)
	}
}

func TestRepeatedAuthFailuresAreThrottled(t *testing.T) {
	h := newHarness(t, nil, false)
	h.goOnline()
	for i := 0; i < 10; i++ {
		if code := h.post(testDomain, "yk_wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	if code := h.post(testDomain, "yk_wrong"); code != http.StatusTooManyRequests {
		t.Fatalf("after repeated failures: %d", code)
	}
	// Throttling follows the reported client, not every public visitor.
	h.p.set(func(p *fakeProvider) { p.client = netip.MustParseAddrPort("198.51.100.7:40000") })
	if code := h.post(testDomain, "yk_wrong"); code != http.StatusUnauthorized {
		t.Fatalf("another client was throttled: %d", code)
	}
}

func TestBlockedUntilProviderAllowsFunnel(t *testing.T) {
	h := newHarness(t, nil, false)
	h.p.set(func(p *fakeProvider) { p.info.Problem = problemFunnelNotAllowed })
	h.set(map[string]any{"enabled": true})
	h.p.push(t, nodeState{State: "Running"})
	status := h.waitState(StateBlocked)
	if status.Problem != problemFunnelNotAllowed || status.Message == "" || status.URL != "" {
		t.Fatalf("blocked status %+v", status)
	}
	h.p.set(func(p *fakeProvider) { p.info.Problem = "" })
	h.p.push(t, nodeState{State: "Running", SelfChanged: true})
	h.waitState(StateOnline)
}

func TestCertificateFailureRetries(t *testing.T) {
	h := newHarness(t, nil, false)
	h.p.set(func(p *fakeProvider) { p.certErr = errors.New("rate limited") })
	h.set(map[string]any{"enabled": true})
	h.p.push(t, nodeState{State: "Running"})
	if status := h.waitState(StateBlocked); status.Problem != problemCertificate {
		t.Fatalf("status %+v", status)
	}
	h.p.set(func(p *fakeProvider) { p.certErr = nil })
	h.waitState(StateOnline)
}

func TestReconnectKeepsEndpoint(t *testing.T) {
	h := newHarness(t, nil, false)
	online := h.goOnline()
	h.p.push(t, nodeState{State: "Starting"})
	status := h.waitState(StateReconnecting)
	if status.URL != online.URL {
		t.Fatalf("reconnecting status %+v", status)
	}
	h.p.push(t, nodeState{State: "Running"})
	h.waitState(StateOnline)
	if n := h.p.listenerCount(); n != 1 {
		t.Fatalf("reconnect reopened the listener %d times", n)
	}
}

func TestDisableStopsForwarding(t *testing.T) {
	h := newHarness(t, nil, false)
	h.goOnline()
	addr := h.p.listenerAddr()
	n := h.p.latest()
	h.set(map[string]any{"enabled": false})
	h.waitState(StateOff)
	if !n.isClosed() {
		t.Fatal("provider node still open after disabling")
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("public listener still accepting after disabling")
	}
	// Re-enabling creates a fresh node.
	h.set(map[string]any{"enabled": true})
	newNode := h.p.pushAfter(t, n, nodeState{State: "Running"})
	h.waitState(StateOnline)
	if newNode == n {
		t.Fatal("node was reused")
	}
}

func TestLogoutByProviderStopsForwarding(t *testing.T) {
	h := newHarness(t, nil, false)
	h.goOnline()
	addr := h.p.listenerAddr()
	h.p.push(t, nodeState{State: "NeedsLogin"})
	h.waitState(StateNeedsLogin)
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("public listener still accepting after the provider signed out")
	}
}

func TestEngineShutdownKeepsPreference(t *testing.T) {
	h := newHarness(t, nil, false)
	h.set(map[string]any{"auto_start": true})
	h.goOnline()
	n := h.p.latest()
	if err := h.d.Close(); err != nil {
		t.Fatal(err)
	}
	if !n.isClosed() {
		t.Fatal("node not closed at shutdown")
	}
	if config := h.d.Config(); !config.Remote.Enabled || !config.Remote.AutoStart {
		t.Fatalf("shutdown changed preferences: %+v", config.Remote)
	}
}

func TestHostnameChangeRestarts(t *testing.T) {
	h := newHarness(t, nil, false)
	h.goOnline()
	first := h.p.latest()
	h.set(map[string]any{"hostname": "Studio-Mac"})
	deadline := time.Now().Add(5 * time.Second)
	for h.p.latest() == first {
		if time.Now().After(deadline) {
			t.Fatal("hostname change did not restart the node")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !first.isClosed() || h.p.latest().opts.Hostname != "studio-mac" {
		t.Fatalf("restart: closed=%v hostname=%q", first.isClosed(), h.p.latest().opts.Hostname)
	}
}

func TestForgetSignsOutAndDeletesIdentity(t *testing.T) {
	h := newHarness(t, nil, false)
	h.set(map[string]any{"auto_start": true})
	h.goOnline()
	// Simulate the provider persisting the device identity.
	store := newSealedStore(h.s.statePath(), h.d.Sealer())
	if err := store.WriteState("_machinekey", []byte("secret-machine-key")); err != nil {
		t.Fatal(err)
	}
	h.p.set(func(p *fakeProvider) { p.initial = nodeState{State: "Running"} })
	if _, err := h.s.opForget(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("forget without confirmation succeeded")
	}
	out, err := h.s.opForget(context.Background(), json.RawMessage(`{"confirm":true}`))
	if err != nil {
		t.Fatal(err)
	}
	result := out.(map[string]any)
	h.p.mu.Lock()
	logouts := h.p.logouts
	h.p.mu.Unlock()
	if result["had_identity"] != true || result["was_signed_in"] != true || result["logged_out"] != true || logouts != 1 {
		t.Fatalf("forget result %+v logouts=%d", result, logouts)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "remote")); !os.IsNotExist(err) {
		t.Fatalf("remote directory still present: %v", err)
	}
	status := h.s.Status()
	if status.State != StateOff || status.Enabled || status.AutoStart || status.SignedIn || status.HasIdentity {
		t.Fatalf("status after forget %+v", status)
	}
}

func TestForgetBeforeSignInSkipsProviderSignOut(t *testing.T) {
	h := newHarness(t, nil, false)
	h.set(map[string]any{"enabled": true})
	h.p.push(t, nodeState{State: "NeedsLogin", AuthURL: "https://login.example.test/a/1"})
	h.waitState(StateNeedsLogin)
	store := newSealedStore(h.s.statePath(), h.d.Sealer())
	if err := store.WriteState("_machinekey", []byte("unused-machine-key")); err != nil {
		t.Fatal(err)
	}
	out, err := h.s.opForget(context.Background(), json.RawMessage(`{"confirm":true}`))
	if err != nil {
		t.Fatal(err)
	}
	result := out.(map[string]any)
	h.p.mu.Lock()
	logouts := h.p.logouts
	h.p.mu.Unlock()
	if result["had_identity"] != true || result["was_signed_in"] != false || logouts != 0 {
		t.Fatalf("forget result %+v logouts=%d", result, logouts)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "remote")); !os.IsNotExist(err) {
		t.Fatalf("remote directory still present: %v", err)
	}
}

func TestForgetWithoutIdentity(t *testing.T) {
	h := newHarness(t, nil, false)
	out, err := h.s.opForget(context.Background(), json.RawMessage(`{"confirm":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if result := out.(map[string]any); result["had_identity"] != false || h.p.latest() != nil {
		t.Fatalf("forget result %+v", result)
	}
}

func TestSealedStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sealed")
	locked := &seal.Sealer{}
	if err := newSealedStore(path, locked).WriteState("k", []byte("v")); err == nil {
		t.Fatal("wrote state while the sealer was locked")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a failed write left a file behind")
	}

	sealer := &seal.Sealer{}
	if err := sealer.Unlock(testKey(t)); err != nil {
		t.Fatal(err)
	}
	store := newSealedStore(path, sealer)
	if _, err := store.ReadState("missing"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("missing key: %v", err)
	}
	secret := []byte("node-private-key-material")
	if err := store.WriteState("_machinekey", secret); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteState("other", []byte("x")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, secret) || bytes.Contains(raw, []byte("_machinekey")) {
		t.Fatal("state file contains plaintext")
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v", info.Mode().Perm())
	}
	reopened := newSealedStore(path, sealer)
	got, err := reopened.ReadState("_machinekey")
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("round trip: %q %v", got, err)
	}
	if err := reopened.WriteState("_machinekey", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := newSealedStore(path, sealer).ReadState("_machinekey"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("deleted key: %v", err)
	}
	if got, _ := newSealedStore(path, sealer).ReadState("other"); string(got) != "x" {
		t.Fatalf("other key lost: %q", got)
	}
	if _, err := newSealedStore(path, locked).ReadState("other"); err == nil {
		t.Fatal("read existing state while the sealer was locked")
	}

	other := &seal.Sealer{}
	if err := other.Unlock(testKey(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := newSealedStore(path, other).ReadState("other"); err == nil {
		t.Fatal("state opened with a different key")
	}
}

func TestReportedSource(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if reportedSource(a).IsValid() {
		t.Fatal("ordinary connection produced a source address")
	}
	src := netip.MustParseAddrPort("[::ffff:203.0.113.9]:443")
	funnel := &ipn.FunnelConn{Conn: a, Src: src}
	want := netip.MustParseAddr("203.0.113.9")
	if got := reportedSource(funnel); got != want {
		t.Fatalf("funnel connection: %v", got)
	}
	if got := reportedSource(tls.Server(funnel, &tls.Config{})); got != want {
		t.Fatalf("TLS-wrapped funnel connection: %v", got)
	}
}

func TestNodeRequiresReleaseBuildTags(t *testing.T) {
	_, err := newTSNode(nodeOptions{Dir: t.TempDir()})
	if buildfeatures.HasLogTail || buildfeatures.HasNetLog {
		if !errors.Is(err, errTelemetryBuild) {
			t.Fatalf("telemetry build: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("release build: %v", err)
	}
}
