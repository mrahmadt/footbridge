// Package netpolicy admits HTTP requests by verified source address, limits
// repeated authentication failures, and bounds concurrent work. It
// supplements client authentication; it never replaces it.
package netpolicy

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

type sourceKey struct{}

// Source is the network origin of a connection.
type Source struct {
	Addr netip.Addr
	// Verified is false when the true client address is unknown, for example
	// behind a relay that does not report it. Allowlists fail closed then.
	Verified bool
}

// WithSource attaches a connection source to ctx (use from http.Server.ConnContext).
func WithSource(ctx context.Context, source Source) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

// SourceOf returns the request's source. Without an explicit source it falls
// back to the TCP peer address, which is trustworthy for direct listeners.
// Forwarded-for headers are never consulted.
func SourceOf(req *http.Request) Source {
	if source, ok := req.Context().Value(sourceKey{}).(Source); ok {
		return source
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return Source{}
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return Source{}
	}
	return Source{Addr: addr.Unmap().WithZone(""), Verified: true}
}

// Allowlist is an immutable set of permitted prefixes.
type Allowlist struct{ prefixes []netip.Prefix }

// NewAllowlist builds an allowlist. An empty list denies everything.
func NewAllowlist(prefixes []netip.Prefix) Allowlist {
	return Allowlist{prefixes: append([]netip.Prefix(nil), prefixes...)}
}

// Allows reports whether a verified source matches.
func (a Allowlist) Allows(source Source) bool {
	if !source.Verified || !source.Addr.IsValid() {
		return false
	}
	addr := source.Addr.Unmap()
	for _, prefix := range a.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// FailureLimiter blocks sources that repeatedly fail authentication.
type FailureLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	window    time.Duration
	perSource int
	global    int
	block     time.Duration
	sources   map[netip.Addr]*failureState
	recent    []time.Time
}

type failureState struct {
	failures     []time.Time
	blockedUntil time.Time
}

// NewFailureLimiter blocks a source for block after perSource failures within
// window. When more than global failures occur within window, every source
// with a recent failure is refused until the rate drops.
func NewFailureLimiter(window time.Duration, perSource, global int, block time.Duration) *FailureLimiter {
	return &FailureLimiter{now: time.Now, window: window, perSource: perSource, global: global, block: block, sources: map[netip.Addr]*failureState{}}
}

// Blocked reports whether new requests from source should be refused.
func (l *FailureLimiter) Blocked(source Source) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.recent = trim(l.recent, now.Add(-l.window))
	state := l.sources[source.Addr]
	if state == nil {
		return false
	}
	if now.Before(state.blockedUntil) {
		return true
	}
	// During a broad attack, sources with recent failures are refused while
	// sources that have never failed keep working.
	state.failures = trim(state.failures, now.Add(-l.window))
	return len(l.recent) >= l.global && len(state.failures) > 0
}

// Fail records an authentication failure.
func (l *FailureLimiter) Fail(source Source) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.recent = append(trim(l.recent, now.Add(-l.window)), now)
	state := l.sources[source.Addr]
	if state == nil {
		if len(l.sources) > 4096 {
			l.sweep(now)
		}
		state = &failureState{}
		l.sources[source.Addr] = state
	}
	state.failures = append(trim(state.failures, now.Add(-l.window)), now)
	if len(state.failures) >= l.perSource {
		state.blockedUntil = now.Add(l.block)
		state.failures = nil
	}
}

func (l *FailureLimiter) sweep(now time.Time) {
	for addr, state := range l.sources {
		if now.After(state.blockedUntil) && len(trim(state.failures, now.Add(-l.window))) == 0 {
			delete(l.sources, addr)
		}
	}
}

func trim(times []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(times) && times[i].Before(cutoff) {
		i++
	}
	return times[i:]
}

// Policy is the admission configuration for one listener.
type Policy struct {
	// Allowlist, when non-nil, restricts sources. Nil admits any source
	// (used for loopback and authenticated public endpoints).
	Allowlist *Allowlist
	Failures  *FailureLimiter
	// Concurrent bounds in-flight requests; zero means unbounded.
	Concurrent int
	// OnDeny observes refused requests (reason is a short label).
	OnDeny func(source Source, reason string)
}

// Middleware applies the policy in front of next. Authentication failures are
// detected from 401 responses produced by next.
func (p Policy) Middleware(next http.Handler) http.Handler {
	var slots chan struct{}
	if p.Concurrent > 0 {
		slots = make(chan struct{}, p.Concurrent)
	}
	deny := func(w http.ResponseWriter, source Source, status int, reason string) {
		if p.OnDeny != nil {
			p.OnDeny(source, reason)
		}
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		http.Error(w, http.StatusText(status), status)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		source := SourceOf(req)
		if p.Allowlist != nil && !p.Allowlist.Allows(source) {
			deny(w, source, http.StatusForbidden, "source_not_allowed")
			return
		}
		if p.Failures != nil && p.Failures.Blocked(source) {
			deny(w, source, http.StatusTooManyRequests, "auth_failures")
			return
		}
		if slots != nil {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				deny(w, source, http.StatusServiceUnavailable, "busy")
				return
			}
		}
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, req)
		if recorder.status == http.StatusUnauthorized && p.Failures != nil {
			p.Failures.Fail(source)
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
