package webhooks

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

var (
	bucketMeta          = []byte("meta")
	bucketSubscriptions = []byte("subscriptions")
	bucketEvents        = []byte("events")
	bucketEventKeys     = []byte("event_keys")
	bucketDeliveries    = []byte("deliveries")
	bucketDue           = []byte("due")
	bucketSources       = []byte("sources")

	// ErrNotFound means the requested record does not exist.
	ErrNotFound = errors.New("not found")
)

type store struct {
	db *bolt.DB
}

func openStore(path string) (*store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketMeta, bucketSubscriptions, bucketEvents, bucketEventKeys, bucketDeliveries, bucketDue, bucketSources} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		meta := tx.Bucket(bucketMeta)
		if meta.Get([]byte("instance_id")) == nil {
			if err := meta.Put([]byte("instance_id"), []byte(newID(time.Now()))); err != nil {
				return err
			}
		}
		return meta.Put([]byte("schema"), []byte("1"))
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db}, nil
}

func (s *store) close() error { return s.db.Close() }

func (s *store) instanceID() string {
	var id string
	_ = s.db.View(func(tx *bolt.Tx) error {
		id = string(tx.Bucket(bucketMeta).Get([]byte("instance_id")))
		return nil
	})
	return id
}

func getJSON(b *bolt.Bucket, key string, into any) error {
	raw := b.Get([]byte(key))
	if raw == nil {
		return ErrNotFound
	}
	return json.Unmarshal(raw, into)
}

func putJSON(b *bolt.Bucket, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return b.Put([]byte(key), raw)
}

// Subscriptions.

func (s *store) subscription(id string) (Subscription, error) {
	var sub Subscription
	err := s.db.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketSubscriptions), id, &sub) })
	return sub, err
}

func (s *store) subscriptions() ([]Subscription, error) {
	var out []Subscription
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketSubscriptions).ForEach(func(_, raw []byte) error {
			var sub Subscription
			if err := json.Unmarshal(raw, &sub); err != nil {
				return err
			}
			out = append(out, sub)
			return nil
		})
	})
	return out, err
}

func (s *store) putSubscription(sub Subscription) error {
	return s.db.Update(func(tx *bolt.Tx) error { return putJSON(tx.Bucket(bucketSubscriptions), sub.ID, sub) })
}

// deleteSubscription removes a subscription and cancels its pending
// deliveries.
func (s *store) deleteSubscription(id string, now time.Time) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		subs := tx.Bucket(bucketSubscriptions)
		if subs.Get([]byte(id)) == nil {
			return ErrNotFound
		}
		if err := subs.Delete([]byte(id)); err != nil {
			return err
		}
		return cancelWhere(tx, now, "subscription_deleted", func(d *Delivery) bool { return d.SubscriptionID == id })
	})
}

// cancelWhere cancels pending deliveries matching match.
func cancelWhere(tx *bolt.Tx, now time.Time, reason string, match func(*Delivery) bool) error {
	var changed []Delivery
	err := tx.Bucket(bucketDue).ForEach(func(key, _ []byte) error {
		var d Delivery
		if err := getJSON(tx.Bucket(bucketDeliveries), string(key[8:]), &d); err != nil {
			return nil
		}
		if match(&d) {
			changed = append(changed, d)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range changed {
		old := d
		d.State = StateCancelled
		d.Reason = reason
		d.UpdatedAt = now
		d.NextAttemptAt = nil
		if err := putDelivery(tx, &old, &d); err != nil {
			return err
		}
	}
	return nil
}

// Deliveries.

func dueKey(at time.Time, id string) []byte {
	key := make([]byte, 8, 8+len(id))
	binary.BigEndian.PutUint64(key, uint64(at.UnixNano()))
	return append(key, id...)
}

// putDelivery writes d and keeps the due index consistent with old.
func putDelivery(tx *bolt.Tx, old, d *Delivery) error {
	due := tx.Bucket(bucketDue)
	if old != nil && old.State == StatePending && old.NextAttemptAt != nil {
		if err := due.Delete(dueKey(*old.NextAttemptAt, old.ID)); err != nil {
			return err
		}
	}
	if d.State == StatePending && d.NextAttemptAt != nil {
		if err := due.Put(dueKey(*d.NextAttemptAt, d.ID), nil); err != nil {
			return err
		}
	}
	return putJSON(tx.Bucket(bucketDeliveries), d.ID, d)
}

func (s *store) delivery(id string) (Delivery, error) {
	var d Delivery
	err := s.db.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketDeliveries), id, &d) })
	return d, err
}

// updateDelivery applies fn to the stored delivery atomically. fn returns
// false to leave the record unchanged.
func (s *store) updateDelivery(id string, fn func(*Delivery) bool) (Delivery, error) {
	var out Delivery
	err := s.db.Update(func(tx *bolt.Tx) error {
		var d Delivery
		if err := getJSON(tx.Bucket(bucketDeliveries), id, &d); err != nil {
			return err
		}
		old := d
		if !fn(&d) {
			out = old
			return nil
		}
		out = d
		return putDelivery(tx, &old, &d)
	})
	return out, err
}

// dueDeliveries returns up to limit pending delivery IDs due at or before now.
func (s *store) dueDeliveries(now time.Time, limit int) ([]string, error) {
	var out []string
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketDue).Cursor()
		bound := uint64(now.UnixNano())
		for k, _ := c.First(); k != nil && len(out) < limit; k, _ = c.Next() {
			if binary.BigEndian.Uint64(k[:8]) > bound {
				break
			}
			out = append(out, string(k[8:]))
		}
		return nil
	})
	return out, err
}

// nextDue returns the earliest pending attempt time.
func (s *store) nextDue() (time.Time, bool) {
	var at time.Time
	var ok bool
	_ = s.db.View(func(tx *bolt.Tx) error {
		k, _ := tx.Bucket(bucketDue).Cursor().First()
		if k != nil {
			at, ok = time.Unix(0, int64(binary.BigEndian.Uint64(k[:8]))), true
		}
		return nil
	})
	return at, ok
}

func (s *store) pendingDeliveries() ([]Delivery, error) {
	var out []Delivery
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketDue).ForEach(func(key, _ []byte) error {
			var d Delivery
			if getJSON(tx.Bucket(bucketDeliveries), string(key[8:]), &d) == nil {
				out = append(out, d)
			}
			return nil
		})
	})
	return out, err
}

func (s *store) pendingCount() int {
	n := 0
	_ = s.db.View(func(tx *bolt.Tx) error {
		n = tx.Bucket(bucketDue).Stats().KeyN
		return nil
	})
	return n
}

// deliveries lists deliveries newest first.
func (s *store) deliveries(match func(*Delivery) bool, limit int) ([]Delivery, error) {
	out := []Delivery{}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketDeliveries).Cursor()
		for k, raw := c.Last(); k != nil && len(out) < limit; k, raw = c.Prev() {
			var d Delivery
			if err := json.Unmarshal(raw, &d); err != nil {
				continue
			}
			if match(&d) {
				out = append(out, d)
			}
		}
		return nil
	})
	return out, err
}

// countStates returns delivery counts by state for one subscription ("" for
// all).
func (s *store) countStates(subscriptionID string) map[string]int {
	out := map[string]int{}
	_ = s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketDeliveries).ForEach(func(_, raw []byte) error {
			var d Delivery
			if json.Unmarshal(raw, &d) == nil && (subscriptionID == "" || d.SubscriptionID == subscriptionID) {
				out[d.State]++
			}
			return nil
		})
	})
	return out
}

// Events.

func (s *store) event(id string) (event, error) {
	var e event
	err := s.db.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketEvents), id, &e) })
	return e, err
}

func hashedKey(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

func timeValue(at time.Time) []byte {
	value := make([]byte, 8)
	binary.BigEndian.PutUint64(value, uint64(at.Unix()))
	return value
}

// capture is one detected event with the deliveries to create for it.
// keys[i] is the per-subscription dedupe key for deliveries[i], so each
// subscription receives a source message at most once even when the source
// reports it more than once (moves, labels, duplicate joins).
type capture struct {
	event      event
	deliveries []Delivery
	keys       []string
}

// commitCaptures atomically stores new events, their deliveries, and the
// source checkpoint, skipping deliveries whose dedupe key was already
// captured. It returns the number of deliveries created.
func (s *store) commitCaptures(integration identity.Integration, captures []capture, state sourceState, now time.Time) (int, error) {
	created := 0
	err := s.db.Update(func(tx *bolt.Tx) error {
		keys := tx.Bucket(bucketEventKeys)
		for _, c := range captures {
			var fresh []Delivery
			for i, d := range c.deliveries {
				hk := hashedKey(c.keys[i])
				if keys.Get(hk) != nil {
					continue
				}
				if err := keys.Put(hk, timeValue(now)); err != nil {
					return err
				}
				fresh = append(fresh, d)
			}
			if len(fresh) == 0 {
				continue
			}
			if err := putJSON(tx.Bucket(bucketEvents), c.event.ID, c.event); err != nil {
				return err
			}
			for i := range fresh {
				if err := putDelivery(tx, nil, &fresh[i]); err != nil {
					return err
				}
			}
			created += len(fresh)
		}
		return putJSON(tx.Bucket(bucketSources), string(integration), state)
	})
	return created, err
}

// insertEvent stores a single event and deliveries (test and replay paths).
func (s *store) insertEvent(e *event, deliveries []Delivery) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if e != nil {
			if err := putJSON(tx.Bucket(bucketEvents), e.ID, e); err != nil {
				return err
			}
		}
		for i := range deliveries {
			if err := putDelivery(tx, nil, &deliveries[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// Sources.

func (s *store) source(integration identity.Integration) sourceState {
	var state sourceState
	_ = s.db.View(func(tx *bolt.Tx) error { return getJSON(tx.Bucket(bucketSources), string(integration), &state) })
	return state
}

func (s *store) putSource(integration identity.Integration, state sourceState) error {
	return s.db.Update(func(tx *bolt.Tx) error { return putJSON(tx.Bucket(bucketSources), string(integration), state) })
}

// prune deletes final deliveries, events without pending deliveries, and
// dedupe keys older than cutoff.
func (s *store) prune(cutoff time.Time) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		pendingEvents := map[string]bool{}
		deliveries := tx.Bucket(bucketDeliveries)
		var stale [][]byte
		err := deliveries.ForEach(func(k, raw []byte) error {
			var d Delivery
			if json.Unmarshal(raw, &d) != nil {
				return nil
			}
			if !d.final() {
				pendingEvents[d.EventID] = true
			} else if d.UpdatedAt.Before(cutoff) {
				stale = append(stale, bytes.Clone(k))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range stale {
			if err := deliveries.Delete(k); err != nil {
				return err
			}
		}
		stale = stale[:0]
		events := tx.Bucket(bucketEvents)
		err = events.ForEach(func(k, raw []byte) error {
			var e event
			if json.Unmarshal(raw, &e) == nil && e.ObservedAt.Before(cutoff) && !pendingEvents[e.ID] {
				stale = append(stale, bytes.Clone(k))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range stale {
			if err := events.Delete(k); err != nil {
				return err
			}
		}
		stale = stale[:0]
		keys := tx.Bucket(bucketEventKeys)
		bound := uint64(cutoff.Unix())
		err = keys.ForEach(func(k, v []byte) error {
			if len(v) == 8 && binary.BigEndian.Uint64(v) < bound {
				stale = append(stale, bytes.Clone(k))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range stale {
			if err := keys.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}
