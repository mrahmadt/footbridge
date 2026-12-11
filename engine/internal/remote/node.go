package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn"
	"tailscale.com/tailcfg/nodecap"
	"tailscale.com/tsnet"
)

// controlURL is the remote provider's coordination server. It is fixed so an
// inherited environment variable cannot redirect the device's identity.
const controlURL = "https://controlplane.tailscale.com"

// providerEnv lists environment variables the embedded provider library would
// otherwise read to log in unattended or change servers. Footbridge signs in
// only through the owner's browser approval.
var providerEnv = []string{
	"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID",
	"TS_ID_TOKEN", "TS_AUDIENCE", "TSNET_FORCE_LOGIN", "TS_CONTROL_URL",
}

// errTelemetryBuild means the engine was compiled with the provider's log
// upload or network flow logging support. Release builds omit both; a build
// that includes them refuses to start remote access rather than send
// diagnostics to the provider.
var errTelemetryBuild = errors.New("this engine build includes provider log uploading, so remote access is disabled")

// nodeState is a snapshot of the provider connection.
type nodeState struct {
	// State is the provider's backend state: NoState, NeedsLogin,
	// NeedsMachineAuth, Stopped, Starting, Running, or InUseOtherUser.
	State string
	// AuthURL is the browser sign-in address while State is NeedsLogin.
	AuthURL string
	// Err is a critical backend error, if any.
	Err string
	// SelfChanged reports that this device's capabilities may have changed.
	SelfChanged bool
}

// nodeInfo describes whether the connected device can publish an endpoint.
type nodeInfo struct {
	Domain string
	// Problem is a stable code when public forwarding is not permitted.
	Problem string
}

// node is one provider connection. Start and Close must be called from the
// same goroutine, never concurrently, and a node cannot be restarted.
type node interface {
	Start() error
	Watch(ctx context.Context, fn func(nodeState)) error
	Info(ctx context.Context) (nodeInfo, error)
	WarmCertificate(ctx context.Context, domain string) error
	ListenFunnel(ctx context.Context) (net.Listener, error)
	Logout(ctx context.Context) error
	Close() error
}

type nodeOptions struct {
	Dir      string
	Store    ipn.StateStore
	Hostname string
}

type nodeFactory func(nodeOptions) (node, error)

// reportedSource returns the client address the provider reported for a
// public connection. It cannot be verified, so callers must never treat it as
// passing an IP allowlist. Unknown connection types yield an invalid address.
func reportedSource(c net.Conn) netip.Addr {
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	if fc, ok := c.(*ipn.FunnelConn); ok {
		return fc.Src.Addr().Unmap()
	}
	return netip.Addr{}
}

type tsNode struct {
	srv *tsnet.Server
	lc  *local.Client
}

func newTSNode(opts nodeOptions) (node, error) {
	if buildfeatures.HasLogTail || buildfeatures.HasNetLog {
		return nil, errTelemetryBuild
	}
	if !buildfeatures.HasServe {
		return nil, errors.New("this engine build does not include public forwarding support")
	}
	for _, name := range providerEnv {
		_ = os.Unsetenv(name)
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	return &tsNode{srv: &tsnet.Server{
		Dir:        opts.Dir,
		Store:      opts.Store,
		Hostname:   opts.Hostname,
		ControlURL: controlURL,
		UserLogf:   func(string, ...any) {},
	}}, nil
}

func (n *tsNode) Start() error {
	if err := n.srv.Start(); err != nil {
		return err
	}
	lc, err := n.srv.LocalClient()
	if err != nil {
		return err
	}
	n.lc = lc
	return nil
}

func (n *tsNode) Watch(ctx context.Context, fn func(nodeState)) error {
	watcher, err := n.lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return err
	}
	defer watcher.Close()

	var mu sync.Mutex
	var current nodeState
	emit := func(selfChanged bool) {
		snapshot := current
		snapshot.SelfChanged = selfChanged
		fn(snapshot)
	}
	// The sign-in address is normally announced, but poll for it while
	// waiting so a missed announcement cannot leave the owner without a link.
	pollDone := make(chan struct{})
	defer close(pollDone)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pollDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			mu.Lock()
			waiting := current.State == ipn.NeedsLogin.String() && current.AuthURL == ""
			mu.Unlock()
			if !waiting {
				continue
			}
			status, err := n.lc.StatusWithoutPeers(ctx)
			if err != nil || status.AuthURL == "" {
				continue
			}
			mu.Lock()
			if current.State == ipn.NeedsLogin.String() && current.AuthURL == "" {
				current.AuthURL = status.AuthURL
				emit(false)
			}
			mu.Unlock()
		}
	}()

	for {
		msg, err := watcher.Next()
		if err != nil {
			return err
		}
		mu.Lock()
		changed := false
		if msg.State != nil {
			current.State = msg.State.String()
			if *msg.State == ipn.Running {
				current.AuthURL, current.Err = "", ""
			}
			changed = true
		}
		if msg.BrowseToURL != nil && *msg.BrowseToURL != "" && current.State != ipn.Running.String() {
			current.AuthURL = *msg.BrowseToURL
			changed = true
		}
		if msg.LoginFinished != nil {
			current.AuthURL = ""
			changed = true
		}
		if msg.ErrMessage != nil {
			current.Err = *msg.ErrMessage
			changed = true
		}
		selfChanged := msg.SelfChange != nil
		if changed || selfChanged {
			emit(selfChanged)
		}
		mu.Unlock()
	}
}

func (n *tsNode) Info(ctx context.Context) (nodeInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Up returns once the device is connected. Its first call also clears any
	// public-forwarding setting left behind by an unclean shutdown.
	status, err := n.srv.Up(ctx)
	if err != nil {
		return nodeInfo{}, err
	}
	var info nodeInfo
	if len(status.CertDomains) > 0 {
		info.Domain = status.CertDomains[0]
	}
	switch self := status.Self; {
	case self == nil:
		return nodeInfo{}, errors.New("the provider has not reported this device yet")
	case !self.HasCap(nodecap.HTTPS) || info.Domain == "":
		info.Problem = problemHTTPSDisabled
	case !self.HasCap(nodecap.Funnel):
		info.Problem = problemFunnelNotAllowed
	case ipn.CheckFunnelPort(443, self) != nil:
		info.Problem = problemFunnelPort
	}
	return info, nil
}

func (n *tsNode) WarmCertificate(ctx context.Context, domain string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, _, err := n.lc.CertPair(ctx, domain)
	return err
}

func (n *tsNode) ListenFunnel(ctx context.Context) (net.Listener, error) {
	type result struct {
		ln  net.Listener
		err error
	}
	done := make(chan result, 1)
	go func() {
		ln, err := n.srv.ListenFunnel("tcp", ":443", tsnet.FunnelOnly())
		done <- result{ln, err}
	}()
	select {
	case r := <-done:
		return r.ln, r.err
	case <-ctx.Done():
		go func() {
			if r := <-done; r.ln != nil {
				r.ln.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func (n *tsNode) Logout(ctx context.Context) error { return n.lc.Logout(ctx) }

func (n *tsNode) Close() error { return n.srv.Close() }
