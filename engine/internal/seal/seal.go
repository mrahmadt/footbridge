// Package seal encrypts engine secrets at rest with a key held by the
// Footbridge app in the macOS Keychain. The engine receives the key over its
// private control channel after start-up; until then it is locked and cannot
// create or use sealed secrets.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"sync"
)

// KeySize is the required key length in bytes.
const KeySize = 32

var (
	// ErrLocked means the app has not supplied the sealing key yet.
	ErrLocked = errors.New("secret storage is locked")
	// ErrInvalidKey means a key of the wrong length was supplied.
	ErrInvalidKey = errors.New("the sealing key must be 32 bytes")
	// ErrKeyMismatch means a different key was already supplied.
	ErrKeyMismatch = errors.New("a different sealing key is already in use")
	// ErrCorrupt means sealed data could not be authenticated.
	ErrCorrupt = errors.New("sealed data could not be decrypted")
)

// Sealer encrypts small secrets with AES-256-GCM.
type Sealer struct {
	mu      sync.RWMutex
	aead    cipher.AEAD
	key     []byte
	waiters []func()
}

// Unlock installs the key. Supplying the same key again is a no-op.
func (s *Sealer) Unlock(key []byte) error {
	if len(key) != KeySize {
		return ErrInvalidKey
	}
	s.mu.Lock()
	if s.aead != nil {
		same := subtle.ConstantTimeCompare(s.key, key) == 1
		s.mu.Unlock()
		if !same {
			return ErrKeyMismatch
		}
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.aead = aead
	s.key = append([]byte(nil), key...)
	waiters := s.waiters
	s.waiters = nil
	s.mu.Unlock()
	for _, fn := range waiters {
		fn()
	}
	return nil
}

// Unlocked reports whether a key is installed.
func (s *Sealer) Unlocked() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.aead != nil
}

// OnUnlock runs fn once the sealer is unlocked (immediately if it already is).
func (s *Sealer) OnUnlock(fn func()) {
	s.mu.Lock()
	if s.aead == nil {
		s.waiters = append(s.waiters, fn)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	fn()
}

// Seal encrypts plaintext; purpose is bound as associated data so a value
// sealed for one use cannot be substituted for another.
func (s *Sealer) Seal(plaintext []byte, purpose string) ([]byte, error) {
	s.mu.RLock()
	aead := s.aead
	s.mu.RUnlock()
	if aead == nil {
		return nil, ErrLocked
	}
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plaintext)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plaintext, []byte(purpose)), nil
}

// Open decrypts a value produced by Seal with the same purpose.
func (s *Sealer) Open(sealed []byte, purpose string) ([]byte, error) {
	s.mu.RLock()
	aead := s.aead
	s.mu.RUnlock()
	if aead == nil {
		return nil, ErrLocked
	}
	if len(sealed) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrCorrupt
	}
	nonce, body := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, body, []byte(purpose))
	if err != nil {
		return nil, ErrCorrupt
	}
	return plain, nil
}
