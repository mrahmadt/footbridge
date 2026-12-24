// Package webhooks delivers newly received Mail and Messages messages to
// per-client HTTPS endpoints as signed JSON POST requests.
//
// Detection reconciles file events and periodic checks against read-only source
// adapters for rows above a persisted checkpoint. Events and deliveries commit
// with the advanced checkpoint, so a crash between observing a message and
// queueing it repeats the observation instead of losing it; per-subscription
// keys absorb the repeat. Delivery is at least once.
package webhooks

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

const (
	defaultPollInterval = 5 * time.Second
	fileEventDebounce   = 250 * time.Millisecond
	pruneInterval       = time.Hour
	retention           = 14 * 24 * time.Hour
)

// Authorizer reports whether a client may receive an integration's data.
type Authorizer interface {
	ClientAllows(clientID string, integration identity.Integration) error
}

// Options configures a Service.
type Options struct {
	Dir      string
	Identity Authorizer
	Sealer   *seal.Sealer
	Bridge   native.Caller
	Logf     func(format string, args ...any)
	Now      func() time.Time
	// WhatsAppVoice transcribes voice messages in event bodies; nil sends their placeholder.
	WhatsAppVoice *integrations.WhatsAppVoice

	// Test hooks.
	PollInterval time.Duration
	Resolver     resolver
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	// Probe fingerprints source files; nil disables the change probe.
	Probe func(identity.Integration) (string, bool)
	// DisableProbe turns off the default file probe.
	DisableProbe bool
	// DisableWatch keeps fixture tests isolated from the user's source files.
	DisableWatch bool
}

type inFlight struct {
	ctx            context.Context
	cancel         context.CancelFunc
	subscriptionID string
	clientID       string
}

// sourceRuntime is in-memory detection status for one integration.
type sourceRuntime struct {
	nextPoll    time.Time
	failures    int
	fingerprint string
	backlog     bool
	monitoring  bool
	watchError  string
	lastError   string
	lastErrorAt *time.Time
	lastSuccess *time.Time
	captured    int
	skipped     map[string]int
}

// Service is the webhook subsystem.
type Service struct {
	store        *store
	identity     Authorizer
	sealer       *seal.Sealer
	bridge       native.Caller
	voice        *integrations.WhatsAppVoice
	logf         func(string, ...any)
	now          func() time.Time
	pollInterval time.Duration
	resolver     resolver
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
	probe        func(identity.Integration) (string, bool)
	watchHome    string
	newMonitor   func(string) (*fileMonitor, error)

	mu           sync.Mutex
	inFlight     map[string]*inFlight
	sources      map[identity.Integration]*sourceRuntime
	backpressure bool
	own          map[string]bool
	ownAt        time.Time
	ownWarning   string

	wake      chan struct{}
	pollWake  chan struct{}
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	loops     sync.WaitGroup
	closeOnce sync.Once
}

// New opens the webhook store in opts.Dir.
func New(opts Options) (*Service, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.Resolver == nil {
		opts.Resolver = net.DefaultResolver
	}
	var watchHome string
	if !opts.DisableWatch || opts.Probe == nil && !opts.DisableProbe {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("locate webhook source directories: %w", err)
		}
		if opts.Probe == nil && !opts.DisableProbe {
			opts.Probe = fileProbe(home)
		}
		if !opts.DisableWatch {
			watchHome = home
		}
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	st, err := openStore(filepath.Join(opts.Dir, "webhooks.db"))
	if err != nil {
		return nil, err
	}
	return &Service{
		store:        st,
		identity:     opts.Identity,
		sealer:       opts.Sealer,
		bridge:       opts.Bridge,
		voice:        opts.WhatsAppVoice,
		logf:         opts.Logf,
		now:          opts.Now,
		pollInterval: opts.PollInterval,
		resolver:     opts.Resolver,
		dial:         opts.Dial,
		probe:        opts.Probe,
		watchHome:    watchHome,
		newMonitor:   newFileMonitor,
		inFlight:     map[string]*inFlight{},
		sources: map[identity.Integration]*sourceRuntime{
			identity.Mail:     {skipped: map[string]int{}},
			identity.Messages: {skipped: map[string]int{}},
			identity.WhatsApp: {skipped: map[string]int{}},
		},
		wake:     make(chan struct{}, 1),
		pollWake: make(chan struct{}, 1),
	}, nil
}

// Start runs detection, delivery, and pruning until Close.
func (s *Service) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	if s.sealer != nil {
		s.sealer.OnUnlock(func() {
			s.wakePolling()
			s.wakeDelivery()
		})
	}
	s.loops.Add(3)
	go func() { defer s.loops.Done(); s.detectLoop(ctx) }()
	go func() { defer s.loops.Done(); s.deliverLoop(ctx) }()
	go func() { defer s.loops.Done(); s.pruneLoop(ctx) }()
	return nil
}

// Close stops the loops, waits for in-flight attempts, and closes the store.
// Interrupted attempts keep their lease and are retried after restart.
func (s *Service) Close() error {
	var err error
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.loops.Wait()
		s.wg.Wait()
		err = s.store.close()
	})
	return err
}

func (s *Service) runtime(integration identity.Integration) *sourceRuntime {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt := s.sources[integration]
	if rt == nil {
		rt = &sourceRuntime{skipped: map[string]int{}}
		s.sources[integration] = rt
	}
	return rt
}

func (s *Service) countSkip(integration identity.Integration, reason string) {
	rt := s.runtime(integration)
	s.mu.Lock()
	rt.skipped[reason]++
	s.mu.Unlock()
}

func (s *Service) countCaptured(integration identity.Integration, n int) {
	rt := s.runtime(integration)
	s.mu.Lock()
	rt.captured += n
	s.mu.Unlock()
}

func (s *Service) wakeDelivery() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) wakePolling() {
	select {
	case s.pollWake <- struct{}{}:
	default:
	}
}

// sourceIntegrations are the integrations webhooks can subscribe to.
var sourceIntegrations = []identity.Integration{identity.Mail, identity.Messages, identity.WhatsApp}

const unsupportedIntegration = "webhooks are available for mail, messages and whatsapp"

func allSources() map[identity.Integration]bool {
	out := map[identity.Integration]bool{}
	for _, integration := range sourceIntegrations {
		out[integration] = true
	}
	return out
}

// activeSubscriptions returns enabled subscriptions whose client may
// currently receive the integration.
func (s *Service) activeSubscriptions(integration identity.Integration) []Subscription {
	all, err := s.store.subscriptions()
	if err != nil {
		return nil
	}
	var out []Subscription
	for _, sub := range all {
		if sub.Integration != integration || !sub.Enabled {
			continue
		}
		if s.authorize(sub.ClientID, integration) != nil {
			continue
		}
		out = append(out, sub)
	}
	return out
}

func (s *Service) detectLoop(ctx context.Context) {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()
	debounce := time.NewTimer(fileEventDebounce)
	debounce.Stop()
	defer debounce.Stop()
	var debounceC <-chan time.Time
	var monitor *fileMonitor
	var events <-chan fsnotify.Event
	var watchErrors <-chan error
	var retryAt time.Time
	changed := map[identity.Integration]bool{}
	defer func() { s.closeMonitor(monitor) }()
	s.wakePolling()
	for {
		var forced map[identity.Integration]bool
		var watchFailure error
		eventPass := false
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				watchFailure = fsnotify.ErrClosed
				break
			}
			if integration, relevant := monitor.sourceEvent(event); relevant {
				changed[integration] = true
				if debounceC == nil {
					debounce.Reset(fileEventDebounce)
					debounceC = debounce.C
				}
			}
			continue
		case err, ok := <-watchErrors:
			if !ok {
				err = fsnotify.ErrClosed
			}
			watchFailure = err
		case <-debounceC:
			debounceC = nil
			forced, changed = changed, map[identity.Integration]bool{}
			eventPass = true
		case <-ticker.C:
		case <-s.pollWake:
		}
		if watchFailure != nil {
			for integration, active := range s.monitorSources() {
				if active {
					s.setMonitorStatus(integration, false, monitorErrorCode(watchFailure))
				}
			}
			s.closeMonitor(monitor)
			monitor = nil
			retryAt = time.Now().Add(defaultPollInterval)
			forced = allSources()
		}
		previous := monitor
		var generation uint64
		if monitor != nil {
			generation = monitor.generation
		}
		monitor, retryAt = s.refreshMonitor(monitor, retryAt)
		events, watchErrors = nil, nil
		if monitor != nil {
			events, watchErrors = monitor.watcher.Events, monitor.watcher.Errors
			if monitor != previous || monitor.generation != generation {
				// Replacing registrations may discard queued notifications.
				forced = allSources()
				eventPass = false
			}
		}
		for _, integration := range sourceIntegrations {
			if ctx.Err() != nil {
				return
			}
			if !eventPass || forced[integration] {
				s.pollSource(ctx, integration, forced[integration])
			}
		}
	}
}

func (s *Service) deliverLoop(ctx context.Context) {
	for {
		s.deliverDue(ctx)
		wait := time.Second
		if next, ok := s.store.nextDue(); ok {
			if d := next.Sub(s.now()); d < wait {
				wait = max(d, 10*time.Millisecond)
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-s.wake:
			timer.Stop()
		}
	}
}

func (s *Service) pruneLoop(ctx context.Context) {
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		if err := s.store.prune(s.now().Add(-retention)); err != nil {
			s.logf("webhooks: pruning expired deliveries failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// AuthorizationChanged cancels queued deliveries the current grants no
// longer allow. Requests already transmitted cannot be recalled.
func (s *Service) AuthorizationChanged() {
	s.cancelUnauthorized()
	s.wakePolling()
}

// ClientRemoved deletes a removed client's subscriptions and cancels their
// pending deliveries.
func (s *Service) ClientRemoved(clientID string) {
	subs, err := s.store.subscriptions()
	if err != nil {
		return
	}
	for _, sub := range subs {
		if sub.ClientID == clientID {
			_ = s.store.deleteSubscription(sub.ID, s.now())
		}
	}
	s.cancelUnauthorized()
	s.wakePolling()
}

// SourceStatus is detection status for one integration.
type SourceStatus struct {
	Active      bool           `json:"active"`
	Monitoring  bool           `json:"monitoring"`
	Baselined   bool           `json:"baselined"`
	LastPollAt  *time.Time     `json:"last_poll_at"`
	LastSuccess *time.Time     `json:"last_success_at"`
	LastError   string         `json:"last_error,omitempty"`
	LastErrorAt *time.Time     `json:"last_error_at,omitempty"`
	Captured    int            `json:"captured"`
	Skipped     map[string]int `json:"skipped"`
	Gaps        []Gap          `json:"gaps"`
	Warning     string         `json:"warning,omitempty"`
}

// Status summarizes the subsystem for the settings UI.
type Status struct {
	Locked        bool                    `json:"locked"`
	Subscriptions int                     `json:"subscriptions"`
	Pending       int                     `json:"pending"`
	InFlight      int                     `json:"in_flight"`
	Failed        int                     `json:"failed"`
	Backpressure  bool                    `json:"backpressure"`
	Sources       map[string]SourceStatus `json:"sources"`
}

// Status returns the current status.
func (s *Service) Status() Status {
	subs, _ := s.store.subscriptions()
	counts := s.store.countStates("")
	out := Status{
		Locked:        s.sealer == nil || !s.sealer.Unlocked(),
		Subscriptions: len(subs),
		Pending:       s.store.pendingCount(),
		Failed:        counts[StateFailed],
		Sources:       map[string]SourceStatus{},
	}
	for _, integration := range sourceIntegrations {
		state := s.store.source(integration)
		active := len(s.activeSubscriptions(integration)) > 0
		s.mu.Lock()
		rt := s.sources[integration]
		status := SourceStatus{
			Active:      active,
			Monitoring:  rt.monitoring,
			Baselined:   state.Baselined,
			LastSuccess: rt.lastSuccess,
			LastError:   rt.lastError,
			LastErrorAt: rt.lastErrorAt,
			Captured:    rt.captured,
			Skipped:     map[string]int{},
			Gaps:        append([]Gap{}, state.Gaps...),
		}
		for k, v := range rt.skipped {
			status.Skipped[k] = v
		}
		if integration == identity.Mail {
			status.Warning = s.ownWarning
		}
		if status.Warning == "" && rt.watchError != "" {
			status.Warning = "file_monitor_unavailable:" + rt.watchError
		}
		s.mu.Unlock()
		if !state.LastPollAt.IsZero() {
			at := state.LastPollAt
			status.LastPollAt = &at
		}
		out.Sources[string(integration)] = status
	}
	s.mu.Lock()
	out.InFlight = len(s.inFlight)
	out.Backpressure = s.backpressure
	s.mu.Unlock()
	return out
}
