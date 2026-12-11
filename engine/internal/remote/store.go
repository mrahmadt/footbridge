package remote

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"tailscale.com/ipn"

	"github.com/mrahmadt/footbridge/engine/internal/seal"
)

const statePurpose = "remote-state"

// sealedStore keeps the remote node's identity (machine and node keys,
// login profile, preferences) in one file encrypted with the app-held key.
// It implements ipn.StateStore.
type sealedStore struct {
	path   string
	sealer *seal.Sealer

	mu     sync.Mutex
	loaded bool
	state  map[string][]byte
}

func newSealedStore(path string, sealer *seal.Sealer) *sealedStore {
	return &sealedStore{path: path, sealer: sealer}
}

func (s *sealedStore) loadLocked() error {
	if s.loaded {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.state = map[string][]byte{}
		s.loaded = true
		return nil
	case err != nil:
		return err
	}
	plain, err := s.sealer.Open(raw, statePurpose)
	if err != nil {
		return err
	}
	state := map[string][]byte{}
	if err := json.Unmarshal(plain, &state); err != nil {
		return errors.New("the remote access identity file is unreadable")
	}
	s.state, s.loaded = state, true
	return nil
}

// ReadState implements ipn.StateStore.
func (s *sealedStore) ReadState(id ipn.StateKey) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	value, ok := s.state[string(id)]
	if !ok {
		return nil, ipn.ErrStateNotExist
	}
	return bytes.Clone(value), nil
}

// WriteState implements ipn.StateStore; nil deletes the key.
func (s *sealedStore) WriteState(id ipn.StateKey, bs []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	previous, existed := s.state[string(id)]
	if bs == nil {
		delete(s.state, string(id))
	} else {
		s.state[string(id)] = bytes.Clone(bs)
	}
	if err := s.persistLocked(); err != nil {
		if existed {
			s.state[string(id)] = previous
		} else {
			delete(s.state, string(id))
		}
		return err
	}
	return nil
}

func (s *sealedStore) persistLocked() error {
	plain, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	sealed, err := s.sealer.Seal(plain, statePurpose)
	if err != nil {
		return err
	}
	return writeAtomic(s.path, sealed)
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
