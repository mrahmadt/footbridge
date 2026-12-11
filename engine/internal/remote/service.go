// Package remote publishes the MCP endpoint on the public internet through
// an embedded Tailscale Funnel node. The owner signs in once in a browser;
// afterwards a public HTTPS address forwards to this Mac while remote access
// is on. Every public request still needs a client credential and app grant.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/netpolicy"
)

// Service states.
const (
	StateOff             = "off"
	StateStarting        = "starting"
	StateNeedsLogin      = "needs_login"
	StateNeedsApproval   = "needs_machine_approval"
	StateConnecting      = "connecting"
	StateOnline          = "online"
	StateReconnecting    = "reconnecting"
	StateBlocked         = "blocked"
	StateError           = "error"
	StateStopping        = "stopping"
	defaultHostname      = "footbridge"
	maxConcurrentRemote  = 32
	defaultRetryInterval = 20 * time.Second
)

// Problem codes explain why public forwarding is not running.
const (
	problemHTTPSDisabled    = "https_disabled"
	problemFunnelNotAllowed = "funnel_not_allowed"
	problemFunnelPort       = "funnel_port_not_allowed"
	problemCertificate      = "certificate_failed"
	problemFunnelFailed     = "funnel_failed"
	problemUnreachable      = "provider_unreachable"
	problemUnavailable      = "unavailable"
	problemProviderError    = "provider_error"
	problemOtherUser        = "in_use_by_other_user"
	problemServeStopped     = "listener_stopped"
)

var problemMessages = map[string]string{
	problemHTTPSDisabled:    "Turn on HTTPS certificates for your tailnet in the Tailscale admin console, then wait a moment.",
	problemFunnelNotAllowed: "Allow Funnel for this device in your tailnet policy (the \"funnel\" node attribute), then wait a moment.",
	problemFunnelPort:       "Your tailnet policy does not allow Funnel on port 443 for this device.",
	problemCertificate:      "Could not get an HTTPS certificate yet. Footbridge will keep trying.",
	problemFunnelFailed:     "Could not turn on public forwarding yet. Footbridge will keep trying.",
	problemUnreachable:      "Could not reach Tailscale. Footbridge will keep trying.",
	problemServeStopped:     "Public forwarding stopped unexpectedly. Footbridge will try again.",
}

// Status is the remote access state shown in the app.
type Status struct {
	State   string `json:"state"`
	URL     string `json:"url,omitempty"`
	AuthURL string `json:"auth_url,omitempty"`
	Problem string `json:"problem,omitempty"`
	Message string `json:"message,omitempty"`
	// HasIdentity reports a stored device identity for the provider.
	HasIdentity bool `json:"has_identity"`
	// SignedIn reports that the device has completed sign-in at least once,
	// which auto-start requires.
	SignedIn  bool      `json:"signed_in"`
	Enabled   bool      `json:"enabled"`
	AutoStart bool      `json:"auto_start"`
	Hostname  string    `json:"hostname"`
	Since     time.Time `json:"since"`
}

// Service runs the remote access node for one engine.
type Service struct {
	d        *daemon.Daemon
	dir      string
	newNode  nodeFactory
	retry    time.Duration
	failures *netpolicy.FailureLimiter

	opMu sync.Mutex
	cur  *run
	// previous is the most recently started run, which a new run waits for.
	previous   *run
	closed     bool
	forgetting bool

	mu     sync.Mutex
	status Status
}

type run struct {
	hostname string
	cancel   context.CancelFunc
	done     chan struct{}
}

// New prepares the service; Register connects it to the engine.
func New(d *daemon.Daemon) *Service {
	return &Service{
		d:        d,
		dir:      filepath.Join(d.SupportDir(), "remote"),
		newNode:  newTSNode,
		retry:    defaultRetryInterval,
		failures: netpolicy.NewFailureLimiter(time.Minute, 10, 200, 5*time.Minute),
		status:   Status{State: StateOff, Since: d.Now()},
	}
}

// Register wires the service into the engine. It must be called before the
// daemon starts.
func Register(d *daemon.Daemon, s *Service) {
	d.AddService(s)
	d.AddStatus("remote", func() any { return s.Status() })
	d.OnConfigChanged(s.configChanged)
	d.RegisterOp("remote.status", func(context.Context, json.RawMessage) (any, error) { return s.Status(), nil })
	d.RegisterOp("remote.set", s.opSet)
	d.RegisterOp("remote.forget", s.opForget)
}

func (s *Service) statePath() string  { return filepath.Join(s.dir, "state.sealed") }
func (s *Service) markerPath() string { return filepath.Join(s.dir, "signed-in") }
func (s *Service) nodeDir() string    { return filepath.Join(s.dir, "node") }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func hostnameOrDefault(name string) string {
	if name == "" {
		return defaultHostname
	}
	return name
}

// Status returns the current state with the persisted preferences.
func (s *Service) Status() Status {
	s.mu.Lock()
	status := s.status
	s.mu.Unlock()
	config := s.d.Config().Remote
	status.Enabled = config.Enabled
	status.AutoStart = config.AutoStart
	status.Hostname = hostnameOrDefault(config.Hostname)
	status.HasIdentity = exists(s.statePath())
	status.SignedIn = exists(s.markerPath())
	return status
}

func (s *Service) notify() { s.d.Notify("remote", s.Status()) }

// Start applies the launch rule: remote access runs after launch only when
// auto-start is on and this Mac has completed sign-in before.
func (s *Service) Start(context.Context) error {
	config := s.d.Config()
	shouldRun := config.Remote.AutoStart && exists(s.markerPath())
	if config.Remote.Enabled != shouldRun {
		config.Remote.Enabled = shouldRun
		return s.d.ApplyConfig(config)
	}
	if shouldRun {
		s.opMu.Lock()
		s.startLocked(hostnameOrDefault(config.Remote.Hostname))
		s.opMu.Unlock()
	}
	return nil
}

// Close stops public forwarding without changing the saved preferences.
func (s *Service) Close() error {
	s.opMu.Lock()
	s.closed = true
	r := s.stopLocked()
	s.opMu.Unlock()
	waitDone(r, 15*time.Second)
	return nil
}

func waitDone(r *run, limit time.Duration) bool {
	if r == nil {
		return true
	}
	select {
	case <-r.done:
		return true
	case <-time.After(limit):
		return false
	}
}

func (s *Service) configChanged(old, updated daemon.Config) {
	s.opMu.Lock()
	if !s.closed && !s.forgetting {
		hostname := hostnameOrDefault(updated.Remote.Hostname)
		switch {
		case !updated.Remote.Enabled:
			s.stopLocked()
		case s.cur == nil:
			s.startLocked(hostname)
		case s.cur.hostname != hostname:
			s.stopLocked()
			s.startLocked(hostname)
		}
	}
	s.opMu.Unlock()
	if old.Remote != updated.Remote {
		s.notify()
	}
}

// startLocked begins a run; the caller holds opMu. A run waits for the
// previous run to finish so two provider nodes never share state.
func (s *Service) startLocked(hostname string) {
	if s.cur != nil || s.closed || s.forgetting {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &run{hostname: hostname, cancel: cancel, done: make(chan struct{})}
	s.cur = r
	s.setStatus(Status{State: StateStarting})
	go s.loop(ctx, r, s.previous)
	s.previous = r
}

// stopLocked cancels the current run without waiting; the caller holds opMu.
func (s *Service) stopLocked() *run {
	r := s.cur
	if r == nil {
		return s.previous
	}
	s.cur = nil
	r.cancel()
	s.setStatus(Status{State: StateStopping})
	return r
}

func (s *Service) setStatus(status Status) {
	s.mu.Lock()
	changed := s.status.State != status.State || s.status.URL != status.URL || s.status.AuthURL != status.AuthURL ||
		s.status.Problem != status.Problem || s.status.Message != status.Message
	if changed {
		status.Since = s.d.Now()
		if s.status.State != status.State {
			s.logTransition(status)
		}
		s.status = status
	}
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// logTransition records state changes without addresses or sign-in links.
func (s *Service) logTransition(status Status) {
	if status.Problem != "" {
		s.d.Logf("remote access: %s (%s)", status.State, status.Problem)
		return
	}
	s.d.Logf("remote access: %s", status.State)
}

// update applies a status only while r is the current run.
func (s *Service) update(r *run, status Status) {
	s.opMu.Lock()
	current := s.cur == r
	s.opMu.Unlock()
	if current {
		s.setStatus(status)
	}
}

func (s *Service) finished(r *run) {
	s.opMu.Lock()
	idle := s.cur == nil
	s.opMu.Unlock()
	if idle {
		s.setStatus(Status{State: StateOff})
	}
}

func problemStatus(problem string, err error) Status {
	message := problemMessages[problem]
	if message == "" && err != nil {
		message = err.Error()
	}
	return Status{State: StateBlocked, Problem: problem, Message: message}
}

func (s *Service) waitUnlocked(ctx context.Context, r *run) bool {
	sealer := s.d.Sealer()
	if sealer.Unlocked() {
		return true
	}
	s.update(r, Status{State: StateStarting, Message: "Waiting for Footbridge to unlock its secure storage."})
	unlocked := make(chan struct{})
	var once sync.Once
	sealer.OnUnlock(func() { once.Do(func() { close(unlocked) }) })
	select {
	case <-unlocked:
		return true
	case <-ctx.Done():
		return false
	}
}

// exactHost admits only the public name; unlike local listeners, loopback
// Host values are refused because they can never be genuine here.
//
// Relayed connections can appear to arrive on a loopback address, which
// would make the MCP library treat the public name as DNS rebinding. Having
// checked the name exactly, exactHost removes that local address so the
// library's loopback heuristic does not apply.
func exactHost(allowed []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		host := strings.ToLower(req.Host)
		for _, candidate := range allowed {
			if host == candidate {
				ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, nil)
				next.ServeHTTP(w, req.WithContext(ctx))
				return
			}
		}
		http.Error(w, "forbidden host", http.StatusForbidden)
	})
}

func (s *Service) handler(domain string) http.Handler {
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	allowed := []string{domain, domain + ":443"}
	policy := netpolicy.Policy{Failures: s.failures, Concurrent: maxConcurrentRemote}
	return exactHost(allowed, policy.Middleware(s.d.ListenerHandler("remote", "https", allowed)))
}

func (s *Service) markSignedIn() {
	if exists(s.markerPath()) {
		return
	}
	if err := writeAtomic(s.markerPath(), []byte("1\n")); err != nil {
		s.d.Logf("remote access: could not record sign-in: %v", err)
		return
	}
	s.notify()
}

// loop owns one provider node from creation to Close.
func (s *Service) loop(ctx context.Context, r *run, previous *run) {
	defer close(r.done)
	defer s.finished(r)
	if previous != nil {
		<-previous.done
	}
	if ctx.Err() != nil || !s.waitUnlocked(ctx, r) {
		return
	}
	fail := func(problem string, err error) {
		status := problemStatus(problem, err)
		status.State = StateError
		s.update(r, status)
		<-ctx.Done()
	}
	n, err := s.newNode(nodeOptions{Dir: s.nodeDir(), Store: newSealedStore(s.statePath(), s.d.Sealer()), Hostname: r.hostname})
	if err != nil {
		fail(problemUnavailable, err)
		return
	}
	if err := n.Start(); err != nil {
		_ = n.Close()
		fail(problemUnavailable, err)
		return
	}
	defer n.Close()

	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	updates := make(chan nodeState, 8)
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- n.Watch(watchCtx, func(st nodeState) {
			select {
			case updates <- st:
			case <-watchCtx.Done():
			}
		})
	}()

	p := &publisher{s: s, r: r, n: n}
	defer p.stop()
	s.update(r, Status{State: StateConnecting})
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-watchErr:
			if ctx.Err() != nil {
				return
			}
			p.stop()
			fail(problemProviderError, err)
			return
		case err := <-p.serveDone:
			p.serveDone = nil
			if ctx.Err() != nil {
				return
			}
			p.stop()
			s.d.Logf("remote access: listener stopped: %v", err)
			s.update(r, problemStatus(problemServeStopped, nil))
			retry = time.After(s.retry)
		case <-retry:
			retry = nil
			if p.running && p.server == nil {
				retry = p.publish(ctx)
			}
		case st := <-updates:
			retry = s.apply(ctx, p, st, retry)
		}
	}
}

// apply reacts to a provider state change and returns the retry timer.
func (s *Service) apply(ctx context.Context, p *publisher, st nodeState, retry <-chan time.Time) <-chan time.Time {
	wasRunning := p.running
	p.running = st.State == "Running"
	switch st.State {
	case "Running":
		s.markSignedIn()
		p.online = true
		if p.server != nil {
			s.update(p.r, p.onlineStatus())
			return retry
		}
		if !wasRunning || st.SelfChanged || retry == nil {
			return p.publish(ctx)
		}
		return retry
	case "NeedsLogin":
		p.stop()
		p.online = false
		s.update(p.r, Status{State: StateNeedsLogin, AuthURL: st.AuthURL,
			Message: "Sign in to Tailscale in your browser to finish setting up remote access."})
	case "NeedsMachineAuth":
		p.stop()
		s.update(p.r, Status{State: StateNeedsApproval,
			Message: "Approve this device in the Tailscale admin console."})
	case "InUseOtherUser":
		p.stop()
		s.update(p.r, Status{State: StateError, Problem: problemOtherUser, Message: st.Err})
	default:
		// Starting, Stopped, or NoState: the provider is (re)connecting, for
		// example after sleep or a network change. A published endpoint
		// resumes on its own once the connection returns.
		state := StateConnecting
		if p.online {
			state = StateReconnecting
		}
		status := Status{State: state}
		if p.server != nil {
			status.URL = p.url()
		}
		s.update(p.r, status)
	}
	return nil
}

// publisher owns the public listener for one run.
type publisher struct {
	s         *Service
	r         *run
	n         node
	running   bool
	online    bool
	domain    string
	server    *http.Server
	serveDone chan error
}

func (p *publisher) url() string { return "https://" + p.domain + "/mcp" }

func (p *publisher) onlineStatus() Status {
	return Status{State: StateOnline, URL: p.url()}
}

// publish checks permissions, obtains a certificate, and opens the public
// listener. On failure it reports a problem and returns a retry timer.
func (p *publisher) publish(ctx context.Context) <-chan time.Time {
	blocked := func(problem string, err error) <-chan time.Time {
		if ctx.Err() == nil {
			p.s.update(p.r, problemStatus(problem, err))
		}
		return time.After(p.s.retry)
	}
	info, err := p.n.Info(ctx)
	if err != nil {
		return blocked(problemUnreachable, err)
	}
	if info.Problem != "" {
		return blocked(info.Problem, nil)
	}
	p.domain = strings.ToLower(strings.TrimSuffix(info.Domain, "."))
	p.s.update(p.r, Status{State: StateConnecting, Message: "Getting an HTTPS certificate. This can take a minute the first time."})
	if err := p.n.WarmCertificate(ctx, p.domain); err != nil {
		return blocked(problemCertificate, err)
	}
	ln, err := p.n.ListenFunnel(ctx)
	if err != nil {
		return blocked(problemFunnelFailed, err)
	}
	server := p.s.d.NewHTTPServer(p.s.handler(p.domain))
	server.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return netpolicy.WithSource(ctx, netpolicy.Source{Addr: reportedSource(c), Verified: false})
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	p.server, p.serveDone = server, done
	p.s.update(p.r, p.onlineStatus())
	return nil
}

// stop closes the public listener, which also withdraws public forwarding.
func (p *publisher) stop() {
	if p.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.server.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		p.s.d.Logf("remote access: listener shutdown: %v", err)
	}
	p.server, p.serveDone = nil, nil
}

func (s *Service) opSet(_ context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Enabled   *bool   `json:"enabled"`
		AutoStart *bool   `json:"auto_start"`
		Hostname  *string `json:"hostname"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	config := s.d.Config()
	if in.Enabled != nil {
		config.Remote.Enabled = *in.Enabled
	}
	if in.AutoStart != nil {
		config.Remote.AutoStart = *in.AutoStart
	}
	if in.Hostname != nil {
		config.Remote.Hostname = strings.ToLower(strings.TrimSpace(*in.Hostname))
	}
	if config.Remote.Enabled {
		s.opMu.Lock()
		forgetting := s.forgetting
		s.opMu.Unlock()
		if forgetting {
			return nil, &daemon.ControlError{Code: "busy", Message: "remote access is being reset"}
		}
	}
	if err := s.d.ApplyConfig(config); err != nil {
		return nil, err
	}
	return s.Status(), nil
}

// opForget turns remote access off, signs the device out of the provider
// when possible, and deletes the stored identity and certificates.
func (s *Service) opForget(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if err := daemon.Decode(raw, &in); err != nil {
		return nil, err
	}
	if !in.Confirm {
		return nil, daemon.Invalid("set confirm to true to remove the remote access identity")
	}
	s.opMu.Lock()
	if s.forgetting {
		s.opMu.Unlock()
		return nil, &daemon.ControlError{Code: "busy", Message: "remote access is already being reset"}
	}
	s.forgetting = true
	r := s.stopLocked()
	s.opMu.Unlock()
	defer func() {
		s.opMu.Lock()
		s.forgetting = false
		s.opMu.Unlock()
		s.notify()
	}()

	config := s.d.Config()
	if config.Remote.Enabled || config.Remote.AutoStart {
		config.Remote.Enabled, config.Remote.AutoStart = false, false
		if err := s.d.ApplyConfig(config); err != nil {
			return nil, err
		}
	}
	if !waitDone(r, 20*time.Second) {
		return nil, &daemon.ControlError{Code: "busy", Message: "remote access did not stop in time; try again"}
	}
	hadIdentity := exists(s.statePath())
	// A device that never finished sign-in has no tailnet membership to end.
	wasSignedIn := hadIdentity && exists(s.markerPath())
	loggedOut := false
	if wasSignedIn {
		if !s.d.Sealer().Unlocked() {
			return nil, &daemon.ControlError{Code: "locked", Message: "secure storage is locked; reopen Footbridge and try again"}
		}
		loggedOut = s.logout(ctx)
	}
	if err := os.RemoveAll(s.dir); err != nil {
		return nil, err
	}
	s.setStatus(Status{State: StateOff})
	return map[string]any{"had_identity": hadIdentity, "was_signed_in": wasSignedIn, "logged_out": loggedOut}, nil
}

// logout starts a temporary node with the stored identity and signs it out
// so the device disappears from the owner's tailnet. It is best effort.
func (s *Service) logout(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := s.newNode(nodeOptions{Dir: s.nodeDir(), Store: newSealedStore(s.statePath(), s.d.Sealer()), Hostname: hostnameOrDefault(s.d.Config().Remote.Hostname)})
	if err != nil {
		return false
	}
	if err := n.Start(); err != nil {
		_ = n.Close()
		return false
	}
	defer n.Close()
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	states := make(chan string, 8)
	go func() {
		_ = n.Watch(watchCtx, func(st nodeState) {
			select {
			case states <- st.State:
			case <-watchCtx.Done():
			}
		})
	}()
	for {
		select {
		case <-ctx.Done():
			return false
		case state := <-states:
			switch state {
			case "Running":
				return n.Logout(ctx) == nil
			case "NeedsLogin", "NeedsMachineAuth", "InUseOtherUser":
				return false
			}
		}
	}
}
