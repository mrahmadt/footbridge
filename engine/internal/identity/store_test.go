package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNewClientHasNoIntegrationAccess(t *testing.T) {
	store := openTestStore(t)
	client, key, err := store.CreateClient("Test client")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Authorize(key, Contacts); !errors.Is(err, ErrIntegrationDenied) {
		t.Fatalf("Authorize() error = %v, want ErrIntegrationDenied", err)
	}
	if client.IntegrationGrants[Contacts] {
		t.Fatal("new client unexpectedly has Contacts access")
	}
}

func TestAuthorizationRequiresGlobalAndClientGrant(t *testing.T) {
	store := openTestStore(t)
	client, key, err := store.CreateClient("Test client")
	if err != nil {
		t.Fatal(err)
	}

	if err := store.SetGrant(client.ID, Contacts, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authorize(key, Contacts); !errors.Is(err, ErrIntegrationDenied) {
		t.Fatalf("Authorize() with global integration disabled: %v", err)
	}

	if err := store.SetIntegrationEnabled(Contacts, true); err != nil {
		t.Fatal(err)
	}
	authorized, err := store.Authorize(key, Contacts)
	if err != nil {
		t.Fatalf("Authorize() with both grants enabled: %v", err)
	}
	if authorized.ID != client.ID {
		t.Fatalf("Authorize() client ID = %q, want %q", authorized.ID, client.ID)
	}

	if err := store.SetIntegrationEnabled(Contacts, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authorize(key, Contacts); !errors.Is(err, ErrIntegrationDenied) {
		t.Fatalf("Authorize() after global disable: %v", err)
	}
}

func TestCredentialRotationPreservesClientGrantAndInvalidatesOldKey(t *testing.T) {
	store := openTestStore(t)
	client, oldKey, err := store.CreateClient("Test client")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntegrationEnabled(Contacts, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGrant(client.ID, Contacts, true); err != nil {
		t.Fatal(err)
	}
	principal, err := store.Authenticate(oldKey)
	if err != nil {
		t.Fatal(err)
	}

	newKey, err := store.RotateCredential(client.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newKey == oldKey {
		t.Fatal("RotateCredential() returned the old key")
	}
	if _, err := store.Authorize(oldKey, Contacts); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("Authorize() with rotated key: %v", err)
	}
	if _, err := store.AuthorizePrincipal(principal, Contacts); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("AuthorizePrincipal() after rotation: %v", err)
	}
	if _, err := store.Authorize(newKey, Contacts); err != nil {
		t.Fatalf("Authorize() with new key: %v", err)
	}
}

func TestRevocationImmediatelyDeniesAuthorization(t *testing.T) {
	store := openTestStore(t)
	client, key, err := store.CreateClient("Test client")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntegrationEnabled(Contacts, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGrant(client.ID, Contacts, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authorize(key, Contacts); err != nil {
		t.Fatalf("Authorize() before revocation: %v", err)
	}

	if err := store.RevokeCredential(client.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authorize(key, Contacts); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("Authorize() after revocation: %v", err)
	}
}

func TestCredentialIsNotPersistedAndGrantsSurviveRestart(t *testing.T) {
	path := privateStorePath(t)
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	client, key, err := store.CreateClient("Test client")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntegrationEnabled(Contacts, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGrant(client.ID, Contacts, true); err != nil {
		t.Fatal(err)
	}

	persisted, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) == 0 || bytes.Contains(persisted, []byte(key)) {
		t.Fatal("credential was persisted in the client store")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("client store permissions = %04o, want 0600", info.Mode().Perm())
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Authorize(key, Contacts); err != nil {
		t.Fatalf("Authorize() after reopening store: %v", err)
	}
}

func TestICloudDriveFoldersAreValidatedAndPersistPerClient(t *testing.T) {
	path := privateStorePath(t)
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := store.CreateClient("First")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := store.CreateClient("Second")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"relative"}, {"/"}, {"/drive/../escape"}} {
		if err := store.SetICloudDriveFolders(first.ID, bad); err == nil {
			t.Fatalf("SetICloudDriveFolders(%q) succeeded", bad)
		}
	}
	if err := store.SetICloudDriveFolders(first.ID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	folders := map[string][]string{}
	for _, client := range reopened.Clients() {
		folders[client.ID] = client.ICloudDriveFolders
	}
	if got := folders[first.ID]; len(got) != 1 || got[0] != "/drive/work" {
		t.Fatalf("first client folders = %q", got)
	}
	if got := folders[second.ID]; len(got) != 0 {
		t.Fatalf("second client folders = %q", got)
	}
}

func TestICloudDriveWriteIsOffByDefaultAndPersistsPerClient(t *testing.T) {
	path := privateStorePath(t)
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := store.CreateClient("First")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := store.CreateClient("Second")
	if err != nil {
		t.Fatal(err)
	}
	if first.ICloudDriveWrite {
		t.Fatal("a new client may change iCloud Drive files")
	}
	if err := store.SetICloudDriveWrite("missing", true); err == nil {
		t.Fatal("SetICloudDriveWrite succeeded for an unknown client")
	}
	if err := store.SetICloudDriveWrite(first.ID, true); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	write := map[string]bool{}
	for _, client := range reopened.Clients() {
		write[client.ID] = client.ICloudDriveWrite
	}
	if !write[first.ID] || write[second.ID] {
		t.Fatalf("write access after reopening = %v", write)
	}
}

func TestICloudDriveShareIsOffByDefaultAndClientAuthorizationFollowsCurrentState(t *testing.T) {
	path := privateStorePath(t)
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	client, _, err := store.CreateClient("Sharer")
	if err != nil {
		t.Fatal(err)
	}
	if client.ICloudDriveShare {
		t.Fatal("a new client may share files publicly")
	}
	if err := store.SetICloudDriveShare("missing", true); err == nil {
		t.Fatal("SetICloudDriveShare succeeded for an unknown client")
	}
	if err := store.SetICloudDriveShare(client.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntegrationEnabled(ICloudDrive, true); err != nil {
		t.Fatal(err)
	}

	// Without an API key, access follows the client's current state.
	if _, err := store.AuthorizeClient(client.ID, ICloudDrive); !errors.Is(err, ErrIntegrationDenied) {
		t.Fatalf("AuthorizeClient without a grant = %v", err)
	}
	if err := store.SetGrant(client.ID, ICloudDrive, true); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.AuthorizeClient(client.ID, ICloudDrive)
	if err != nil || !got.ICloudDriveShare {
		t.Fatalf("AuthorizeClient after reopening = %+v, %v", got, err)
	}
	if err := reopened.SetIntegrationEnabled(ICloudDrive, false); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.AuthorizeClient(client.ID, ICloudDrive); !errors.Is(err, ErrIntegrationDenied) {
		t.Fatalf("AuthorizeClient with the integration off = %v", err)
	}
	if _, err := reopened.AuthorizeClient("missing", ICloudDrive); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("AuthorizeClient for an unknown client = %v", err)
	}
}

func TestLocationPrecisionDefaultsToPreciseAndPersistsPerClient(t *testing.T) {
	path := privateStorePath(t)
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := store.CreateClient("First")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := store.CreateClient("Second")
	if err != nil {
		t.Fatal(err)
	}
	if first.EffectiveLocationPrecision() != LocationPrecise {
		t.Fatalf("a new client's precision = %q", first.EffectiveLocationPrecision())
	}
	for _, bad := range []LocationPrecision{"", "city", "Approximate"} {
		if err := store.SetLocationPrecision(first.ID, bad); err == nil {
			t.Fatalf("SetLocationPrecision(%q) succeeded", bad)
		}
	}
	if err := store.SetLocationPrecision(first.ID, LocationApproximate); err != nil {
		t.Fatal(err)
	}
	if err := store.SetLocationPrecision("missing", LocationApproximate); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("unknown client: %v", err)
	}

	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	precision := map[string]LocationPrecision{}
	for _, client := range reopened.Clients() {
		precision[client.ID] = client.EffectiveLocationPrecision()
	}
	if precision[first.ID] != LocationApproximate || precision[second.ID] != LocationPrecise {
		t.Fatalf("precision after reopening = %v", precision)
	}
}

func TestUnknownIntegrationIsRejected(t *testing.T) {
	store := openTestStore(t)
	if err := store.SetIntegrationEnabled(Integration("shell"), true); !errors.Is(err, ErrUnknownIntegration) {
		t.Fatalf("SetIntegrationEnabled() error = %v, want ErrUnknownIntegration", err)
	}
}

func TestOpenStoreRejectsNonPrivateDirectoryWithoutChangingIt(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := OpenStore(filepath.Join(dir, "clients.json")); err == nil {
		t.Fatal("OpenStore() succeeded in a non-private directory")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("directory permissions changed to %04o", info.Mode().Perm())
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(dir, "clients.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func privateStorePath(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "clients.json")
}

func TestVersionOneStoreMigratesWithoutGrantingNewIntegrations(t *testing.T) {
	path := privateStorePath(t)
	v1 := `{"version":1,"enabled_integrations":{"contacts":true},"clients":{"abc":{"id":"abc","name":"Old","created_at":"2026-01-01T00:00:00Z","active":true,"integration_grants":{"contacts":true},"credential_digest":"` + credentialDigest("old-key") + `"}}}`
	if err := os.WriteFile(path, []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore(v1) error = %v", err)
	}
	if client, err := store.Authorize("old-key", Contacts); err != nil || client.Access(Contacts) != AccessFull {
		t.Fatalf("existing full access lost during migration: %v", err)
	}
	for _, integration := range AllIntegrations {
		if integration == Contacts {
			continue
		}
		if _, err := store.Authorize("old-key", integration); !errors.Is(err, ErrIntegrationDenied) {
			t.Fatalf("migrated client gained %s access: %v", integration, err)
		}
	}
	persisted, _ := os.ReadFile(path)
	if !bytes.Contains(persisted, []byte(`"version": 3`)) {
		t.Fatal("migrated store was not persisted as version 3")
	}
}

func TestReadOnlyAccessSupportsOAuthAndWebhookReadsUntilDisabled(t *testing.T) {
	store := openTestStore(t)
	client, _, err := store.CreateClient("Reader")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntegrationEnabled(Mail, true); err != nil {
		t.Fatal(err)
	}
	principal, err := store.OAuthPrincipal(client.ID, client.Generation)
	if err != nil {
		t.Fatal(err)
	}
	for _, access := range []AccessLevel{AccessReadOnly, AccessFull, AccessOff} {
		if err := store.SetAccess(client.ID, Mail, access); err != nil {
			t.Fatal(err)
		}
		got, oauthErr := store.AuthorizePrincipal(principal, Mail)
		deliveryErr := store.ClientAllows(client.ID, Mail)
		if access == AccessOff {
			if !errors.Is(oauthErr, ErrIntegrationDenied) || !errors.Is(deliveryErr, ErrIntegrationDenied) {
				t.Fatalf("off access allowed OAuth or webhooks: %v, %v", oauthErr, deliveryErr)
			}
		} else if oauthErr != nil || deliveryErr != nil || got.Access(Mail) != access {
			t.Fatalf("%s read access: %v, %v, %s", access, oauthErr, deliveryErr, got.Access(Mail))
		}
	}
}

func TestAccessLevelsPersistAndRemainIndependent(t *testing.T) {
	store := openTestStore(t)
	client, key, err := store.CreateClient("Reader")
	if err != nil {
		t.Fatal(err)
	}
	for _, integration := range []Integration{Messages, Mail, Calendar, Reminders, Notes, Contacts, ICloudDrive} {
		if client.Access(integration) != AccessOff {
			t.Fatalf("new client has %s access", integration)
		}
		if err := store.SetIntegrationEnabled(integration, true); err != nil {
			t.Fatal(err)
		}
		if err := store.SetGrant(client.ID, integration, true); err != nil {
			t.Fatal(err)
		}
		got, err := store.Authorize(key, integration)
		if err != nil || got.Access(integration) != AccessReadOnly {
			t.Fatalf("enabled %s = %s, %v", integration, got.Access(integration), err)
		}
	}
	if err := store.SetAccess(client.ID, Calendar, AccessFull); err != nil {
		t.Fatal(err)
	}
	if err := store.SetICloudDriveShare(client.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, access := range []AccessLevel{AccessFull, AccessReadOnly, AccessOff} {
		if err := store.SetAccess(client.ID, ICloudDrive, access); err != nil {
			t.Fatal(err)
		}
		got := store.Clients()[0]
		if got.Access(ICloudDrive) != access || !got.ICloudDriveShare {
			t.Fatalf("iCloud access/share = %+v", got)
		}
	}
	reopened, err := OpenStore(store.path)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Clients()[0]
	if got.Access(Calendar) != AccessFull || got.Access(Mail) != AccessReadOnly || got.Access(ICloudDrive) != AccessOff {
		t.Fatalf("reopened access = %+v", got)
	}
	got.IntegrationAccess[Mail] = AccessFull
	if reopened.Clients()[0].Access(Mail) != AccessReadOnly {
		t.Fatal("caller mutated the stored access map")
	}
	other, otherKey, err := reopened.CreateClient("Second")
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.SetAccess(other.ID, Mail, AccessFull); err != nil {
		t.Fatal(err)
	}
	otherAccess, err := reopened.Authorize(otherKey, Mail)
	if err != nil || otherAccess.Access(Mail) != AccessFull || reopened.Clients()[0].Access(Mail) != AccessReadOnly {
		t.Fatal("changing one client's access affected another client")
	}
	if err := store.SetAccess(client.ID, Mail, "write"); err == nil {
		t.Fatal("invalid access accepted")
	}
	if err := store.SetAccess(client.ID, Shortcuts, AccessReadOnly); err == nil {
		t.Fatal("read-only Shortcuts accepted")
	}
}

func TestV2MigrationPreservesAccessAndICloudSharing(t *testing.T) {
	for _, write := range []bool{false, true} {
		store := openTestStore(t)
		client, _, err := store.CreateClient("Existing")
		if err != nil {
			t.Fatal(err)
		}
		legacy := store.state
		legacy.Version = 2
		record := legacy.Clients[client.ID]
		record.IntegrationGrants = map[Integration]bool{Mail: true, Calendar: false, ICloudDrive: true}
		record.ICloudDriveWrite = write
		record.ICloudDriveShare = true
		record.ICloudDriveFolders = []string{"/drive/work"}
		legacy.Clients[client.ID] = record
		data, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			reopened, err := OpenStore(store.path)
			if err != nil {
				t.Fatal(err)
			}
			got := reopened.Clients()[0]
			want := AccessReadOnly
			if write {
				want = AccessFull
			}
			if got.Access(Mail) != AccessFull || got.Access(Calendar) != AccessOff ||
				got.Access(ICloudDrive) != want || !got.ICloudDriveShare || len(got.ICloudDriveFolders) != 1 {
				t.Fatalf("migration changed existing permissions: %+v", got)
			}
		}
	}
}

func TestInteractiveDefaultDoesNotOverrideExplicitClientPreference(t *testing.T) {
	store := openTestStore(t)
	inherit, inheritKey, _ := store.CreateClient("Inherit")
	explicit, explicitKey, _ := store.CreateClient("Explicit")
	if err := store.SetClientPreferences(explicit.ID, InteractiveUIOn, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetInteractiveUIDefault(false); err != nil {
		t.Fatal(err)
	}
	inheritPrincipal, _ := store.Authenticate(inheritKey)
	explicitPrincipal, _ := store.Authenticate(explicitKey)
	inheritView, _ := store.ClientView(inheritPrincipal)
	explicitView, _ := store.ClientView(explicitPrincipal)
	if inheritView.InteractiveUI {
		t.Fatalf("client %s inheriting default should follow it", inherit.ID)
	}
	if !explicitView.InteractiveUI || !explicitView.LowContext {
		t.Fatal("explicit client preference was overwritten by the global default")
	}
}

func TestOAuthPrincipalIsInvalidatedByRotationAndRevocation(t *testing.T) {
	store := openTestStore(t)
	client, key, _ := store.CreateClient("OAuth")
	principal, _ := store.Authenticate(key)
	oauth, err := store.OAuthPrincipal(client.ID, principal.Generation())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RotateCredential(client.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.VerifyPrincipal(oauth); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("OAuth principal survived rotation: %v", err)
	}
	if _, err := store.OAuthPrincipal(client.ID, principal.Generation()); !errors.Is(err, ErrInvalidCredential) {
		t.Fatal("stale generation accepted")
	}
}
