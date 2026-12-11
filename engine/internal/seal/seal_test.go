package seal

import (
	"bytes"
	"errors"
	"testing"
)

func TestSealRequiresUnlockAndBindsPurpose(t *testing.T) {
	var s Sealer
	if _, err := s.Seal([]byte("x"), "a"); !errors.Is(err, ErrLocked) {
		t.Fatalf("Seal before unlock = %v, want ErrLocked", err)
	}
	notified := false
	s.OnUnlock(func() { notified = true })
	if err := s.Unlock(make([]byte, 16)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("short key = %v", err)
	}
	key := bytes.Repeat([]byte{7}, KeySize)
	if err := s.Unlock(key); err != nil {
		t.Fatal(err)
	}
	if !notified {
		t.Fatal("OnUnlock callback did not run")
	}
	if err := s.Unlock(key); err != nil {
		t.Fatalf("same key again = %v", err)
	}
	if err := s.Unlock(bytes.Repeat([]byte{8}, KeySize)); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("different key = %v", err)
	}
	sealed, err := s.Seal([]byte("secret"), "webhook:1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("secret")) {
		t.Fatal("sealed output contains plaintext")
	}
	plain, err := s.Open(sealed, "webhook:1")
	if err != nil || string(plain) != "secret" {
		t.Fatalf("Open = %q, %v", plain, err)
	}
	if _, err := s.Open(sealed, "webhook:2"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("wrong purpose = %v, want ErrCorrupt", err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := s.Open(sealed, "webhook:1"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered = %v, want ErrCorrupt", err)
	}
}
