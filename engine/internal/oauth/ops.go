package oauth

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/daemon"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// Register wires the server into the engine: HTTP routes, bearer-token
// resolution, control operations, status, and authorization hooks. It must
// be called before the daemon starts.
func Register(d *daemon.Daemon, s *Server) {
	s.setNotify(d.Notify)
	d.AddService(s)
	for pattern, handler := range s.Routes() {
		d.Handle(pattern, handler)
	}
	d.SetBearer(s.Authenticate)
	d.SetResourceMetadata(s.ResourceMetadataURL)
	d.AddStatus("oauth", func() any { return s.Status() })
	d.OnClientRemoved(s.ClientRemoved)
	d.OnAuthorizationChanged(s.AuthorizationChanged)
	d.RegisterOp("oauth.pending", s.opPending)
	d.RegisterOp("oauth.approve", s.opApprove)
	d.RegisterOp("oauth.deny", s.opDeny)
	d.RegisterOp("oauth.connections", s.opConnections)
	d.RegisterOp("oauth.disconnect", s.opDisconnect)
	d.RegisterOp("oauth.settings", s.opSettings)
	d.RegisterOp("oauth.settings.set", s.opSetSettings)
}

// PendingView is a connection request awaiting the owner's decision. The
// client name is supplied by the requesting software and is untrusted.
type PendingView struct {
	ID            string    `json:"id"`
	ClientName    string    `json:"client_name"`
	OAuthClientID string    `json:"oauth_client_id"`
	RedirectHost  string    `json:"redirect_host"`
	Via           string    `json:"via"`
	Resource      string    `json:"resource"`
	MatchCode     string    `json:"match_code"`
	Scopes        []string  `json:"scopes"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

func viewPending(req *authRequest) PendingView {
	return PendingView{
		ID:            req.ID,
		ClientName:    req.ClientName,
		OAuthClientID: req.ClientID,
		RedirectHost:  redirectHost(req.RedirectURI),
		Via:           req.Via,
		Resource:      req.Resource,
		MatchCode:     req.MatchCode,
		Scopes:        cloneStrings(req.Scopes),
		CreatedAt:     req.CreatedAt,
		ExpiresAt:     req.ExpiresAt,
	}
}

// ConnectionView is an approved OAuth connection.
type ConnectionView struct {
	ID               string    `json:"id"`
	ClientID         string    `json:"client_id"`
	FootbridgeClient string    `json:"client_name"`
	OAuthClient      string    `json:"oauth_client_name"`
	OAuthClientID    string    `json:"oauth_client_id"`
	RedirectHost     string    `json:"redirect_host"`
	Resource         string    `json:"resource"`
	Via              string    `json:"via"`
	Refreshable      bool      `json:"refreshable"`
	CreatedAt        time.Time `json:"created_at"`
	LastUsedAt       time.Time `json:"last_used_at"`
}

// StatusView summarizes OAuth state for the engine status snapshot.
type StatusView struct {
	AllowNew    bool `json:"allow_new"`
	Pending     int  `json:"pending"`
	Connections int  `json:"connections"`
}

// Status reports counts for the app's status display.
func (s *Server) Status() StatusView {
	settings, _ := s.db.settings()
	grants, _ := s.db.grants()
	return StatusView{AllowNew: settings.AllowNew, Pending: len(s.pendingViews()), Connections: len(grants)}
}

func (s *Server) pendingViews() []PendingView {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	views := []PendingView{}
	for _, req := range s.pending {
		if req.Status == statusPending && now.Before(req.ExpiresAt) {
			views = append(views, viewPending(req))
		}
	}
	slices.SortFunc(views, func(a, b PendingView) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return views
}

// ClientRemoved deletes every connection and in-flight approval for a
// deleted Footbridge client.
func (s *Server) ClientRemoved(clientID string) {
	s.mu.Lock()
	for id, req := range s.pending {
		if req.Subject == clientID {
			delete(s.pending, id)
		}
	}
	for code, entry := range s.codes {
		if entry.req.Subject == clientID {
			delete(s.codes, code)
		}
	}
	s.mu.Unlock()
	removed, err := s.db.deleteGrants(func(grant grantRecord) bool { return grant.FootbridgeClientID == clientID })
	if err != nil {
		s.logf("oauth: remove connections for deleted client failed: %v", err)
	}
	if len(removed) > 0 {
		s.emit("oauth.changed", nil)
	}
}

// AuthorizationChanged removes connections whose client was revoked or
// rotated. Tokens are already rejected at use; this keeps the list accurate.
func (s *Server) AuthorizationChanged() {
	removed, err := s.purgeInvalid()
	if err != nil {
		s.logf("oauth: purge connections failed: %v", err)
	}
	if removed > 0 {
		s.emit("oauth.changed", nil)
	}
}

func (s *Server) purgeInvalid() (int, error) {
	removed, err := s.db.deleteGrants(func(grant grantRecord) bool {
		_, err := s.store.OAuthPrincipal(grant.FootbridgeClientID, grant.Generation)
		return err != nil
	})
	return len(removed), err
}

// ---- control operations ----------------------------------------------------

func (s *Server) opPending(context.Context, json.RawMessage) (any, error) {
	return map[string]any{"requests": s.pendingViews()}, nil
}

type approveParams struct {
	RequestID string                                        `json:"request_id"`
	ClientID  string                                        `json:"client_id"`
	Name      string                                        `json:"name"`
	Grants    []string                                      `json:"grants"`
	Access    map[identity.Integration]identity.AccessLevel `json:"access"`
}

func (s *Server) opApprove(_ context.Context, raw json.RawMessage) (any, error) {
	var params approveParams
	if err := daemon.Decode(raw, &params); err != nil {
		return nil, err
	}
	if params.RequestID == "" {
		return nil, daemon.Invalid("request_id is required")
	}
	if (params.ClientID == "") == (params.Name == "") {
		return nil, daemon.Invalid("provide either client_id (link an existing client) or name (create a client)")
	}
	if !s.isPending(params.RequestID) {
		return nil, daemon.NotFound("the connection request is no longer waiting for approval")
	}
	var subject string
	var generation int64
	created := false
	if params.ClientID != "" {
		if len(params.Grants) > 0 || len(params.Access) > 0 {
			return nil, daemon.Invalid("grants apply only when creating a client; change an existing client's apps in Clients")
		}
		index := slices.IndexFunc(s.store.Clients(), func(c identity.Client) bool { return c.ID == params.ClientID })
		if index < 0 {
			return nil, daemon.NotFound("client not found")
		}
		client := s.store.Clients()[index]
		if !client.Active {
			return nil, daemon.Invalid("the client's credentials are revoked; rotate its key before linking a connection")
		}
		subject, generation = client.ID, client.Generation
	} else {
		integrations := make([]identity.Integration, 0, len(params.Grants))
		for _, name := range params.Grants {
			integration, err := identity.ParseIntegration(name)
			if err != nil {
				return nil, daemon.Invalid("unknown integration %q", name)
			}
			integrations = append(integrations, integration)
			if _, duplicate := params.Access[integration]; duplicate {
				return nil, daemon.Invalid("choose either grants or access for %q", integration)
			}
		}
		for integration, access := range params.Access {
			if err := identity.ValidateAccess(integration, access); err != nil {
				return nil, daemon.Invalid("%v", err)
			}
		}
		client, _, err := s.store.CreateClient(params.Name)
		if err != nil {
			return nil, daemon.Invalid("%v", err)
		}
		for _, integration := range integrations {
			if err := s.store.SetGrant(client.ID, integration, true); err != nil {
				_ = s.store.DeleteClient(client.ID)
				return nil, err
			}
		}
		for integration, access := range params.Access {
			if err := s.store.SetAccess(client.ID, integration, access); err != nil {
				return nil, err
			}
		}
		subject, generation, created = client.ID, client.Generation, true
	}
	now := s.now()
	s.mu.Lock()
	req, ok := s.lookupPending(params.RequestID)
	if ok && req.Status == statusPending {
		req.Status = statusApproved
		req.Subject = subject
		req.Generation = generation
		req.AuthTime = now
	} else {
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		if created {
			_ = s.store.DeleteClient(subject)
		}
		return nil, daemon.NotFound("the connection request is no longer waiting for approval")
	}
	s.emit("oauth.changed", nil)
	return map[string]any{"client_id": subject, "created": created}, nil
}

type requestParams struct {
	RequestID string `json:"request_id"`
}

func (s *Server) opDeny(_ context.Context, raw json.RawMessage) (any, error) {
	var params requestParams
	if err := daemon.Decode(raw, &params); err != nil {
		return nil, err
	}
	s.mu.Lock()
	req, ok := s.lookupPending(params.RequestID)
	if ok && req.Status == statusPending {
		req.Status = statusDenied
	} else {
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		return nil, daemon.NotFound("the connection request is no longer waiting for approval")
	}
	s.emit("oauth.changed", nil)
	return map[string]any{"denied": true}, nil
}

func (s *Server) isPending(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	req, ok := s.lookupPending(id)
	return ok && req.Status == statusPending
}

func (s *Server) opConnections(context.Context, json.RawMessage) (any, error) {
	if _, err := s.purgeInvalid(); err != nil {
		return nil, err
	}
	grants, err := s.db.grants()
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, client := range s.store.Clients() {
		names[client.ID] = client.Name
	}
	views := make([]ConnectionView, 0, len(grants))
	for _, grant := range grants {
		views = append(views, ConnectionView{
			ID:               grant.ID,
			ClientID:         grant.FootbridgeClientID,
			FootbridgeClient: names[grant.FootbridgeClientID],
			OAuthClient:      grant.ClientName,
			OAuthClientID:    grant.OAuthClientID,
			RedirectHost:     grant.RedirectHost,
			Resource:         grant.Resource,
			Via:              grant.Via,
			Refreshable:      slices.Contains(grant.Scopes, "offline_access"),
			CreatedAt:        grant.CreatedAt,
			LastUsedAt:       grant.LastUsedAt,
		})
	}
	slices.SortFunc(views, func(a, b ConnectionView) int { return b.LastUsedAt.Compare(a.LastUsedAt) })
	return map[string]any{"connections": views}, nil
}

type disconnectParams struct {
	ConnectionID string `json:"connection_id"`
}

func (s *Server) opDisconnect(_ context.Context, raw json.RawMessage) (any, error) {
	var params disconnectParams
	if err := daemon.Decode(raw, &params); err != nil {
		return nil, err
	}
	existed, err := s.db.deleteGrant(params.ConnectionID)
	if err != nil {
		return nil, err
	}
	if !existed {
		return nil, daemon.NotFound("connection not found")
	}
	s.emit("oauth.changed", nil)
	return map[string]any{"disconnected": true}, nil
}

func (s *Server) opSettings(context.Context, json.RawMessage) (any, error) {
	settings, err := s.db.settings()
	if err != nil {
		return nil, err
	}
	return map[string]any{"allow_new": settings.AllowNew}, nil
}

type settingsParams struct {
	AllowNew *bool `json:"allow_new"`
}

func (s *Server) opSetSettings(_ context.Context, raw json.RawMessage) (any, error) {
	var params settingsParams
	if err := daemon.Decode(raw, &params); err != nil {
		return nil, err
	}
	if params.AllowNew == nil {
		return nil, daemon.Invalid("allow_new is required")
	}
	if err := s.db.putSettings(settingsRecord{AllowNew: *params.AllowNew}); err != nil {
		return nil, err
	}
	if !*params.AllowNew {
		// Requests not yet approved can no longer complete.
		s.mu.Lock()
		for id, req := range s.pending {
			if req.Status == statusPending {
				delete(s.pending, id)
			}
		}
		s.mu.Unlock()
	}
	s.emit("oauth.changed", nil)
	return map[string]any{"allow_new": *params.AllowNew}, nil
}
