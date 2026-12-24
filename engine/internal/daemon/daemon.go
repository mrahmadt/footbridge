// Package daemon runs the Footbridge engine for the signed-in user: it owns
// the client store, the native bridge, the MCP listeners, and the background
// services, and it is administered only through a private control channel
// held by the menu-bar app.
package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/mcpserver"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/netpolicy"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	// maxConcurrentRequests bounds in-flight MCP requests per listener.
	maxConcurrentRequests = 32
	// maxConcurrentNative bounds simultaneous native-bridge processes.
	maxConcurrentNative = 6
	httpWriteTimeout    = 10 * time.Minute
)

// Options configure a daemon.
type Options struct {
	SupportDir string
	Bridge     native.Caller
	Version    string
	Now        func() time.Time
	// Logf receives operational diagnostics. Never pass secrets or content.
	Logf func(format string, args ...any)
	// LocalHost overrides the loopback bind address (tests only).
	LocalHost string
}

// Daemon is a running engine.
type Daemon struct {
	opts     Options
	lock     *os.File
	store    *identity.Store
	activity *activity
	registry *tools.Registry
	executor *tools.Executor
	apps     *appAvailability
	whatsapp *integrations.WhatsAppSend
	voice    *integrations.WhatsAppVoice
	mcp      *mcpserver.Server
	failures *netpolicy.FailureLimiter
	bridge   native.Caller
	sealer   *seal.Sealer

	mu            sync.Mutex
	config        Config
	local         *listenerSet
	network       *listenerSet
	routes        map[string]http.Handler
	downloads     linkSet[string]
	uploads       linkSet[integrations.UploadTarget]
	activeUploads atomic.Int32
	shares        *shareStore
	activeShares  atomic.Int32
	ops           map[string]OpHandler
	notify        func(event string, data any)
	controlActive bool
	locations     locationRequests
	services      []Service
	bearer        func(req *http.Request, token string) (identity.Principal, bool)
	metadataURL   func(req *http.Request) string
	closed        bool
	stopTick      chan struct{}
	networkErr    string

	applyMu         sync.Mutex
	statusProviders []statusProvider
	clientRemoved   []func(clientID string)
	authChanged     []func()
	configChanged   []func(old, updated Config)
}

// Service is a background subsystem started and stopped with the daemon.
type Service interface {
	Start(ctx context.Context) error
	Close() error
}

// Open prepares the engine without opening listeners.
func Open(opts Options) (*Daemon, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.LocalHost == "" {
		opts.LocalHost = "127.0.0.1"
	}
	if opts.Bridge == nil {
		return nil, errors.New("a native bridge is required")
	}
	if err := ensurePrivateDir(opts.SupportDir); err != nil {
		return nil, err
	}
	lock, err := lockSupportDir(opts.SupportDir)
	if err != nil {
		return nil, err
	}
	_ = os.RemoveAll(filepath.Join(opts.SupportDir, uploadDirName))
	d := &Daemon{opts: opts, lock: lock, routes: map[string]http.Handler{}, ops: map[string]OpHandler{}, notify: func(string, any) {}, stopTick: make(chan struct{}),
		bridge: newLimitedCaller(opts.Bridge, maxConcurrentNative), sealer: &seal.Sealer{}}
	fail := func(err error) (*Daemon, error) {
		lock.Close()
		return nil, err
	}
	if d.store, err = identity.OpenStore(filepath.Join(opts.SupportDir, "clients.json")); err != nil {
		return fail(err)
	}
	if d.config, err = loadConfig(filepath.Join(opts.SupportDir, "config.json")); err != nil {
		return fail(err)
	}
	if d.activity, err = openActivity(opts.SupportDir, opts.Now); err != nil {
		return fail(err)
	}
	if d.shares, err = openShareStore(filepath.Join(opts.SupportDir, shareFileName), opts.Now()); err != nil {
		return fail(err)
	}
	confirmation := make([]byte, 32)
	if _, err := rand.Read(confirmation); err != nil {
		return fail(err)
	}
	d.registry = tools.NewRegistry()
	d.whatsapp = integrations.NewWhatsAppSend(d.bridge, opts.Now)
	d.voice = integrations.NewWhatsAppVoice(d.bridge, func() string { return d.store.Settings().WhatsAppVoiceLanguage })
	integrations.Register(d.registry, integrations.Deps{
		Bridge:            d.bridge,
		Now:               opts.Now,
		ConfirmationKey:   confirmation,
		AttachmentFolders: d.attachmentFolders,
		DownloadLinks:     d,
		UploadLinks:       d,
		ShareLinks:        d,
		CurrentLocation:   d.currentLocation,
		WhatsAppSend:      d.whatsapp,
		WhatsAppVoice:     d.voice,
	})
	d.Handle(downloadRoute, http.HandlerFunc(d.serveDownload))
	d.Handle(uploadRoute, http.HandlerFunc(d.serveUpload))
	d.Handle(shareRoute, http.HandlerFunc(d.serveShare))
	d.apps = &appAvailability{d: d}
	d.executor = &tools.Executor{Registry: d.registry, Store: d.store, Observe: d.activity.record, Available: d.apps.available}
	d.mcp = &mcpserver.Server{Store: d.store, Executor: d.executor, Touch: d.activity.touch}
	d.failures = netpolicy.NewFailureLimiter(time.Minute, 10, 200, 5*time.Minute)
	d.registerCoreOps()
	d.RegisterOp(locationResultOp, d.locationResult)
	d.registerWhatsAppSendOps()
	return d, nil
}

// WhatsAppVoice is the voice message transcriber shared by the tools and webhooks.
func (d *Daemon) WhatsAppVoice() *integrations.WhatsAppVoice { return d.voice }

// Bridge is the concurrency-limited native bridge shared by all subsystems.
func (d *Daemon) Bridge() native.Caller { return d.bridge }

// Sealer encrypts subsystem secrets with the app-held Keychain key.
func (d *Daemon) Sealer() *seal.Sealer { return d.sealer }

// Store exposes the identity store to subsystems.
func (d *Daemon) Store() *identity.Store { return d.store }

// Executor exposes the tool executor to subsystems.
func (d *Daemon) Executor() *tools.Executor { return d.executor }

// MCP exposes the MCP server builder to subsystems.
func (d *Daemon) MCP() *mcpserver.Server { return d.mcp }

// SupportDir is the private engine directory.
func (d *Daemon) SupportDir() string { return d.opts.SupportDir }

// Logf writes an operational diagnostic.
func (d *Daemon) Logf(format string, args ...any) { d.opts.Logf(format, args...) }

// Now returns the daemon clock.
func (d *Daemon) Now() time.Time { return d.opts.Now() }

// Config returns a copy of the current configuration.
func (d *Daemon) Config() Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneConfig(d.config)
}

// SetUI installs the MCP Apps catalog.
func (d *Daemon) SetUI(catalog mcpserver.UICatalog) { d.mcp.UI = catalog }

// Handle registers an extra HTTP route on every MCP listener (for example
// OAuth endpoints). Routes receive only requests whose Host header passed the
// listener's host check, with mcpserver.EndpointFrom describing the listener.
// It must be called before Start.
func (d *Daemon) Handle(pattern string, handler http.Handler) { d.routes[pattern] = handler }

// SetBearer installs an additional bearer-token resolver (OAuth access tokens).
func (d *Daemon) SetBearer(resolve func(req *http.Request, token string) (identity.Principal, bool)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.bearer = resolve
}

// SetResourceMetadata installs the protected-resource metadata URL builder
// advertised on 401 responses. It must be called before Start.
func (d *Daemon) SetResourceMetadata(build func(req *http.Request) string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.metadataURL = build
}

// AddService registers a background subsystem started by Start.
func (d *Daemon) AddService(service Service) { d.services = append(d.services, service) }

// Notify sends an unsolicited event to the control channel.
func (d *Daemon) Notify(event string, data any) {
	d.mu.Lock()
	notify := d.notify
	d.mu.Unlock()
	notify(event, data)
}

// Start opens the configured listeners and services.
func (d *Daemon) Start(ctx context.Context) error {
	if err := d.startLocal(); err != nil {
		return err
	}
	d.mu.Lock()
	network := d.config.Network
	d.mu.Unlock()
	if network.Enabled {
		if err := d.startNetwork(network); err != nil {
			d.mu.Lock()
			d.networkErr = err.Error()
			d.mu.Unlock()
			d.Logf("private-network listener did not start: %v", err)
		}
	}
	for _, service := range d.services {
		if err := service.Start(ctx); err != nil {
			return err
		}
	}
	go d.housekeeping()
	go d.apps.checkAtLaunch()
	return d.writeRuntime()
}

// Close stops listeners and services.
func (d *Daemon) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	local, network := d.local, d.network
	d.local, d.network = nil, nil
	d.mu.Unlock()
	close(d.stopTick)
	for i := len(d.services) - 1; i >= 0; i-- {
		if err := d.services[i].Close(); err != nil {
			d.Logf("service shutdown: %v", err)
		}
	}
	local.shutdown()
	network.shutdown()
	d.activity.close()
	_ = os.Remove(filepath.Join(d.opts.SupportDir, "runtime.json"))
	return d.lock.Close()
}

func (d *Daemon) housekeeping() {
	flush := time.NewTicker(30 * time.Second)
	defer flush.Stop()
	prune := time.NewTicker(6 * time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-d.stopTick:
			return
		case <-flush.C:
			d.activity.flush()
		case <-prune.C:
			d.activity.prune()
		}
	}
}

func (d *Daemon) attachmentFolders() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.config.AttachmentFolders...)
}

// listenerSet is one HTTP server bound to one or more sockets.
type listenerSet struct {
	server      *http.Server
	listeners   []net.Listener
	url         string
	scheme      string
	fingerprint string
}

func (l *listenerSet) port() int {
	if l == nil || len(l.listeners) == 0 {
		return 0
	}
	return l.listeners[0].Addr().(*net.TCPAddr).Port
}

func (l *listenerSet) shutdown() {
	if l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.server.Shutdown(ctx)
}

// NewHTTPServer returns an HTTP server with the engine's standard timeouts
// and header limits, for subsystems that run their own listeners.
func (d *Daemon) NewHTTPServer(handler http.Handler) *http.Server { return d.newServer(handler) }

func (d *Daemon) newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
}

// ListenerHandler builds the complete route table for one listener: the
// authenticated MCP endpoint plus registered extra routes, all tagged with
// the listener's scheme and label.
func (d *Daemon) ListenerHandler(via, scheme string, allowedHosts []string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", d.mcp.HTTPHandler(mcpserver.HTTPOptions{
		Auth: d.authenticator(), Via: via, AllowedHosts: allowedHosts, ResourceMetadata: d.resourceMetadataURL,
	}))
	for pattern, handler := range d.routes {
		mux.Handle(pattern, mcpserver.HostGuard(allowedHosts, handler))
	}
	endpoint := mcpserver.Endpoint{Scheme: scheme, Via: via}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mux.ServeHTTP(w, req.WithContext(mcpserver.WithEndpoint(req.Context(), endpoint)))
	})
}

func (d *Daemon) startLocal() error {
	d.mu.Lock()
	port := d.config.LocalPort
	d.mu.Unlock()
	// Loopback clients share one source address, so failed attempts are not
	// locked out here: one misconfigured client would block every other.
	handler := netpolicy.Policy{Concurrent: maxConcurrentRequests}.Middleware(d.ListenerHandler("local", "http", nil))
	set := &listenerSet{server: d.newServer(handler), scheme: "http"}
	primary, err := net.Listen("tcp", net.JoinHostPort(d.opts.LocalHost, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("start the local MCP listener on port %d: %w", port, err)
	}
	set.listeners = append(set.listeners, primary)
	actual := primary.Addr().(*net.TCPAddr).Port
	if d.opts.LocalHost == "127.0.0.1" {
		if v6, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(actual))); err == nil {
			set.listeners = append(set.listeners, v6)
		}
	}
	set.url = "http://" + net.JoinHostPort(d.opts.LocalHost, strconv.Itoa(actual)) + "/mcp"
	for _, listener := range set.listeners {
		go func(listener net.Listener) { _ = set.server.Serve(listener) }(listener)
	}
	d.mu.Lock()
	d.local = set
	d.mu.Unlock()
	return nil
}

func (d *Daemon) startNetwork(config NetworkConfig) error {
	address, err := netip.ParseAddr(config.Address)
	if err != nil {
		return err
	}
	if !interfaceHasAddress(address) {
		return fmt.Errorf("%s is not assigned to any network interface on this Mac", address)
	}
	prefixes := make([]netip.Prefix, 0, len(config.Allowlist))
	for _, entry := range config.Allowlist {
		prefix, err := ParseAllowEntry(entry)
		if err != nil {
			return err
		}
		prefixes = append(prefixes, prefix)
	}
	allow := netpolicy.NewAllowlist(prefixes)
	hostPort := net.JoinHostPort(address.String(), strconv.Itoa(config.Port))
	allowedHosts := []string{address.String(), hostPort, "[" + address.String() + "]"}
	for _, host := range config.Hostnames {
		allowedHosts = append(allowedHosts, host, net.JoinHostPort(host, strconv.Itoa(config.Port)))
	}
	policy := netpolicy.Policy{
		Allowlist:  &allow,
		Failures:   d.failures,
		Concurrent: maxConcurrentRequests,
		OnDeny: func(source netpolicy.Source, reason string) {
			if reason == "source_not_allowed" {
				d.Logf("private-network request refused: source not in allowlist")
			}
		},
	}
	scheme := "https"
	if config.TLSMode == TLSEncryptedPath {
		scheme = "http"
	}
	handler := policy.Middleware(d.ListenerHandler("network", scheme, allowedHosts))
	set := &listenerSet{server: d.newServer(handler), scheme: scheme}
	listener, err := net.Listen("tcp", hostPort)
	if err != nil {
		return fmt.Errorf("start the private-network listener: %w", err)
	}
	switch config.TLSMode {
	case TLSEncryptedPath:
	case TLSCustom:
		cert, err := netpolicy.LoadPair(config.CertFile, config.KeyFile)
		if err != nil {
			listener.Close()
			return fmt.Errorf("load the network certificate: %w", err)
		}
		set.server.TLSConfig = netpolicy.TLSConfig(cert)
		set.fingerprint = cert.Fingerprint
	default:
		cert, err := netpolicy.EnsureSelfSigned(filepath.Join(d.opts.SupportDir, "tls"), append([]string{address.String()}, config.Hostnames...), d.Now())
		if err != nil {
			listener.Close()
			return fmt.Errorf("create the network certificate: %w", err)
		}
		set.server.TLSConfig = netpolicy.TLSConfig(cert)
		set.fingerprint = cert.Fingerprint
	}
	host := address.String()
	if len(config.Hostnames) > 0 {
		host = config.Hostnames[0]
	}
	set.url = set.scheme + "://" + net.JoinHostPort(host, strconv.Itoa(config.Port)) + "/mcp"
	set.listeners = []net.Listener{listener}
	go func() {
		if set.server.TLSConfig != nil {
			_ = set.server.ServeTLS(listener, "", "")
		} else {
			_ = set.server.Serve(listener)
		}
	}()
	d.mu.Lock()
	d.network = set
	d.mu.Unlock()
	return nil
}

func interfaceHasAddress(address netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, candidate := range addrs {
		prefix, err := netip.ParsePrefix(candidate.String())
		if err == nil && prefix.Addr().WithZone("") == address.WithZone("") {
			return true
		}
	}
	return false
}

// authenticator resolves bearer tokens; subsystems may extend it.
func (d *Daemon) authenticator() mcpserver.Authenticator {
	return authChain{d: d}
}

type authChain struct{ d *Daemon }

func (a authChain) AuthenticateBearer(token string) (identity.Principal, error) {
	return a.d.store.Authenticate(token)
}

func (a authChain) AuthenticateRequest(req *http.Request, token string) (identity.Principal, error) {
	a.d.mu.Lock()
	extra := a.d.bearer
	a.d.mu.Unlock()
	if extra != nil {
		if principal, ok := extra(req, token); ok {
			return principal, nil
		}
	}
	return a.d.store.Authenticate(token)
}

func (d *Daemon) resourceMetadataURL(req *http.Request) string {
	d.mu.Lock()
	build := d.metadataURL
	d.mu.Unlock()
	if build == nil {
		return ""
	}
	return build(req)
}

// runtimeInfo lets local tools discover the loopback endpoint.
type runtimeInfo struct {
	PID       int       `json:"pid"`
	Version   string    `json:"version"`
	LocalURL  string    `json:"local_url"`
	StartedAt time.Time `json:"started_at"`
}

func (d *Daemon) writeRuntime() error {
	d.mu.Lock()
	url := ""
	if d.local != nil {
		url = d.local.url
	}
	d.mu.Unlock()
	return writePrivateJSON(filepath.Join(d.opts.SupportDir, "runtime.json"), runtimeInfo{PID: os.Getpid(), Version: d.opts.Version, LocalURL: url, StartedAt: d.Now().UTC()})
}

func ensurePrivateDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("the support directory must be an absolute path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("the support directory must be a real directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return errors.New("the support directory must be private to this user")
	}
	return nil
}

func lockSupportDir(dir string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, "engine.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another Footbridge engine is already running for this user")
		}
		return nil, err
	}
	return lock, nil
}

func cloneConfig(c Config) Config {
	raw, _ := json.Marshal(c)
	var out Config
	_ = json.Unmarshal(raw, &out)
	return out
}

// limitedCaller bounds concurrent native-bridge processes. Callers wait for a
// slot until their own context ends.
type limitedCaller struct {
	next  native.Caller
	slots chan struct{}
}

func newLimitedCaller(next native.Caller, limit int) native.Caller {
	return &limitedCaller{next: next, slots: make(chan struct{}, limit)}
}

func (l *limitedCaller) Call(ctx context.Context, op string, params any, out any, opts ...native.Option) error {
	select {
	case l.slots <- struct{}{}:
		defer func() { <-l.slots }()
	case <-ctx.Done():
		return &tools.Error{Code: tools.CodeQueueFull, Message: "the Mac is busy with other requests; try again shortly", Retryable: true}
	}
	return l.next.Call(ctx, op, params, out, opts...)
}
