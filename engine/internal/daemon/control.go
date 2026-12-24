package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/integrations"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// ControlProtocolVersion is reported by the hello operation.
const ControlProtocolVersion = 1

const maxControlLine = 1 << 20

// OpHandler serves one control operation.
type OpHandler func(ctx context.Context, params json.RawMessage) (any, error)

// ControlError is a structured control-channel failure.
type ControlError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ControlError) Error() string { return e.Code + ": " + e.Message }

// Invalid returns an invalid-request control error.
func Invalid(format string, args ...any) error {
	return &ControlError{Code: "invalid", Message: fmt.Sprintf(format, args...)}
}

// NotFound returns a not-found control error.
func NotFound(message string) error { return &ControlError{Code: "not_found", Message: message} }

type controlRequest struct {
	ID     json.RawMessage `json:"id"`
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params"`
}

type controlResponse struct {
	ID     json.RawMessage `json:"id"`
	OK     bool            `json:"ok"`
	Result any             `json:"result,omitempty"`
	Error  *ControlError   `json:"error,omitempty"`
}

type controlEvent struct {
	Event string `json:"event"`
	Data  any    `json:"data,omitempty"`
}

// RegisterOp adds a control operation. It must be called before ServeControl.
func (d *Daemon) RegisterOp(name string, handler OpHandler) { d.ops[name] = handler }

// ServeControl serves newline-delimited JSON requests from r and writes
// responses and events to w until r is closed or the shutdown op runs. The
// channel is private to the parent process; it is never reachable over a
// network or through MCP.
func (d *Daemon) ServeControl(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var writeMu sync.Mutex
	encoder := json.NewEncoder(w)
	write := func(value any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = encoder.Encode(value)
	}
	d.mu.Lock()
	d.notify = func(event string, data any) { write(controlEvent{Event: event, Data: data}) }
	d.controlActive = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.notify = func(string, any) {}
		d.controlActive = false
		d.mu.Unlock()
	}()

	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64<<10), maxControlLine)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
		readErr <- scanner.Err()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case line := <-lines:
			if len(line) == 0 {
				continue
			}
			var request controlRequest
			if err := json.Unmarshal(line, &request); err != nil || request.Op == "" {
				write(controlResponse{ID: request.ID, Error: &ControlError{Code: "invalid", Message: "malformed control request"}})
				continue
			}
			if request.Op == "shutdown" {
				write(controlResponse{ID: request.ID, OK: true})
				return nil
			}
			handler, ok := d.ops[request.Op]
			if !ok {
				write(controlResponse{ID: request.ID, Error: &ControlError{Code: "unknown_op", Message: "unknown control operation"}})
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				result, err := handler(ctx, request.Params)
				if err != nil {
					write(controlResponse{ID: request.ID, Error: toControlError(err)})
					return
				}
				if authorizationOps[request.Op] {
					for _, fn := range d.authChanged {
						fn()
					}
				}
				write(controlResponse{ID: request.ID, OK: true, Result: result})
			}()
		}
	}
}

func toControlError(err error) *ControlError {
	var control *ControlError
	if errors.As(err, &control) {
		return control
	}
	var tool *tools.Error
	if errors.As(err, &tool) {
		return &ControlError{Code: string(tool.Code), Message: tool.Message}
	}
	switch {
	case errors.Is(err, identity.ErrClientNotFound):
		return &ControlError{Code: "not_found", Message: "the client was not found"}
	case errors.Is(err, identity.ErrUnknownIntegration):
		return &ControlError{Code: "invalid", Message: "unknown integration"}
	}
	return &ControlError{Code: "failed", Message: err.Error()}
}

// Decode parses control parameters strictly.
func Decode(raw json.RawMessage, into any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return Invalid("invalid parameters: %v", err)
	}
	return nil
}

// ListenerStatus describes one HTTP endpoint.
type ListenerStatus struct {
	Running     bool   `json:"running"`
	URL         string `json:"url,omitempty"`
	Fingerprint string `json:"certificate_sha256,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Status is the engine snapshot shown in the app.
type Status struct {
	Version              string                        `json:"version"`
	PID                  int                           `json:"pid"`
	ControlProtocol      int                           `json:"control_protocol"`
	Local                ListenerStatus                `json:"local"`
	Network              ListenerStatus                `json:"network"`
	Integrations         map[identity.Integration]bool `json:"integrations"`
	InteractiveUIDefault bool                          `json:"interactive_ui_default"`
	Clients              int                           `json:"clients"`
	Services             map[string]any                `json:"services"`
	SecretsUnlocked      bool                          `json:"secrets_unlocked"`
}

// ClientInfo is a client as shown in the app.
type ClientInfo struct {
	identity.Client
	LastUsedAt     *time.Time `json:"last_used_at"`
	LastVia        string     `json:"last_via,omitempty"`
	RecentlyActive bool       `json:"recently_active"`
}

// statusProviders let subsystems add to Status.Services.
type statusProvider struct {
	name string
	get  func() any
}

// AddStatus registers a subsystem status section.
func (d *Daemon) AddStatus(name string, get func() any) {
	d.statusProviders = append(d.statusProviders, statusProvider{name: name, get: get})
}

// OnClientRemoved registers cleanup for deleted clients.
func (d *Daemon) OnClientRemoved(fn func(clientID string)) {
	d.clientRemoved = append(d.clientRemoved, fn)
}

// authorizationOps change which clients may use which integrations.
var authorizationOps = map[string]bool{
	"clients.revoke": true, "clients.delete": true, "clients.grant": true, "integrations.set": true,
	"clients.access": true,
}

// OnAuthorizationChanged registers a callback run after any control operation
// that can narrow client access, so queued background work is re-checked.
func (d *Daemon) OnAuthorizationChanged(fn func()) {
	d.authChanged = append(d.authChanged, fn)
}

// OnConfigChanged registers a callback for applied configuration changes.
func (d *Daemon) OnConfigChanged(fn func(old, updated Config)) {
	d.configChanged = append(d.configChanged, fn)
}

// Status returns the current engine snapshot.
func (d *Daemon) Status() Status {
	d.mu.Lock()
	local, network, networkErr, enabled := d.local, d.network, d.networkErr, d.config.Network.Enabled
	d.mu.Unlock()
	status := Status{
		Version:              d.opts.Version,
		PID:                  os.Getpid(),
		ControlProtocol:      ControlProtocolVersion,
		Integrations:         d.store.EnabledIntegrations(),
		InteractiveUIDefault: d.store.Settings().InteractiveUIDefault,
		Clients:              len(d.store.Clients()),
		Services:             map[string]any{},
		SecretsUnlocked:      d.sealer.Unlocked(),
	}
	if local != nil {
		status.Local = ListenerStatus{Running: true, URL: local.url}
	}
	if network != nil {
		status.Network = ListenerStatus{Running: true, URL: network.url, Fingerprint: network.fingerprint}
	} else if enabled {
		status.Network.Error = networkErr
	}
	for _, provider := range d.statusProviders {
		status.Services[provider.name] = provider.get()
	}
	return status
}

func (d *Daemon) clientInfos() []ClientInfo {
	clients := d.store.Clients()
	out := make([]ClientInfo, 0, len(clients))
	now := d.Now()
	for _, client := range clients {
		info := ClientInfo{Client: client}
		if use, ok := d.activity.lastUse(client.ID); ok {
			at := use.LastUsedAt
			info.LastUsedAt = &at
			info.LastVia = use.Via
			info.RecentlyActive = now.Sub(at) < 5*time.Minute
		}
		out = append(out, info)
	}
	return out
}

func (d *Daemon) findClient(id string) (ClientInfo, error) {
	for _, info := range d.clientInfos() {
		if info.ID == id {
			return info, nil
		}
	}
	return ClientInfo{}, identity.ErrClientNotFound
}

func (d *Daemon) registerCoreOps() {
	d.RegisterOp("hello", func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"version": d.opts.Version, "control_protocol": ControlProtocolVersion}, nil
	})
	d.RegisterOp("status", func(context.Context, json.RawMessage) (any, error) { return d.Status(), nil })
	d.RegisterOp("secrets.unlock", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Key string `json:"key"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		key, err := base64.StdEncoding.DecodeString(in.Key)
		if err != nil {
			return nil, Invalid("the key must be base64")
		}
		if err := d.sealer.Unlock(key); err != nil {
			return nil, Invalid("%v", err)
		}
		return map[string]any{"unlocked": true}, nil
	})
	d.RegisterOp("tools.list", func(context.Context, json.RawMessage) (any, error) {
		type entry struct {
			Name        string               `json:"name"`
			Title       string               `json:"title"`
			Integration identity.Integration `json:"integration"`
			ReadOnly    bool                 `json:"read_only"`
		}
		out := []entry{}
		for _, tool := range d.registry.All() {
			out = append(out, entry{Name: tool.Name, Title: tool.Title, Integration: tool.Integration, ReadOnly: tool.ReadOnly})
		}
		return map[string]any{"items": out}, nil
	})

	d.RegisterOp("clients.list", func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"items": d.clientInfos()}, nil
	})
	d.RegisterOp("clients.create", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Name               string                                        `json:"name"`
			Grants             []identity.Integration                        `json:"grants"`
			Access             map[identity.Integration]identity.AccessLevel `json:"access"`
			ICloudDriveFolders []string                                      `json:"icloud_drive_folders"`
			ICloudDriveWrite   bool                                          `json:"icloud_drive_write"`
			ICloudDriveShare   bool                                          `json:"icloud_drive_share"`
			LocationPrecision  identity.LocationPrecision                    `json:"location_precision"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		for _, grant := range in.Grants {
			if _, err := identity.ParseIntegration(string(grant)); err != nil {
				return nil, Invalid("unknown integration %q", grant)
			}
			if _, duplicate := in.Access[grant]; duplicate {
				return nil, Invalid("choose either grants or access for %q", grant)
			}
		}
		for integration, access := range in.Access {
			if err := identity.ValidateAccess(integration, access); err != nil {
				return nil, Invalid("%v", err)
			}
		}
		if _, explicit := in.Access[identity.ICloudDrive]; explicit && in.ICloudDriveWrite {
			return nil, Invalid("choose either iCloud Drive access or icloud_drive_write")
		}
		folders, err := canonicalICloudDriveFolders(in.ICloudDriveFolders)
		if err != nil {
			return nil, err
		}
		if in.LocationPrecision == "" {
			in.LocationPrecision = identity.LocationPrecise
		}
		if in.LocationPrecision != identity.LocationPrecise && in.LocationPrecision != identity.LocationApproximate {
			return nil, Invalid("location_precision must be precise or approximate")
		}
		client, key, err := d.store.CreateClient(in.Name)
		if err != nil {
			return nil, err
		}
		for _, grant := range in.Grants {
			if err := d.store.SetGrant(client.ID, grant, true); err != nil {
				return nil, err
			}
		}
		for integration, access := range in.Access {
			if err := d.store.SetAccess(client.ID, integration, access); err != nil {
				return nil, err
			}
		}
		if len(folders) > 0 {
			if err := d.store.SetICloudDriveFolders(client.ID, folders); err != nil {
				return nil, err
			}
		}
		if in.ICloudDriveWrite {
			if err := d.store.SetICloudDriveWrite(client.ID, true); err != nil {
				return nil, err
			}
		}
		if in.ICloudDriveShare {
			if err := d.store.SetICloudDriveShare(client.ID, true); err != nil {
				return nil, err
			}
		}
		if in.LocationPrecision == identity.LocationApproximate {
			if err := d.store.SetLocationPrecision(client.ID, in.LocationPrecision); err != nil {
				return nil, err
			}
		}
		info, err := d.findClient(client.ID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"client": info, "api_key": key}, nil
	})
	d.RegisterOp("clients.rename", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct{ ID, Name string }
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.RenameClient(in.ID, in.Name); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.rotate", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct{ ID string }
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		key, err := d.store.RotateCredential(in.ID)
		if err != nil {
			return nil, err
		}
		info, err := d.findClient(in.ID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"client": info, "api_key": key}, nil
	})
	d.RegisterOp("clients.revoke", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct{ ID string }
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.RevokeCredential(in.ID); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.delete", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct{ ID string }
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.DeleteClient(in.ID); err != nil {
			return nil, err
		}
		d.activity.forget(in.ID)
		for _, fn := range d.clientRemoved {
			fn(in.ID)
		}
		return map[string]any{"deleted": true}, nil
	})
	d.RegisterOp("clients.grant", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID          string               `json:"id"`
			Integration identity.Integration `json:"integration"`
			Enabled     bool                 `json:"enabled"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.SetGrant(in.ID, in.Integration, in.Enabled); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.access", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID          string               `json:"id"`
			Integration identity.Integration `json:"integration"`
			Access      identity.AccessLevel `json:"access"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := identity.ValidateAccess(in.Integration, in.Access); err != nil {
			return nil, Invalid("%v", err)
		}
		if err := d.store.SetAccess(in.ID, in.Integration, in.Access); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.icloud_drive_write", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.SetICloudDriveWrite(in.ID, in.Enabled); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.icloud_drive_share", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.SetICloudDriveShare(in.ID, in.Enabled); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.icloud_drive_folders", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID      string   `json:"id"`
			Folders []string `json:"folders"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		folders, err := canonicalICloudDriveFolders(in.Folders)
		if err != nil {
			return nil, err
		}
		if err := d.store.SetICloudDriveFolders(in.ID, folders); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.location_precision", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID        string                     `json:"id"`
			Precision identity.LocationPrecision `json:"precision"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if in.Precision != identity.LocationPrecise && in.Precision != identity.LocationApproximate {
			return nil, Invalid("precision must be precise or approximate")
		}
		if err := d.store.SetLocationPrecision(in.ID, in.Precision); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("clients.preferences", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			ID            string                           `json:"id"`
			InteractiveUI identity.InteractiveUIPreference `json:"interactive_ui"`
			LowContext    bool                             `json:"low_context"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if err := d.store.SetClientPreferences(in.ID, in.InteractiveUI, in.LowContext); err != nil {
			return nil, err
		}
		return d.findClient(in.ID)
	})
	d.RegisterOp("integrations.set", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Integration identity.Integration `json:"integration"`
			Enabled     bool                 `json:"enabled"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if in.Enabled && in.Integration == identity.WhatsApp && !d.apps.whatsAppInstalled(true) {
			return nil, &tools.Error{Code: tools.CodeSourceUnavailable, Message: "WhatsApp for Mac isn't installed. Install it from the App Store, then turn WhatsApp on."}
		}
		if err := d.store.SetIntegrationEnabled(in.Integration, in.Enabled); err != nil {
			return nil, err
		}
		return map[string]any{"integrations": d.store.EnabledIntegrations()}, nil
	})

	d.RegisterOp("settings.get", func(context.Context, json.RawMessage) (any, error) {
		return d.settingsView(), nil
	})
	d.RegisterOp("settings.update", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			InteractiveUIDefault  *bool          `json:"interactive_ui_default"`
			WhatsAppVoiceLanguage *string        `json:"whatsapp_voice_language"`
			AttachmentFolders     *[]string      `json:"attachment_folders"`
			LocalPort             *int           `json:"local_port"`
			Network               *NetworkConfig `json:"network"`
			Remote                *RemoteConfig  `json:"remote"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		voiceLanguage := ""
		if in.WhatsAppVoiceLanguage != nil {
			voiceLanguage = strings.TrimSpace(*in.WhatsAppVoiceLanguage)
			if voiceLanguage != "" && !integrations.ValidVoiceLanguage(voiceLanguage) {
				return nil, Invalid("whatsapp_voice_language must be a language code such as ar-SA or en-US")
			}
		}
		if in.InteractiveUIDefault != nil {
			if err := d.store.SetInteractiveUIDefault(*in.InteractiveUIDefault); err != nil {
				return nil, err
			}
		}
		if in.WhatsAppVoiceLanguage != nil {
			if err := d.store.SetWhatsAppVoiceLanguage(voiceLanguage); err != nil {
				return nil, err
			}
		}
		if in.AttachmentFolders == nil && in.LocalPort == nil && in.Network == nil && in.Remote == nil {
			return d.settingsView(), nil
		}
		updated := d.Config()
		if in.AttachmentFolders != nil {
			folders, err := canonicalFolders(*in.AttachmentFolders, "attachment")
			if err != nil {
				return nil, err
			}
			updated.AttachmentFolders = folders
		}
		if in.LocalPort != nil {
			updated.LocalPort = *in.LocalPort
		}
		if in.Network != nil {
			network := *in.Network
			if network.Allowlist == nil {
				network.Allowlist = []string{}
			}
			if network.Hostnames == nil {
				network.Hostnames = []string{}
			}
			if network.TLSMode == "" {
				network.TLSMode = TLSSelfSigned
			}
			updated.Network = network
		}
		if in.Remote != nil {
			updated.Remote = *in.Remote
		}
		if err := d.ApplyConfig(updated); err != nil {
			return nil, err
		}
		return d.settingsView(), nil
	})
	d.RegisterOp("activity.recent", func(_ context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Limit    int    `json:"limit"`
			ClientID string `json:"client_id"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if in.Limit <= 0 || in.Limit > recentAuditLimit {
			in.Limit = 100
		}
		return map[string]any{"items": d.activity.recentEntries(in.Limit, in.ClientID)}, nil
	})
	d.RegisterOp("activity.clear", func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"cleared": true}, d.activity.clearAudit()
	})
}

type settingsView struct {
	Config
	InteractiveUIDefault  bool   `json:"interactive_ui_default"`
	WhatsAppVoiceLanguage string `json:"whatsapp_voice_language"`
}

func (d *Daemon) settingsView() settingsView {
	settings := d.store.Settings()
	return settingsView{Config: d.Config(), InteractiveUIDefault: settings.InteractiveUIDefault, WhatsAppVoiceLanguage: settings.WhatsAppVoiceLanguage}
}

// ApplyConfig validates, persists, and applies a configuration.
func (d *Daemon) ApplyConfig(updated Config) error {
	if err := updated.Validate(); err != nil {
		return Invalid("%v", err)
	}
	d.applyMu.Lock()
	defer d.applyMu.Unlock()
	old := d.Config()
	if old.LocalPort != updated.LocalPort {
		if err := d.rebindLocal(updated.LocalPort); err != nil {
			return &ControlError{Code: "port_unavailable", Message: err.Error()}
		}
	}
	if err := writePrivateJSON(filepath.Join(d.opts.SupportDir, "config.json"), updated); err != nil {
		return err
	}
	d.mu.Lock()
	d.config = cloneConfig(updated)
	d.mu.Unlock()
	if !networkEqual(old.Network, updated.Network) {
		d.mu.Lock()
		previous := d.network
		d.network = nil
		d.networkErr = ""
		d.mu.Unlock()
		previous.shutdown()
		if updated.Network.Enabled {
			if err := d.startNetwork(updated.Network); err != nil {
				d.mu.Lock()
				d.networkErr = err.Error()
				d.mu.Unlock()
			}
		}
	}
	for _, fn := range d.configChanged {
		fn(old, updated)
	}
	if old.LocalPort != updated.LocalPort {
		_ = d.writeRuntime()
	}
	d.Notify("status", d.Status())
	return nil
}

func (d *Daemon) rebindLocal(port int) error {
	d.mu.Lock()
	previous := d.local
	d.config.LocalPort = port
	d.mu.Unlock()
	previous.shutdown()
	if err := d.startLocal(); err != nil {
		d.mu.Lock()
		d.config.LocalPort = previous.port()
		d.mu.Unlock()
		if restoreErr := d.startLocal(); restoreErr != nil {
			d.Logf("could not restore the local listener: %v", restoreErr)
		}
		return err
	}
	return nil
}

func networkEqual(a, b NetworkConfig) bool {
	return a.Enabled == b.Enabled && a.Address == b.Address && a.Port == b.Port && a.TLSMode == b.TLSMode &&
		a.CertFile == b.CertFile && a.KeyFile == b.KeyFile && slices.Equal(a.Allowlist, b.Allowlist) && slices.Equal(a.Hostnames, b.Hostnames)
}

func canonicalICloudDriveFolders(folders []string) ([]string, error) {
	if len(folders) > identity.MaxICloudDriveFolders {
		return nil, Invalid("at most %d iCloud Drive folders are allowed", identity.MaxICloudDriveFolders)
	}
	return canonicalFolders(folders, "iCloud Drive")
}

func canonicalFolders(folders []string, purpose string) ([]string, error) {
	out := []string{}
	for _, folder := range folders {
		if !filepath.IsAbs(folder) {
			return nil, Invalid("%s folders must be absolute paths", purpose)
		}
		resolved, err := filepath.EvalSymlinks(folder)
		if err != nil {
			return nil, Invalid("%s folder %q is not available", purpose, folder)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, Invalid("%s path %q is not a folder", purpose, folder)
		}
		if resolved == "/" {
			return nil, Invalid("the whole disk cannot be an approved %s folder", purpose)
		}
		if !slices.Contains(out, resolved) {
			out = append(out, resolved)
		}
	}
	return out, nil
}
