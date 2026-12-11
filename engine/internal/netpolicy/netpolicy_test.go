package netpolicy

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func source(addr string) Source { return Source{Addr: netip.MustParseAddr(addr), Verified: true} }

func TestAllowlistMatchesIPv4IPv6AndFailsClosed(t *testing.T) {
	allow := NewAllowlist([]netip.Prefix{netip.MustParsePrefix("192.168.20.0/24"), netip.MustParsePrefix("fd00:20::/64"), netip.MustParsePrefix("10.0.0.7/32")})
	cases := []struct {
		source Source
		want   bool
	}{
		{source("192.168.20.15"), true},
		{source("192.168.21.15"), false},
		{source("::ffff:192.168.20.15"), true},
		{source("fd00:20::1"), true},
		{source("fd00:21::1"), false},
		{source("10.0.0.7"), true},
		{source("10.0.0.8"), false},
		{Source{Addr: netip.MustParseAddr("192.168.20.15")}, false},
		{Source{}, false},
	}
	for _, c := range cases {
		if got := allow.Allows(c.source); got != c.want {
			t.Errorf("Allows(%v verified=%v) = %v, want %v", c.source.Addr, c.source.Verified, got, c.want)
		}
	}
	if NewAllowlist(nil).Allows(source("127.0.0.1")) {
		t.Fatal("an empty allowlist must deny")
	}
}

func TestSourceIgnoresForwardedHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.RemoteAddr = "192.0.2.10:5555"
	req.Header.Set("X-Forwarded-For", "192.168.20.15")
	req.Header.Set("Forwarded", "for=192.168.20.15")
	if got := SourceOf(req); got.Addr != netip.MustParseAddr("192.0.2.10") || !got.Verified {
		t.Fatalf("SourceOf = %+v", got)
	}
	req = req.WithContext(WithSource(req.Context(), Source{Addr: netip.MustParseAddr("198.51.100.4")}))
	if got := SourceOf(req); got.Verified {
		t.Fatal("an explicit unverified source must stay unverified")
	}
}

func TestFailureLimiterBlocksPerSourceAndSparesCleanSourcesGlobally(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := NewFailureLimiter(time.Minute, 3, 5, 5*time.Minute)
	limiter.now = func() time.Time { return now }
	attacker := source("192.0.2.1")
	for range 2 {
		limiter.Fail(attacker)
	}
	if limiter.Blocked(attacker) {
		t.Fatal("blocked before the per-source threshold")
	}
	limiter.Fail(attacker)
	if !limiter.Blocked(attacker) {
		t.Fatal("not blocked after the per-source threshold")
	}
	now = now.Add(4 * time.Minute)
	if !limiter.Blocked(attacker) {
		t.Fatal("block expired early")
	}
	now = now.Add(2 * time.Minute)
	if limiter.Blocked(attacker) {
		t.Fatal("block did not expire")
	}

	for i := range 6 {
		limiter.Fail(source("198.51.100." + string(rune('1'+i))))
	}
	if !limiter.Blocked(source("198.51.100.1")) {
		t.Fatal("a recently failing source must be refused during a broad attack")
	}
	if limiter.Blocked(source("203.0.113.9")) {
		t.Fatal("a source without failures must not be locked out by others")
	}
}

func TestMiddlewareDeniesSourceFailuresAndOverload(t *testing.T) {
	allow := NewAllowlist([]netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")})
	limiter := NewFailureLimiter(time.Minute, 2, 100, time.Minute)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	var denied []string
	var mu sync.Mutex
	handler := Policy{Allowlist: &allow, Failures: limiter, Concurrent: 1, OnDeny: func(_ Source, reason string) {
		mu.Lock()
		denied = append(denied, reason)
		mu.Unlock()
	}}.Middleware(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/slow":
			entered <- struct{}{}
			<-release
		case "/unauthorized":
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func(path, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := serve("/", "192.168.2.5:1000"); rec.Code != http.StatusForbidden {
		t.Fatalf("outside allowlist: %d", rec.Code)
	}
	if rec := serve("/", "192.168.1.5:1000"); rec.Code != http.StatusNoContent {
		t.Fatalf("allowed source: %d", rec.Code)
	}
	serve("/unauthorized", "192.168.1.6:1000")
	serve("/unauthorized", "192.168.1.6:1000")
	if rec := serve("/", "192.168.1.6:1000"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("after failures: %d", rec.Code)
	}
	if rec := serve("/", "192.168.1.5:1000"); rec.Code != http.StatusNoContent {
		t.Fatalf("other source affected: %d", rec.Code)
	}
	done := make(chan struct{})
	go func() {
		serve("/slow", "192.168.1.5:1000")
		close(done)
	}()
	<-entered
	if rec := serve("/", "192.168.1.5:1001"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("over capacity: %d", rec.Code)
	}
	close(release)
	<-done
	mu.Lock()
	defer mu.Unlock()
	want := []string{"source_not_allowed", "auth_failures", "busy"}
	if len(denied) != len(want) {
		t.Fatalf("denials = %v", denied)
	}
	for i := range want {
		if denied[i] != want[i] {
			t.Fatalf("denials = %v", denied)
		}
	}
}

func TestSelfSignedCertificateIsPrivateStableAndRenewed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	first, err := EnsureSelfSigned(dir, []string{"192.168.1.20", "mac.example.internal"}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"network-cert.pem", "network-key.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", name, info.Mode(), err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "network-cert.pem"))
	block, _ := pem.Decode(data)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := cert.VerifyHostname("192.168.1.20"); err != nil {
		t.Fatal(err)
	}
	if err := cert.VerifyHostname("mac.example.internal"); err != nil {
		t.Fatal(err)
	}
	again, err := EnsureSelfSigned(dir, []string{"mac.example.internal", "192.168.1.20"}, now.Add(24*time.Hour))
	if err != nil || again.Fingerprint != first.Fingerprint {
		t.Fatalf("certificate changed without reason: %v", err)
	}
	changed, err := EnsureSelfSigned(dir, []string{"192.168.1.21"}, now.Add(24*time.Hour))
	if err != nil || changed.Fingerprint == first.Fingerprint {
		t.Fatalf("certificate not reissued for new host: %v", err)
	}
	renewed, err := EnsureSelfSigned(dir, []string{"192.168.1.21"}, now.Add(380*24*time.Hour))
	if err != nil || renewed.Fingerprint == changed.Fingerprint {
		t.Fatalf("certificate not renewed near expiry: %v", err)
	}
}
