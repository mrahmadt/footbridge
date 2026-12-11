package mcpserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// Authenticator resolves bearer credentials (API keys or OAuth tokens).
type Authenticator interface {
	AuthenticateBearer(token string) (identity.Principal, error)
}

// RequestAuthenticator is an Authenticator that also needs the request, for
// example to check that an OAuth token was issued for this endpoint.
type RequestAuthenticator interface {
	AuthenticateRequest(req *http.Request, token string) (identity.Principal, error)
}

// Endpoint describes the listener that received a request.
type Endpoint struct {
	// Scheme is the scheme clients use to reach the listener ("http" or "https").
	Scheme string
	// Via labels the listener ("local", "network", or "remote").
	Via string
}

type endpointKey struct{}
type originKey struct{}

// OriginFrom returns the scheme://host an authenticated MCP request was sent
// to, after the listener's host check accepted it.
func OriginFrom(ctx context.Context) (string, bool) {
	origin, ok := ctx.Value(originKey{}).(string)
	return origin, ok && origin != ""
}

// WithEndpoint records the receiving listener in a request context.
func WithEndpoint(ctx context.Context, endpoint Endpoint) context.Context {
	return context.WithValue(ctx, endpointKey{}, endpoint)
}

// EndpointFrom returns the receiving listener recorded by WithEndpoint.
func EndpointFrom(ctx context.Context) (Endpoint, bool) {
	endpoint, ok := ctx.Value(endpointKey{}).(Endpoint)
	return endpoint, ok
}

// Origin returns scheme://host for a request received on a known listener.
// The Host header must already have passed HostGuard.
func Origin(req *http.Request) (string, bool) {
	endpoint, ok := EndpointFrom(req.Context())
	if !ok || req.Host == "" {
		return "", false
	}
	return endpoint.Scheme + "://" + strings.ToLower(req.Host), true
}

// HTTPOptions configures the Streamable HTTP handler.
type HTTPOptions struct {
	Auth Authenticator
	// Via labels activity (for example "local", "lan", or "remote").
	Via string
	// AllowedHosts lists acceptable Host header values (host or host:port).
	// Loopback hosts are always accepted for local listeners.
	AllowedHosts []string
	// ResourceMetadata returns the protected-resource metadata URL advertised
	// in WWW-Authenticate, or "" when OAuth is unavailable.
	ResourceMetadata func(req *http.Request) string
}

// HTTPHandler returns the authenticated Streamable HTTP MCP handler.
func (s *Server) HTTPHandler(options HTTPOptions) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(req *http.Request) *mcp.Server {
		principal, _, ok := principalFrom(req.Context())
		if !ok {
			return nil
		}
		return s.ForPrincipal(principal)
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		PropagateRequestCancellation: true,
		MaxRequestBodyBytes:          4 << 20,
	})
	return HostGuard(options.AllowedHosts, originGuard(authenticate(options, mcpHandler)))
}

func authenticate(options HTTPOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		metadata := ""
		if options.ResourceMetadata != nil {
			metadata = options.ResourceMetadata(req)
		}
		values := req.Header.Values("Authorization")
		if len(values) != 1 {
			unauthorized(w, metadata)
			return
		}
		parts := strings.Fields(values[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			unauthorized(w, metadata)
			return
		}
		var principal identity.Principal
		var err error
		if auth, ok := options.Auth.(RequestAuthenticator); ok {
			principal, err = auth.AuthenticateRequest(req, parts[1])
		} else {
			principal, err = options.Auth.AuthenticateBearer(parts[1])
		}
		if err != nil {
			unauthorized(w, metadata)
			return
		}
		ctx := WithPrincipal(req.Context(), principal, options.Via)
		if origin, ok := Origin(req); ok {
			ctx = context.WithValue(ctx, originKey{}, origin)
		}
		next.ServeHTTP(w, req.WithContext(ctx))
	})
}

// HostGuard rejects requests whose Host header is not expected, which blocks
// DNS-rebinding attacks against local listeners.
func HostGuard(allowed []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !HostAllowed(req.Host, allowed) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// HostAllowed reports whether a Host header value is acceptable.
func HostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	name := host
	if h, _, err := splitHostPortLoose(host); err == nil {
		name = h
	}
	if name == "localhost" || name == "127.0.0.1" || name == "::1" || name == "[::1]" {
		return true
	}
	for _, candidate := range allowed {
		candidate = strings.ToLower(candidate)
		if candidate == host || candidate == name {
			return true
		}
	}
	return false
}

func splitHostPortLoose(hostport string) (string, string, error) {
	u, err := url.Parse("http://" + hostport)
	if err != nil {
		return "", "", err
	}
	return u.Hostname(), u.Port(), nil
}

func originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		origins := req.Header.Values("Origin")
		if len(origins) > 1 {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if len(origins) == 1 {
			origin, err := url.Parse(origins[0])
			if err != nil || origin.User != nil || origin.Host == "" ||
				(origin.Scheme != "http" && origin.Scheme != "https") ||
				(origin.Path != "" && origin.Path != "/") ||
				origin.RawQuery != "" || origin.Fragment != "" ||
				!strings.EqualFold(origin.Host, req.Host) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, req)
	})
}

func unauthorized(w http.ResponseWriter, resourceMetadata string) {
	if resourceMetadata != "" {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+resourceMetadata+`"`)
	} else {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
