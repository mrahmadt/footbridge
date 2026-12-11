package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"
)

// requestInfo carries listener facts from the HTTP wrappers into storage
// callbacks, which only receive a context.
type requestInfo struct {
	// Resource is the canonical MCP resource for the receiving listener.
	Resource string
	// Requested holds the client's RFC 8707 resource parameters.
	Requested []string
	Via       string
}

type infoKey struct{}

func withInfo(ctx context.Context, info requestInfo) context.Context {
	return context.WithValue(ctx, infoKey{}, info)
}

func infoFrom(ctx context.Context) (requestInfo, bool) {
	info, ok := ctx.Value(infoKey{}).(requestInfo)
	return info, ok
}

// ---- auth request ----------------------------------------------------------

type authRequest struct {
	ID            string
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	Nonce         string
	Scopes        []string
	ResponseType  oidc.ResponseType
	ResponseMode  oidc.ResponseMode
	CodeChallenge string
	Resource      string
	Via           string
	MatchCode     string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	Status        string
	Claimed       bool
	Subject       string
	Generation    int64
	AuthTime      time.Time
	Code          string
}

func (r *authRequest) snapshot() *authRequest {
	copy := *r
	copy.Scopes = cloneStrings(r.Scopes)
	return &copy
}

func (r *authRequest) GetID() string                      { return r.ID }
func (r *authRequest) GetACR() string                     { return "" }
func (r *authRequest) GetAMR() []string                   { return nil }
func (r *authRequest) GetAudience() []string              { return []string{r.ClientID} }
func (r *authRequest) GetAuthTime() time.Time             { return r.AuthTime }
func (r *authRequest) GetClientID() string                { return r.ClientID }
func (r *authRequest) GetNonce() string                   { return r.Nonce }
func (r *authRequest) GetRedirectURI() string             { return r.RedirectURI }
func (r *authRequest) GetScopes() []string                { return cloneStrings(r.Scopes) }
func (r *authRequest) GetState() string                   { return r.State }
func (r *authRequest) GetSubject() string                 { return r.Subject }
func (r *authRequest) Done() bool                         { return r.Status == statusApproved && r.Subject != "" }
func (r *authRequest) GetResponseType() oidc.ResponseType { return r.ResponseType }
func (r *authRequest) GetResponseMode() oidc.ResponseMode { return r.ResponseMode }
func (r *authRequest) GetCodeChallenge() *oidc.CodeChallenge {
	return &oidc.CodeChallenge{Challenge: r.CodeChallenge, Method: oidc.CodeChallengeMethodS256}
}

// ---- refresh request -------------------------------------------------------

type refreshRequest struct {
	grant    grantRecord
	tokenKey string
	scopes   []string
}

func (r *refreshRequest) GetAMR() []string                 { return nil }
func (r *refreshRequest) GetAudience() []string            { return []string{r.grant.OAuthClientID} }
func (r *refreshRequest) GetAuthTime() time.Time           { return r.grant.CreatedAt }
func (r *refreshRequest) GetClientID() string              { return r.grant.OAuthClientID }
func (r *refreshRequest) GetScopes() []string              { return cloneStrings(r.scopes) }
func (r *refreshRequest) GetSubject() string               { return r.grant.FootbridgeClientID }
func (r *refreshRequest) SetCurrentScopes(scopes []string) { r.scopes = cloneStrings(scopes) }

// ---- client ----------------------------------------------------------------

type client struct{ record clientRecord }

func (c *client) GetID() string                       { return c.record.ID }
func (c *client) RedirectURIs() []string              { return cloneStrings(c.record.RedirectURIs) }
func (c *client) PostLogoutRedirectURIs() []string    { return nil }
func (c *client) ApplicationType() op.ApplicationType { return op.ApplicationTypeNative }
func (c *client) AuthMethod() oidc.AuthMethod         { return c.record.AuthMethod }
func (c *client) ResponseTypes() []oidc.ResponseType {
	return []oidc.ResponseType{oidc.ResponseTypeCode}
}
func (c *client) GrantTypes() []oidc.GrantType        { return slices.Clone(c.record.GrantTypes) }
func (c *client) LoginURL(id string) string           { return pathConsent + "?id=" + url.QueryEscape(id) }
func (c *client) AccessTokenType() op.AccessTokenType { return op.AccessTokenTypeBearer }
func (c *client) IDTokenLifetime() time.Duration      { return time.Hour }
func (c *client) DevMode() bool                       { return false }
func (c *client) RestrictAdditionalIdTokenScopes() func([]string) []string {
	return func([]string) []string { return nil }
}
func (c *client) RestrictAdditionalAccessTokenScopes() func([]string) []string {
	return func(scopes []string) []string { return scopes }
}
func (c *client) IsScopeAllowed(scope string) bool     { return scope == ScopeMCP }
func (c *client) IDTokenUserinfoClaimsAssertion() bool { return false }
func (c *client) ClockSkew() time.Duration             { return 0 }
func (c *client) allowsRefresh() bool {
	return slices.Contains(c.record.GrantTypes, oidc.GrantTypeRefreshToken)
}

// ---- crypto and keys -------------------------------------------------------

// opaqueCrypto produces opaque, non-secret envelopes. Security does not rely
// on encryption: access-token IDs are 256-bit random values looked up by
// digest, and authorization codes are matched as exact random strings.
type opaqueCrypto struct{}

func (opaqueCrypto) Encrypt(value string) (string, error) {
	suffix, err := randomToken(16)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString([]byte(value)) + "." + suffix, nil
}

func (opaqueCrypto) Decrypt(value string) (string, error) {
	head, _, ok := strings.Cut(value, ".")
	if !ok || head == "" {
		return "", errors.New("not an opaque token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// signingKey is an ephemeral ES256 key for the ID tokens the protocol library
// always issues alongside access tokens. Footbridge does not act as an OpenID
// provider and publishes no key set, so ID tokens carry no meaning to clients.
type signingKey struct {
	id  string
	key *ecdsa.PrivateKey
}

func (k signingKey) SignatureAlgorithm() jose.SignatureAlgorithm { return jose.ES256 }
func (k signingKey) Key() any                                    { return k.key }
func (k signingKey) ID() string                                  { return k.id }

type publicKey struct{ signingKey }

func (k publicKey) Algorithm() jose.SignatureAlgorithm { return jose.ES256 }
func (k publicKey) Use() string                        { return "sig" }
func (k publicKey) Key() any                           { return &k.key.PublicKey }

// ---- storage ---------------------------------------------------------------

type storage struct{ s *Server }

var _ op.Storage = (*storage)(nil)

func (st *storage) CreateAuthRequest(ctx context.Context, in *oidc.AuthRequest, _ string) (op.AuthRequest, error) {
	s := st.s
	settings, err := s.db.settings()
	if err != nil {
		return nil, oidc.ErrServerError().WithParent(err)
	}
	if !settings.AllowNew {
		return nil, oidc.ErrAccessDenied().WithDescription("New connections are turned off in Footbridge.")
	}
	if slices.Contains(in.Prompt, oidc.PromptNone) {
		return nil, oidc.ErrLoginRequired().WithDescription("Connections must be approved in the Footbridge app.")
	}
	if in.CodeChallenge == "" || in.CodeChallengeMethod != oidc.CodeChallengeMethodS256 {
		return nil, oidc.ErrInvalidRequest().WithDescription("PKCE with S256 is required.")
	}
	info, ok := infoFrom(ctx)
	if !ok {
		return nil, oidc.ErrServerError()
	}
	for _, requested := range info.Requested {
		if canonicalResource(requested) != info.Resource {
			return nil, oidc.ErrInvalidTarget().WithDescription("The resource must be %s.", info.Resource)
		}
	}
	record, err := s.db.client(in.ClientID)
	if err != nil {
		return nil, oidc.ErrInvalidClient()
	}
	scopes := []string{ScopeMCP}
	if slices.Contains(in.Scopes, oidc.ScopeOfflineAccess) && (&client{record}).allowsRefresh() {
		scopes = append(scopes, oidc.ScopeOfflineAccess)
	}
	id, err := randomToken(16)
	if err != nil {
		return nil, oidc.ErrServerError().WithParent(err)
	}
	code, err := matchCode()
	if err != nil {
		return nil, oidc.ErrServerError().WithParent(err)
	}
	now := s.now()
	req := &authRequest{
		ID:            id,
		ClientID:      record.ID,
		ClientName:    record.Name,
		RedirectURI:   in.RedirectURI,
		State:         in.State,
		Nonce:         in.Nonce,
		Scopes:        scopes,
		ResponseType:  in.ResponseType,
		ResponseMode:  in.ResponseMode,
		CodeChallenge: in.CodeChallenge,
		Resource:      info.Resource,
		Via:           info.Via,
		MatchCode:     code,
		CreatedAt:     now,
		ExpiresAt:     now.Add(pendingTTL),
		Status:        statusPending,
	}
	if err := s.addPending(req); err != nil {
		return nil, err
	}
	s.emit("oauth.pending", viewPending(req))
	return req.snapshot(), nil
}

func (st *storage) AuthRequestByID(_ context.Context, id string) (op.AuthRequest, error) {
	st.s.mu.Lock()
	defer st.s.mu.Unlock()
	req, ok := st.s.lookupPending(id)
	if !ok {
		return nil, errNotFound
	}
	return req.snapshot(), nil
}

func (st *storage) AuthRequestByCode(_ context.Context, code string) (op.AuthRequest, error) {
	s := st.s
	now := s.now()
	s.mu.Lock()
	entry, ok := s.codes[code]
	if !ok {
		s.mu.Unlock()
		return nil, errNotFound
	}
	if entry.consumed {
		entry.reused = true
		grantID := entry.grantID
		s.mu.Unlock()
		if grantID != "" {
			s.revokeGrant(grantID)
		}
		return nil, errors.New("authorization code was already used")
	}
	if !now.Before(entry.expires) {
		s.mu.Unlock()
		return nil, errors.New("authorization code expired")
	}
	entry.attempts++
	if entry.attempts > maxCodeAttempts {
		entry.consumed = true
		s.mu.Unlock()
		return nil, errors.New("authorization code attempts exceeded")
	}
	req := entry.req.snapshot()
	s.mu.Unlock()
	req.Code = code
	return req, nil
}

func (st *storage) SaveAuthCode(_ context.Context, id, code string) error {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.lookupPending(id)
	if !ok || !req.Done() {
		return errNotFound
	}
	req.Code = code
	s.codes[code] = &codeEntry{req: *req.snapshot(), expires: s.now().Add(codeTTL)}
	return nil
}

func (st *storage) DeleteAuthRequest(_ context.Context, id string) error {
	st.s.mu.Lock()
	defer st.s.mu.Unlock()
	delete(st.s.pending, id)
	return nil
}

func (st *storage) CreateAccessToken(ctx context.Context, request op.TokenRequest) (string, time.Time, error) {
	req, ok := request.(*authRequest)
	if !ok {
		return "", time.Time{}, oidc.ErrUnsupportedGrantType()
	}
	accessID, _, expires, err := st.s.createGrant(ctx, req, false)
	return accessID, expires, err
}

func (st *storage) CreateAccessAndRefreshTokens(ctx context.Context, request op.TokenRequest, current string) (string, string, time.Time, error) {
	switch req := request.(type) {
	case *authRequest:
		return st.s.createGrant(ctx, req, true)
	case *refreshRequest:
		return st.s.rotate(ctx, req, current)
	default:
		return "", "", time.Time{}, oidc.ErrUnsupportedGrantType()
	}
}

func (st *storage) TokenRequestByRefreshToken(ctx context.Context, token string) (op.RefreshTokenRequest, error) {
	s := st.s
	if !strings.HasPrefix(token, "yr_") {
		return nil, errNotFound
	}
	key := digest(token)
	record, grant, err := s.db.refresh(key)
	if err != nil {
		return nil, errNotFound
	}
	if record.ConsumedAt != nil {
		s.revokeGrant(grant.ID)
		return nil, errRefreshReuse
	}
	if !s.now().Before(record.ExpiresAt) {
		return nil, errors.New("refresh token expired")
	}
	if _, err := s.store.OAuthPrincipal(grant.FootbridgeClientID, grant.Generation); err != nil {
		s.revokeGrant(grant.ID)
		return nil, errors.New("connection is no longer authorized")
	}
	info, ok := infoFrom(ctx)
	if !ok || info.Resource != grant.Resource {
		return nil, errors.New("refresh token is for a different resource")
	}
	return &refreshRequest{grant: grant, tokenKey: key, scopes: cloneStrings(grant.Scopes)}, nil
}

func (st *storage) TerminateSession(context.Context, string, string) error { return nil }

func (st *storage) RevokeToken(_ context.Context, token, _, clientID string) *oidc.Error {
	s := st.s
	switch {
	case strings.HasPrefix(token, "yr_"):
		_, grant, err := s.db.refresh(digest(token))
		if err != nil {
			return nil
		}
		if grant.OAuthClientID != clientID {
			return oidc.ErrInvalidClient().WithDescription("token was issued to another client")
		}
		s.revokeGrant(grant.ID)
	case strings.HasPrefix(token, "at_"):
		key := digest(token)
		_, grant, err := s.db.access(key)
		if err != nil {
			return nil
		}
		if grant.OAuthClientID != clientID {
			return oidc.ErrInvalidClient().WithDescription("token was issued to another client")
		}
		if err := s.db.deleteAccess(key); err != nil {
			return oidc.ErrServerError().WithParent(err)
		}
	}
	return nil
}

func (st *storage) GetRefreshTokenInfo(_ context.Context, _ string, token string) (string, string, error) {
	if !strings.HasPrefix(token, "yr_") {
		return "", "", op.ErrInvalidRefreshToken
	}
	_, grant, err := st.s.db.refresh(digest(token))
	if err != nil {
		return "", "", op.ErrInvalidRefreshToken
	}
	return grant.FootbridgeClientID, token, nil
}

func (st *storage) SigningKey(context.Context) (op.SigningKey, error) { return st.s.key, nil }

func (st *storage) SignatureAlgorithms(context.Context) ([]jose.SignatureAlgorithm, error) {
	return []jose.SignatureAlgorithm{jose.ES256}, nil
}

func (st *storage) KeySet(context.Context) ([]op.Key, error) {
	return []op.Key{publicKey{st.s.key}}, nil
}

func (st *storage) GetClientByClientID(_ context.Context, id string) (op.Client, error) {
	record, err := st.s.db.client(id)
	if err != nil {
		return nil, errors.New("unknown client")
	}
	return &client{record: record}, nil
}

func (st *storage) AuthorizeClientIDSecret(_ context.Context, id, secret string) error {
	record, err := st.s.db.client(id)
	if err != nil || record.AuthMethod == oidc.AuthMethodNone || record.SecretDigest == "" {
		return errors.New("invalid client credentials")
	}
	if subtle.ConstantTimeCompare([]byte(digest(secret)), []byte(record.SecretDigest)) != 1 {
		return errors.New("invalid client credentials")
	}
	return nil
}

func (st *storage) SetUserinfoFromScopes(context.Context, *oidc.UserInfo, string, string, []string) error {
	return nil
}

func (st *storage) SetUserinfoFromToken(context.Context, *oidc.UserInfo, string, string, string) error {
	return errors.New("userinfo is not supported")
}

func (st *storage) SetIntrospectionFromToken(context.Context, *oidc.IntrospectionResponse, string, string, string) error {
	return errors.New("introspection is not supported")
}

func (st *storage) GetPrivateClaimsFromScopes(context.Context, string, string, []string) (map[string]any, error) {
	return nil, nil
}

func (st *storage) GetKeyByIDAndClientID(context.Context, string, string) (*jose.JSONWebKey, error) {
	return nil, errors.New("client keys are not supported")
}

func (st *storage) ValidateJWTProfileScopes(context.Context, string, []string) ([]string, error) {
	return nil, errors.New("JWT profile grants are not supported")
}

func (st *storage) Health(context.Context) error { return nil }

// ---- token issuance --------------------------------------------------------

// createGrant redeems an approved authorization code into a new connection.
func (s *Server) createGrant(ctx context.Context, req *authRequest, withRefresh bool) (string, string, time.Time, error) {
	info, ok := infoFrom(ctx)
	if !ok || info.Resource != req.Resource {
		return "", "", time.Time{}, oidc.ErrInvalidGrant().WithDescription("The code was issued for a different resource.")
	}
	if _, err := s.store.OAuthPrincipal(req.Subject, req.Generation); err != nil {
		return "", "", time.Time{}, oidc.ErrInvalidGrant().WithDescription("The linked Footbridge client is no longer authorized.")
	}
	if err := s.consumeCode(req.Code); err != nil {
		return "", "", time.Time{}, err
	}
	grantID, err := randomToken(12)
	if err != nil {
		return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
	}
	accessID, err := randomToken(32)
	if err != nil {
		return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
	}
	accessID = "at_" + accessID
	now := s.now()
	grant := grantRecord{
		ID:                 "oc_" + grantID,
		OAuthClientID:      req.ClientID,
		ClientName:         req.ClientName,
		RedirectHost:       redirectHost(req.RedirectURI),
		FootbridgeClientID: req.Subject,
		Generation:         req.Generation,
		Resource:           req.Resource,
		Scopes:             cloneStrings(req.Scopes),
		Via:                req.Via,
		CreatedAt:          now,
		LastUsedAt:         now,
	}
	access := accessRecord{GrantID: grant.ID, ExpiresAt: now.Add(accessTokenTTL)}
	var refreshToken, refreshKey string
	var refresh *refreshRecord
	if withRefresh {
		token, err := randomToken(32)
		if err != nil {
			return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
		}
		refreshToken = "yr_" + token
		refreshKey = digest(refreshToken)
		refresh = &refreshRecord{GrantID: grant.ID, ExpiresAt: now.Add(refreshTokenTTL)}
	}
	if err := s.db.createGrant(grant, digest(accessID), access, refreshKey, refresh); err != nil {
		return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
	}
	if err := s.finishCode(req.Code, grant.ID); err != nil {
		return "", "", time.Time{}, err
	}
	s.emit("oauth.changed", nil)
	return accessID, refreshToken, access.ExpiresAt, nil
}

// rotate exchanges a refresh token for a new access and refresh token.
func (s *Server) rotate(_ context.Context, req *refreshRequest, current string) (string, string, time.Time, error) {
	if digest(current) != req.tokenKey {
		return "", "", time.Time{}, oidc.ErrInvalidGrant()
	}
	accessID, err := randomToken(32)
	if err != nil {
		return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
	}
	accessID = "at_" + accessID
	token, err := randomToken(32)
	if err != nil {
		return "", "", time.Time{}, oidc.ErrServerError().WithParent(err)
	}
	refreshToken := "yr_" + token
	now := s.now()
	access := accessRecord{GrantID: req.grant.ID, ExpiresAt: now.Add(accessTokenTTL)}
	refresh := refreshRecord{GrantID: req.grant.ID, ExpiresAt: now.Add(refreshTokenTTL)}
	revoked, err := s.db.rotateRefresh(req.tokenKey, now, digest(accessID), access, digest(refreshToken), refresh)
	if revoked != "" {
		s.emit("oauth.changed", nil)
	}
	if err != nil {
		return "", "", time.Time{}, oidc.ErrInvalidGrant().WithParent(err)
	}
	s.touch(req.grant.ID)
	return accessID, refreshToken, access.ExpiresAt, nil
}
