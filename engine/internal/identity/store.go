package identity

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Integration string

const (
	Contacts    Integration = "contacts"
	Calendar    Integration = "calendar"
	Reminders   Integration = "reminders"
	Notes       Integration = "notes"
	Mail        Integration = "mail"
	Messages    Integration = "messages"
	WhatsApp    Integration = "whatsapp"
	Shortcuts   Integration = "shortcuts"
	ICloudDrive Integration = "icloud_drive"
	Maps        Integration = "maps"
	Location    Integration = "location"
	Weather     Integration = "weather"
)

// AllIntegrations lists every integration in display order.
var AllIntegrations = []Integration{Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, Shortcuts, ICloudDrive, Maps, Location, Weather}

type AccessLevel string

const (
	AccessOff      AccessLevel = "off"
	AccessReadOnly AccessLevel = "read_only"
	AccessFull     AccessLevel = "full"
)

func (i Integration) SupportsAccessLevels() bool {
	switch i {
	case Messages, WhatsApp, Mail, Calendar, Reminders, Notes, Contacts, ICloudDrive:
		return true
	default:
		return false
	}
}

func ValidateAccess(integration Integration, access AccessLevel) error {
	if !knownIntegration(integration) {
		return ErrUnknownIntegration
	}
	switch access {
	case AccessOff, AccessFull:
	case AccessReadOnly:
		if !integration.SupportsAccessLevels() {
			return errors.New("this integration does not support read-only access")
		}
	default:
		return errors.New("access must be off, read_only, or full")
	}
	return nil
}

type InteractiveUIPreference string

const (
	InteractiveUIInherit InteractiveUIPreference = "inherit"
	InteractiveUIOn      InteractiveUIPreference = "on"
	InteractiveUIOff     InteractiveUIPreference = "off"
)

// LocationPrecision is how exactly the Location integration reports this
// Mac's position to a client. Empty means precise.
type LocationPrecision string

const (
	LocationPrecise     LocationPrecision = "precise"
	LocationApproximate LocationPrecision = "approximate"
)

type AuthMethod string

const (
	AuthAPIKey AuthMethod = "api_key"
	AuthOAuth  AuthMethod = "oauth"
)

var (
	ErrInvalidCredential  = errors.New("invalid credential")
	ErrIntegrationDenied  = errors.New("integration access denied")
	ErrUnknownIntegration = errors.New("unknown integration")
	ErrClientNotFound     = errors.New("client not found")
	ErrClientRevoked      = errors.New("client credential revoked")
)

const stateVersion = 3

type Client struct {
	ID                string               `json:"id"`
	Name              string               `json:"name"`
	CreatedAt         time.Time            `json:"created_at"`
	Active            bool                 `json:"active"`
	IntegrationGrants map[Integration]bool `json:"integration_grants"`
	// IntegrationAccess refines enabled grants. iCloud Drive uses its existing
	// write flag so folder changes and public sharing remain independent.
	IntegrationAccess map[Integration]AccessLevel `json:"integration_access,omitempty"`
	InteractiveUI     InteractiveUIPreference     `json:"interactive_ui"`
	LowContext        bool                        `json:"low_context"`
	Generation        int64                       `json:"generation"`
	// ICloudDriveFolders are the folders this client may read through the
	// iCloud Drive integration. Empty means none.
	ICloudDriveFolders []string `json:"icloud_drive_folders,omitempty"`
	// ICloudDriveWrite lets this client create, rename, move, copy, and trash
	// files and folders inside its iCloud Drive folders. Off by default.
	ICloudDriveWrite bool `json:"icloud_drive_write,omitempty"`
	// ICloudDriveShare lets this client turn files in its iCloud Drive folders
	// into public links that anyone holding the URL can open. Off by default.
	ICloudDriveShare bool `json:"icloud_drive_share,omitempty"`
	// LocationPrecision is precise unless the owner chose approximate.
	LocationPrecision LocationPrecision `json:"location_precision,omitempty"`
}

func (c Client) Access(integration Integration) AccessLevel {
	if !c.IntegrationGrants[integration] {
		return AccessOff
	}
	if integration == ICloudDrive {
		if c.ICloudDriveWrite {
			return AccessFull
		}
		return AccessReadOnly
	}
	if !integration.SupportsAccessLevels() {
		return AccessFull
	}
	if c.IntegrationAccess[integration] == AccessFull {
		return AccessFull
	}
	return AccessReadOnly
}

// EffectiveLocationPrecision returns the precision the Location integration
// uses for this client.
func (c Client) EffectiveLocationPrecision() LocationPrecision {
	if c.LocationPrecision == LocationApproximate {
		return LocationApproximate
	}
	return LocationPrecise
}

// MaxICloudDriveFolders bounds the folders selected for one client.
const MaxICloudDriveFolders = 32

type Principal struct {
	ClientID   string
	Method     AuthMethod
	digest     string
	generation int64
}

type Settings struct {
	InteractiveUIDefault bool `json:"interactive_ui_default"`
	// WhatsAppVoiceLanguage is the BCP 47 language WhatsApp voice messages are
	// transcribed in; empty means the Mac's language.
	WhatsAppVoiceLanguage string `json:"whatsapp_voice_language,omitempty"`
}

type clientRecord struct {
	Client
	CredentialDigest string `json:"credential_digest"`
}

type persistedState struct {
	Version             int                     `json:"version"`
	EnabledIntegrations map[Integration]bool    `json:"enabled_integrations"`
	Settings            Settings                `json:"settings"`
	Clients             map[string]clientRecord `json:"clients"`
}

type Store struct {
	mu    sync.RWMutex
	path  string
	state persistedState
}

type committedError struct {
	err error
}

func (e *committedError) Error() string {
	return fmt.Sprintf("client store update committed, but durability is uncertain: %v", e.err)
}

func (e *committedError) Unwrap() error {
	return e.err
}

func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("client store path is empty")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create client store directory: %w", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect client store directory: %w", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("client store directory must be a real directory")
	}
	if dirInfo.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("client store directory must be private")
	}

	store := &Store{path: path}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		store.state = newPersistedState()
		if err := store.save(store.state); err != nil {
			return nil, err
		}
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect client store: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("client store must be a regular file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("secure client store permissions: %w", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read client store: %w", err)
	}

	info, err = os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect client store: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("client store must be a regular file")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&store.state); err != nil {
		return nil, fmt.Errorf("decode client store: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("client store contains trailing data")
	}
	migrated := false
	if store.state.Version == 1 {
		store.state = migrateV1(store.state)
		migrated = true
	}
	if store.state.Version == 2 {
		store.state.Version = stateVersion
		for id, record := range store.state.Clients {
			record.IntegrationAccess = map[Integration]AccessLevel{}
			for integration, enabled := range record.IntegrationGrants {
				if enabled && integration.SupportsAccessLevels() && integration != ICloudDrive {
					record.IntegrationAccess[integration] = AccessFull
				}
			}
			store.state.Clients[id] = record
		}
		migrated = true
	}
	if err := validateState(store.state); err != nil {
		return nil, fmt.Errorf("validate client store: %w", err)
	}
	if migrated {
		if err := store.save(store.state); err != nil {
			return nil, fmt.Errorf("save migrated client store: %w", err)
		}
	}
	return store, nil
}

func migrateV1(state persistedState) persistedState {
	state.Version = 2
	if state.EnabledIntegrations == nil {
		state.EnabledIntegrations = map[Integration]bool{}
	}
	for _, integration := range AllIntegrations {
		if _, ok := state.EnabledIntegrations[integration]; !ok {
			state.EnabledIntegrations[integration] = false
		}
	}
	state.Settings.InteractiveUIDefault = true
	for id, record := range state.Clients {
		if record.InteractiveUI == "" {
			record.InteractiveUI = InteractiveUIInherit
		}
		if record.IntegrationGrants == nil {
			record.IntegrationGrants = map[Integration]bool{}
		}
		state.Clients[id] = record
	}
	return state
}

func (s *Store) CreateClient(name string) (Client, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return Client{}, "", errors.New("client name must contain 1 to 80 bytes")
	}

	id, err := randomToken(16)
	if err != nil {
		return Client{}, "", fmt.Errorf("generate client ID: %w", err)
	}
	key, err := randomToken(32)
	if err != nil {
		return Client{}, "", fmt.Errorf("generate client credential: %w", err)
	}
	client := Client{
		ID:                id,
		Name:              name,
		CreatedAt:         time.Now().UTC(),
		Active:            true,
		IntegrationGrants: map[Integration]bool{},
		InteractiveUI:     InteractiveUIInherit,
		Generation:        1,
	}
	digest := credentialDigest(key)
	err = s.update(func(state *persistedState) error {
		state.Clients[id] = clientRecord{
			Client:           client,
			CredentialDigest: digest,
		}
		return nil
	})
	if err != nil {
		return Client{}, "", err
	}
	return cloneClient(client), key, nil
}

func (s *Store) Clients() []Client {
	s.mu.RLock()
	defer s.mu.RUnlock()

	clients := make([]Client, 0, len(s.state.Clients))
	for _, record := range s.state.Clients {
		clients = append(clients, cloneClient(record.Client))
	}
	sort.Slice(clients, func(i, j int) bool {
		if clients[i].Name == clients[j].Name {
			return clients[i].ID < clients[j].ID
		}
		return clients[i].Name < clients[j].Name
	})
	return clients
}

func (s *Store) SetIntegrationEnabled(integration Integration, enabled bool) error {
	if !knownIntegration(integration) {
		return ErrUnknownIntegration
	}
	return s.update(func(state *persistedState) error {
		state.EnabledIntegrations[integration] = enabled
		return nil
	})
}

func (s *Store) IntegrationEnabled(integration Integration) (bool, error) {
	if !knownIntegration(integration) {
		return false, ErrUnknownIntegration
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.EnabledIntegrations[integration], nil
}

func (s *Store) SetGrant(clientID string, integration Integration, enabled bool) error {
	if !knownIntegration(integration) {
		return ErrUnknownIntegration
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		if record.IntegrationGrants == nil {
			record.IntegrationGrants = map[Integration]bool{}
		}
		if enabled && !record.IntegrationGrants[integration] && integration.SupportsAccessLevels() {
			if record.IntegrationAccess == nil {
				record.IntegrationAccess = map[Integration]AccessLevel{}
			}
			if integration != ICloudDrive {
				record.IntegrationAccess[integration] = AccessReadOnly
			}
		}
		record.IntegrationGrants[integration] = enabled
		state.Clients[clientID] = record
		return nil
	})
}

func (s *Store) SetAccess(clientID string, integration Integration, access AccessLevel) error {
	if err := ValidateAccess(integration, access); err != nil {
		return err
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		if record.IntegrationGrants == nil {
			record.IntegrationGrants = map[Integration]bool{}
		}
		record.IntegrationGrants[integration] = access != AccessOff
		if integration == ICloudDrive {
			record.ICloudDriveWrite = access == AccessFull
		} else if integration.SupportsAccessLevels() {
			if record.IntegrationAccess == nil {
				record.IntegrationAccess = map[Integration]AccessLevel{}
			}
			record.IntegrationAccess[integration] = access
		}
		state.Clients[clientID] = record
		return nil
	})
}

func (s *Store) RotateCredential(clientID string) (string, error) {
	key, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate client credential: %w", err)
	}
	err = s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		if !record.Active {
			return ErrClientRevoked
		}
		record.CredentialDigest = credentialDigest(key)
		record.Generation++
		state.Clients[clientID] = record
		return nil
	})
	if err != nil {
		return "", err
	}
	return key, nil
}

func (s *Store) RevokeCredential(clientID string) error {
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.Active = false
		record.Generation++
		state.Clients[clientID] = record
		return nil
	})
}

func (s *Store) Authorize(key string, integration Integration) (Client, error) {
	principal, err := s.Authenticate(key)
	if err != nil {
		return Client{}, err
	}
	return s.AuthorizePrincipal(principal, integration)
}

func (s *Store) Authenticate(key string) (Principal, error) {
	digest := credentialDigest(key)
	s.mu.RLock()
	defer s.mu.RUnlock()

	var principal Principal
	for _, record := range s.state.Clients {
		expected, err := hex.DecodeString(record.CredentialDigest)
		if err != nil {
			return Principal{}, errors.New("client credential verification data is invalid")
		}
		actual, _ := hex.DecodeString(digest)
		if subtle.ConstantTimeCompare(expected, actual) == 1 && record.Active {
			principal = Principal{ClientID: record.ID, Method: AuthAPIKey, digest: digest, generation: record.Generation}
		}
	}
	if principal.ClientID == "" {
		return Principal{}, ErrInvalidCredential
	}
	return principal, nil
}

func (s *Store) AuthorizePrincipal(principal Principal, integration Integration) (Client, error) {
	if !knownIntegration(integration) {
		return Client{}, ErrUnknownIntegration
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	record, err := s.verifyPrincipalLocked(principal)
	if err != nil {
		return Client{}, err
	}
	if !s.state.EnabledIntegrations[integration] || !record.IntegrationGrants[integration] {
		return Client{}, ErrIntegrationDenied
	}
	return cloneClient(record.Client), nil
}

// ClientAllows reports whether a client may currently receive data from an
// integration without a request credential, as background webhook deliveries
// do. It returns ErrClientNotFound, ErrClientRevoked or ErrIntegrationDenied.
func (s *Store) ClientAllows(clientID string, integration Integration) error {
	if !knownIntegration(integration) {
		return ErrUnknownIntegration
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.state.Clients[clientID]
	if !ok {
		return ErrClientNotFound
	}
	if !record.Active {
		return ErrClientRevoked
	}
	if !s.state.EnabledIntegrations[integration] || !record.IntegrationGrants[integration] {
		return ErrIntegrationDenied
	}
	return nil
}

// AuthorizeClient returns the client when it is active and may currently use
// an integration, without checking a request credential. Public share links
// use it because they outlive the API key that created them. It returns
// ErrClientNotFound, ErrClientRevoked or ErrIntegrationDenied.
func (s *Store) AuthorizeClient(clientID string, integration Integration) (Client, error) {
	if !knownIntegration(integration) {
		return Client{}, ErrUnknownIntegration
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.state.Clients[clientID]
	if !ok {
		return Client{}, ErrClientNotFound
	}
	if !record.Active {
		return Client{}, ErrClientRevoked
	}
	if !s.state.EnabledIntegrations[integration] || !record.IntegrationGrants[integration] {
		return Client{}, ErrIntegrationDenied
	}
	return cloneClient(record.Client), nil
}

// VerifyPrincipal confirms that the principal's credential is still current.
func (s *Store) VerifyPrincipal(principal Principal) (Client, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, err := s.verifyPrincipalLocked(principal)
	if err != nil {
		return Client{}, err
	}
	return cloneClient(record.Client), nil
}

func (s *Store) verifyPrincipalLocked(principal Principal) (clientRecord, error) {
	record, ok := s.state.Clients[principal.ClientID]
	if !ok || !record.Active || record.Generation != principal.generation {
		return clientRecord{}, ErrInvalidCredential
	}
	switch principal.Method {
	case AuthAPIKey:
		if subtle.ConstantTimeCompare([]byte(record.CredentialDigest), []byte(principal.digest)) != 1 {
			return clientRecord{}, ErrInvalidCredential
		}
	case AuthOAuth:
	default:
		return clientRecord{}, ErrInvalidCredential
	}
	return record, nil
}

// OAuthPrincipal returns a principal for a validated OAuth access token bound
// to the given client credential generation.
func (s *Store) OAuthPrincipal(clientID string, generation int64) (Principal, error) {
	principal := Principal{ClientID: clientID, Method: AuthOAuth, generation: generation}
	if _, err := s.VerifyPrincipal(principal); err != nil {
		return Principal{}, err
	}
	return principal, nil
}

// Generation exposes the principal's credential generation for binding tokens.
func (p Principal) Generation() int64 { return p.generation }

// AuthorizedIntegrations returns integrations the principal may use now.
func (s *Store) AuthorizedIntegrations(principal Principal) (map[Integration]bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, err := s.verifyPrincipalLocked(principal)
	if err != nil {
		return nil, err
	}
	allowed := map[Integration]bool{}
	for _, integration := range AllIntegrations {
		if s.state.EnabledIntegrations[integration] && record.IntegrationGrants[integration] {
			allowed[integration] = true
		}
	}
	return allowed, nil
}

// EnabledIntegrations returns the global integration switches.
func (s *Store) EnabledIntegrations() map[Integration]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make(map[Integration]bool, len(AllIntegrations))
	for _, integration := range AllIntegrations {
		result[integration] = s.state.EnabledIntegrations[integration]
	}
	return result
}

func (s *Store) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Settings
}

// SetInteractiveUIDefault changes the global default. Clients with an explicit
// on/off preference keep it; only clients set to inherit follow the default.
func (s *Store) SetInteractiveUIDefault(enabled bool) error {
	return s.update(func(state *persistedState) error {
		state.Settings.InteractiveUIDefault = enabled
		return nil
	})
}

// SetWhatsAppVoiceLanguage sets the default language for voice message transcripts.
func (s *Store) SetWhatsAppVoiceLanguage(language string) error {
	return s.update(func(state *persistedState) error {
		state.Settings.WhatsAppVoiceLanguage = language
		return nil
	})
}

func (s *Store) SetClientPreferences(clientID string, ui InteractiveUIPreference, lowContext bool) error {
	switch ui {
	case InteractiveUIInherit, InteractiveUIOn, InteractiveUIOff:
	default:
		return errors.New("interactive UI preference must be inherit, on, or off")
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.InteractiveUI = ui
		record.LowContext = lowContext
		state.Clients[clientID] = record
		return nil
	})
}

// SetLocationPrecision sets how exactly the Location integration reports this
// Mac's position to a client.
func (s *Store) SetLocationPrecision(clientID string, precision LocationPrecision) error {
	switch precision {
	case LocationPrecise, LocationApproximate:
	default:
		return errors.New("location precision must be precise or approximate")
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.LocationPrecision = precision
		state.Clients[clientID] = record
		return nil
	})
}

// SetICloudDriveFolders replaces the folders a client may read through the
// iCloud Drive integration. Callers canonicalize paths first.
func (s *Store) SetICloudDriveFolders(clientID string, folders []string) error {
	if err := validateICloudDriveFolders(folders); err != nil {
		return err
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.ICloudDriveFolders = append([]string(nil), folders...)
		state.Clients[clientID] = record
		return nil
	})
}

// SetICloudDriveWrite turns file changes in a client's iCloud Drive folders on or off.
func (s *Store) SetICloudDriveWrite(clientID string, enabled bool) error {
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.ICloudDriveWrite = enabled
		state.Clients[clientID] = record
		return nil
	})
}

// SetICloudDriveShare turns public file links on or off for a client.
func (s *Store) SetICloudDriveShare(clientID string, enabled bool) error {
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.ICloudDriveShare = enabled
		state.Clients[clientID] = record
		return nil
	})
}

func validateICloudDriveFolders(folders []string) error {
	if len(folders) > MaxICloudDriveFolders {
		return fmt.Errorf("at most %d iCloud Drive folders are allowed", MaxICloudDriveFolders)
	}
	for _, folder := range folders {
		if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || folder == "/" {
			return fmt.Errorf("iCloud Drive folder %q must be a clean absolute path other than /", folder)
		}
	}
	return nil
}

func (s *Store) RenameClient(clientID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return errors.New("client name must contain 1 to 80 bytes")
	}
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		record.Name = name
		state.Clients[clientID] = record
		return nil
	})
}

// DeleteClient permanently removes a revoked client.
func (s *Store) DeleteClient(clientID string) error {
	return s.update(func(state *persistedState) error {
		record, ok := state.Clients[clientID]
		if !ok {
			return ErrClientNotFound
		}
		if record.Active {
			return errors.New("revoke the client before deleting it")
		}
		delete(state.Clients, clientID)
		return nil
	})
}

// ClientView describes effective per-client presentation preferences.
type ClientView struct {
	InteractiveUI bool
	LowContext    bool
}

func (s *Store) ClientView(principal Principal) (ClientView, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, err := s.verifyPrincipalLocked(principal)
	if err != nil {
		return ClientView{}, err
	}
	ui := s.state.Settings.InteractiveUIDefault
	switch record.InteractiveUI {
	case InteractiveUIOn:
		ui = true
	case InteractiveUIOff:
		ui = false
	}
	return ClientView{InteractiveUI: ui, LowContext: record.LowContext}, nil
}

func (s *Store) update(change func(*persistedState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next, err := cloneState(s.state)
	if err != nil {
		return fmt.Errorf("copy client store: %w", err)
	}
	if err := change(&next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		var committed *committedError
		if errors.As(err, &committed) {
			s.state = next
		}
		return err
	}
	s.state = next
	return nil
}

func (s *Store) save(state persistedState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode client store: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), ".clients-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary client store: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)

	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return fmt.Errorf("secure temporary client store: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return fmt.Errorf("write client store: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("sync client store: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close client store: %w", err)
	}
	if err := os.Rename(tempPath, s.path); err != nil {
		return fmt.Errorf("replace client store: %w", err)
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return &committedError{err: fmt.Errorf("open client store directory: %w", err)}
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return &committedError{err: fmt.Errorf("sync client store directory: %w", err)}
	}
	return nil
}

func newPersistedState() persistedState {
	return persistedState{
		Version: stateVersion,
		EnabledIntegrations: func() map[Integration]bool {
			enabled := map[Integration]bool{}
			for _, integration := range AllIntegrations {
				enabled[integration] = false
			}
			return enabled
		}(),
		Settings: Settings{InteractiveUIDefault: true},
		Clients:  map[string]clientRecord{},
	}
}

func validateState(state persistedState) error {
	if state.Version != stateVersion {
		return fmt.Errorf("unsupported client store version %d", state.Version)
	}
	if state.EnabledIntegrations == nil || state.Clients == nil {
		return errors.New("client store is missing required maps")
	}
	for integration := range state.EnabledIntegrations {
		if !knownIntegration(integration) {
			return ErrUnknownIntegration
		}
	}
	for id, record := range state.Clients {
		if id == "" || id != record.ID {
			return errors.New("client store contains an invalid client ID")
		}
		if _, err := hex.DecodeString(record.CredentialDigest); err != nil || len(record.CredentialDigest) != sha256.Size*2 {
			return errors.New("client store contains invalid credential verification data")
		}
		for integration := range record.IntegrationGrants {
			if !knownIntegration(integration) {
				return ErrUnknownIntegration
			}
			for integration, access := range record.IntegrationAccess {
				if err := ValidateAccess(integration, access); err != nil {
					return err
				}
				if !integration.SupportsAccessLevels() || integration == ICloudDrive {
					return errors.New("client store contains an unsupported access override")
				}
				if record.IntegrationGrants[integration] && access == AccessOff {
					return errors.New("client store contains an enabled grant with off access")
				}
			}
		}
		switch record.InteractiveUI {
		case InteractiveUIInherit, InteractiveUIOn, InteractiveUIOff:
		default:
			return errors.New("client store contains an invalid interactive UI preference")
		}
		if err := validateICloudDriveFolders(record.ICloudDriveFolders); err != nil {
			return err
		}
	}
	return nil
}

func cloneState(state persistedState) (persistedState, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return persistedState{}, err
	}
	var copy persistedState
	if err := json.Unmarshal(data, &copy); err != nil {
		return persistedState{}, err
	}
	return copy, nil
}

func cloneClient(client Client) Client {
	copy := client
	copy.IntegrationGrants = make(map[Integration]bool, len(client.IntegrationGrants))
	for integration, enabled := range client.IntegrationGrants {
		copy.IntegrationGrants[integration] = enabled
	}
	copy.IntegrationAccess = make(map[Integration]AccessLevel, len(client.IntegrationAccess))
	for integration, access := range client.IntegrationAccess {
		copy.IntegrationAccess[integration] = access
	}
	copy.ICloudDriveFolders = append([]string(nil), client.ICloudDriveFolders...)
	return copy
}

func knownIntegration(integration Integration) bool {
	for _, known := range AllIntegrations {
		if integration == known {
			return true
		}
	}
	return false
}

// ParseIntegration validates an integration name.
func ParseIntegration(name string) (Integration, error) {
	integration := Integration(strings.TrimSpace(strings.ToLower(name)))
	if !knownIntegration(integration) {
		return "", ErrUnknownIntegration
	}
	return integration, nil
}

func credentialDigest(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

func randomToken(bytes int) (string, error) {
	value := make([]byte, bytes)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}
