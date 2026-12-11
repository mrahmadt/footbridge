package daemon

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	linkTTL           = 10 * time.Minute
	maxLinks          = 256
	maxLinksPerClient = 32
)

type link[T any] struct {
	value     T
	principal identity.Principal
	via       string
	expires   time.Time
}

// linkSet holds unused single-use links in memory, keyed by the SHA-256 of
// their token; links do not survive an engine restart. The zero value is ready.
type linkSet[T any] struct {
	mu    sync.Mutex
	items map[string]link[T]
}

func linkKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// issue stores value for principal on the listener labelled via and returns
// its secret token. At most maxLinksPerClient unused links exist per client.
func (s *linkSet[T]) issue(now time.Time, principal identity.Principal, via string, value T) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, &tools.Error{Code: tools.CodeInternal, Message: "could not create a link"}
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := now.Add(linkTTL)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = map[string]link[T]{}
	}
	mine := 0
	for key, item := range s.items {
		if !now.Before(item.expires) {
			delete(s.items, key)
		} else if item.principal.ClientID == principal.ClientID {
			mine++
		}
	}
	if mine >= maxLinksPerClient || len(s.items) >= maxLinks {
		return "", time.Time{}, &tools.Error{Code: tools.CodeRateLimited, Message: "too many unused links; use or let some expire, then try again"}
	}
	s.items[linkKey(token)] = link[T]{value: value, principal: principal, via: via, expires: expires}
	return token, expires, nil
}

// take removes and returns the link for token. A link presented on another
// listener is consumed but refused.
func (s *linkSet[T]) take(now time.Time, token, via string) (link[T], bool) {
	if token == "" {
		return link[T]{}, false
	}
	key := linkKey(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[key]
	if !ok {
		return link[T]{}, false
	}
	delete(s.items, key)
	if item.via != via || !now.Before(item.expires) {
		return link[T]{}, false
	}
	return item, true
}

func (s *linkSet[T]) expireAll(at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, item := range s.items {
		item.expires = at
		s.items[key] = item
	}
}
