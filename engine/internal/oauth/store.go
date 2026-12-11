package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zitadel/oidc/v3/pkg/oidc"
	bolt "go.etcd.io/bbolt"
)

var (
	bucketClients = []byte("clients")
	bucketGrants  = []byte("grants")
	bucketAccess  = []byte("access")
	bucketRefresh = []byte("refresh")
	bucketMeta    = []byte("meta")

	keySettings = []byte("settings")

	errNotFound     = errors.New("not found")
	errRefreshReuse = errors.New("refresh token was already used")
)

// clientRecord is a dynamically registered OAuth client. Secrets are stored
// only as SHA-256 digests.
type clientRecord struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	RedirectURIs []string         `json:"redirect_uris"`
	AuthMethod   oidc.AuthMethod  `json:"auth_method"`
	GrantTypes   []oidc.GrantType `json:"grant_types"`
	SecretDigest string           `json:"secret_digest,omitempty"`
	CreatedAt    time.Time        `json:"created_at"`
}

// grantRecord is an approved connection: one OAuth client acting as one
// Footbridge client for one protected resource.
type grantRecord struct {
	ID                 string    `json:"id"`
	OAuthClientID      string    `json:"oauth_client_id"`
	ClientName         string    `json:"client_name"`
	RedirectHost       string    `json:"redirect_host"`
	FootbridgeClientID string    `json:"client_id"`
	Generation         int64     `json:"generation"`
	Resource           string    `json:"resource"`
	Scopes             []string  `json:"scopes"`
	Via                string    `json:"via"`
	CreatedAt          time.Time `json:"created_at"`
	LastUsedAt         time.Time `json:"last_used_at"`
}

type accessRecord struct {
	GrantID   string    `json:"grant_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type refreshRecord struct {
	GrantID    string     `json:"grant_id"`
	ExpiresAt  time.Time  `json:"expires_at"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
}

type settingsRecord struct {
	AllowNew bool `json:"allow_new"`
}

type db struct{ bolt *bolt.DB }

func openDB(path string) (*db, error) {
	handle, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	err = handle.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketClients, bucketGrants, bucketAccess, bucketRefresh, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		handle.Close()
		return nil, err
	}
	return &db{bolt: handle}, nil
}

func (d *db) close() error { return d.bolt.Close() }

func getJSON(tx *bolt.Tx, bucket []byte, key string, into any) error {
	raw := tx.Bucket(bucket).Get([]byte(key))
	if raw == nil {
		return errNotFound
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("decode %s record: %w", bucket, err)
	}
	return nil
}

func putJSON(tx *bolt.Tx, bucket []byte, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return tx.Bucket(bucket).Put([]byte(key), raw)
}

func (d *db) settings() (settingsRecord, error) {
	settings := settingsRecord{AllowNew: true}
	err := d.bolt.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketMeta).Get(keySettings)
		if raw == nil {
			return nil
		}
		return json.Unmarshal(raw, &settings)
	})
	return settings, err
}

func (d *db) putSettings(settings settingsRecord) error {
	return d.bolt.Update(func(tx *bolt.Tx) error {
		raw, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketMeta).Put(keySettings, raw)
	})
}

func (d *db) client(id string) (clientRecord, error) {
	var record clientRecord
	err := d.bolt.View(func(tx *bolt.Tx) error { return getJSON(tx, bucketClients, id, &record) })
	return record, err
}

// addClient stores a registration. When the registry is full, the oldest
// client without connections that is older than minAge (and not in use by a
// pending request) is evicted; otherwise the registration is refused.
func (d *db) addClient(record clientRecord, limit int, minAge time.Duration, now time.Time, busy map[string]bool) error {
	return d.bolt.Update(func(tx *bolt.Tx) error {
		clients := tx.Bucket(bucketClients)
		if clients.Stats().KeyN >= limit {
			used := clientsWithGrants(tx)
			var oldestID string
			var oldest time.Time
			err := clients.ForEach(func(k, v []byte) error {
				var existing clientRecord
				if json.Unmarshal(v, &existing) != nil {
					return nil
				}
				if used[existing.ID] || busy[existing.ID] || now.Sub(existing.CreatedAt) < minAge {
					return nil
				}
				if oldestID == "" || existing.CreatedAt.Before(oldest) {
					oldestID, oldest = existing.ID, existing.CreatedAt
				}
				return nil
			})
			if err != nil {
				return err
			}
			if oldestID == "" {
				return errRegistryFull
			}
			if err := clients.Delete([]byte(oldestID)); err != nil {
				return err
			}
		}
		return putJSON(tx, bucketClients, record.ID, record)
	})
}

func clientsWithGrants(tx *bolt.Tx) map[string]bool {
	used := map[string]bool{}
	_ = tx.Bucket(bucketGrants).ForEach(func(_, v []byte) error {
		var grant grantRecord
		if json.Unmarshal(v, &grant) == nil {
			used[grant.OAuthClientID] = true
		}
		return nil
	})
	return used
}

func (d *db) grants() ([]grantRecord, error) {
	var grants []grantRecord
	err := d.bolt.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketGrants).ForEach(func(_, v []byte) error {
			var grant grantRecord
			if err := json.Unmarshal(v, &grant); err != nil {
				return nil
			}
			grants = append(grants, grant)
			return nil
		})
	})
	return grants, err
}

// createGrant stores a new connection with its first access token and,
// optionally, its first refresh token.
func (d *db) createGrant(grant grantRecord, accessKey string, access accessRecord, refreshKey string, refresh *refreshRecord) error {
	return d.bolt.Update(func(tx *bolt.Tx) error {
		if err := putJSON(tx, bucketGrants, grant.ID, grant); err != nil {
			return err
		}
		if err := putJSON(tx, bucketAccess, accessKey, access); err != nil {
			return err
		}
		if refresh != nil {
			return putJSON(tx, bucketRefresh, refreshKey, refresh)
		}
		return nil
	})
}

// rotateRefresh consumes a refresh token and stores its replacement plus a
// new access token atomically. Presenting an already consumed token revokes
// the whole connection, because one of the two holders is not legitimate.
func (d *db) rotateRefresh(oldKey string, now time.Time, accessKey string, access accessRecord, newKey string, refresh refreshRecord) (revokedGrant string, err error) {
	err = d.bolt.Update(func(tx *bolt.Tx) error {
		var current refreshRecord
		if err := getJSON(tx, bucketRefresh, oldKey, &current); err != nil {
			return err
		}
		if current.GrantID != refresh.GrantID {
			return errNotFound
		}
		if current.ConsumedAt != nil {
			revokedGrant = current.GrantID
			return deleteGrantTx(tx, current.GrantID)
		}
		if !now.Before(current.ExpiresAt) {
			return errNotFound
		}
		if tx.Bucket(bucketGrants).Get([]byte(current.GrantID)) == nil {
			return errNotFound
		}
		consumed := now
		current.ConsumedAt = &consumed
		if err := putJSON(tx, bucketRefresh, oldKey, current); err != nil {
			return err
		}
		if err := putJSON(tx, bucketAccess, accessKey, access); err != nil {
			return err
		}
		return putJSON(tx, bucketRefresh, newKey, refresh)
	})
	if revokedGrant != "" && err == nil {
		err = errRefreshReuse
	}
	return revokedGrant, err
}

func (d *db) access(key string) (accessRecord, grantRecord, error) {
	var access accessRecord
	var grant grantRecord
	err := d.bolt.View(func(tx *bolt.Tx) error {
		if err := getJSON(tx, bucketAccess, key, &access); err != nil {
			return err
		}
		return getJSON(tx, bucketGrants, access.GrantID, &grant)
	})
	return access, grant, err
}

func (d *db) refresh(key string) (refreshRecord, grantRecord, error) {
	var refresh refreshRecord
	var grant grantRecord
	err := d.bolt.View(func(tx *bolt.Tx) error {
		if err := getJSON(tx, bucketRefresh, key, &refresh); err != nil {
			return err
		}
		return getJSON(tx, bucketGrants, refresh.GrantID, &grant)
	})
	return refresh, grant, err
}

func (d *db) grant(id string) (grantRecord, error) {
	var grant grantRecord
	err := d.bolt.View(func(tx *bolt.Tx) error { return getJSON(tx, bucketGrants, id, &grant) })
	return grant, err
}

func (d *db) deleteAccess(key string) error {
	return d.bolt.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketAccess).Delete([]byte(key)) })
}

func (d *db) deleteGrant(id string) (bool, error) {
	var existed bool
	err := d.bolt.Update(func(tx *bolt.Tx) error {
		existed = tx.Bucket(bucketGrants).Get([]byte(id)) != nil
		return deleteGrantTx(tx, id)
	})
	return existed, err
}

// deleteGrants removes every connection matching keep == false.
func (d *db) deleteGrants(remove func(grantRecord) bool) ([]string, error) {
	var removed []string
	err := d.bolt.Update(func(tx *bolt.Tx) error {
		var ids []string
		err := tx.Bucket(bucketGrants).ForEach(func(k, v []byte) error {
			var grant grantRecord
			if json.Unmarshal(v, &grant) != nil || remove(grant) {
				ids = append(ids, string(k))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := deleteGrantTx(tx, id); err != nil {
				return err
			}
		}
		removed = ids
		return nil
	})
	return removed, err
}

func deleteGrantTx(tx *bolt.Tx, id string) error {
	if err := tx.Bucket(bucketGrants).Delete([]byte(id)); err != nil {
		return err
	}
	for _, name := range [][]byte{bucketAccess, bucketRefresh} {
		bucket := tx.Bucket(name)
		var keys [][]byte
		err := bucket.ForEach(func(k, v []byte) error {
			var ref struct {
				GrantID string `json:"grant_id"`
			}
			if json.Unmarshal(v, &ref) != nil || ref.GrantID == id {
				keys = append(keys, append([]byte(nil), k...))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := bucket.Delete(k); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *db) touchGrant(id string, at time.Time) error {
	return d.bolt.Update(func(tx *bolt.Tx) error {
		var grant grantRecord
		if err := getJSON(tx, bucketGrants, id, &grant); err != nil {
			if errors.Is(err, errNotFound) {
				return nil
			}
			return err
		}
		grant.LastUsedAt = at
		return putJSON(tx, bucketGrants, id, grant)
	})
}

// prune removes expired tokens, old refresh-token tombstones, and stale
// registrations that never completed a connection.
func (d *db) prune(now time.Time, tombstoneTTL, unusedClientTTL time.Duration) error {
	return d.bolt.Update(func(tx *bolt.Tx) error {
		var stale [][]byte
		access := tx.Bucket(bucketAccess)
		_ = access.ForEach(func(k, v []byte) error {
			var record accessRecord
			if json.Unmarshal(v, &record) != nil || !now.Before(record.ExpiresAt) {
				stale = append(stale, append([]byte(nil), k...))
			}
			return nil
		})
		for _, k := range stale {
			if err := access.Delete(k); err != nil {
				return err
			}
		}
		stale = stale[:0]
		refresh := tx.Bucket(bucketRefresh)
		_ = refresh.ForEach(func(k, v []byte) error {
			var record refreshRecord
			switch {
			case json.Unmarshal(v, &record) != nil, !now.Before(record.ExpiresAt):
				stale = append(stale, append([]byte(nil), k...))
			case record.ConsumedAt != nil && now.Sub(*record.ConsumedAt) > tombstoneTTL:
				stale = append(stale, append([]byte(nil), k...))
			}
			return nil
		})
		for _, k := range stale {
			if err := refresh.Delete(k); err != nil {
				return err
			}
		}
		stale = stale[:0]
		used := clientsWithGrants(tx)
		clients := tx.Bucket(bucketClients)
		_ = clients.ForEach(func(k, v []byte) error {
			var record clientRecord
			if json.Unmarshal(v, &record) != nil || (!used[record.ID] && now.Sub(record.CreatedAt) > unusedClientTTL) {
				stale = append(stale, append([]byte(nil), k...))
			}
			return nil
		})
		for _, k := range stale {
			if err := clients.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}
