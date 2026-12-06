package hapsrv

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/AlexxIT/go2rtc/pkg/hap"
)

// Pairing is one paired controller.
type Pairing struct {
	ID     string `json:"id"`
	Public []byte `json:"public"`
	Admin  bool   `json:"admin"`
	// Pending marks a pairing made by pair-setup that the controller has not
	// used yet. If it never is (iOS refused the accessory after pairing),
	// it is dropped so the accessory can be added again.
	Pending bool `json:"pending,omitempty"`
}

// State is everything that must survive a restart. Losing it un-pairs the
// accessory, so it is written atomically.
type State struct {
	DeviceID     string    `json:"device_id"`   // "AA:BB:CC:DD:EE:FF"
	PrivateKey   []byte    `json:"private_key"` // ed25519, 64 bytes
	SetupID      string    `json:"setup_id"`    // 4 chars, for the QR payload
	ConfigNumber int       `json:"config_number"`
	DBHash       string    `json:"db_hash"` // hash of the accessory database at ConfigNumber
	Pairings     []Pairing `json:"pairings"`
	Port         int       `json:"port,omitempty"` // last HAP port, reused across restarts
}

type store struct {
	path string
	mu   sync.Mutex
	st   State
}

func openStore(path string) (*store, error) {
	s := &store{path: path}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &s.st); err != nil {
			return nil, fmt.Errorf("hapsrv: corrupt state %s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		s.st = newState()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	if len(s.st.PrivateKey) != 64 || s.st.DeviceID == "" {
		return nil, fmt.Errorf("hapsrv: state %s is missing its identity", path)
	}
	return s, nil
}

func newState() State {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	setup := make([]byte, 4)
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	r := make([]byte, 4)
	_, _ = rand.Read(r)
	for i := range setup {
		setup[i] = alphabet[int(r[i])%len(alphabet)]
	}
	return State{
		DeviceID: fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X",
			id[0], id[1], id[2], id[3], id[4], id[5]),
		PrivateKey:   hap.GenerateKey(),
		SetupID:      string(setup),
		ConfigNumber: 1,
	}
}

func (s *store) saveLocked() error {
	b, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *store) snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Pairings = append([]Pairing(nil), s.st.Pairings...)
	return st
}

func (s *store) paired() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.st.Pairings) > 0
}

func (s *store) pairing(id string) (Pairing, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.st.Pairings {
		if p.ID == id {
			return p, true
		}
	}
	return Pairing{}, false
}

func (s *store) addPairing(p Pairing) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, old := range s.st.Pairings {
		if old.ID == p.ID {
			s.st.Pairings[i].Admin = p.Admin // spec: update permissions only
			return s.saveLocked()
		}
	}
	s.st.Pairings = append(s.st.Pairings, p)
	return s.saveLocked()
}

func (s *store) removePairing(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.st.Pairings[:0]
	for _, p := range s.st.Pairings {
		if p.ID != id {
			out = append(out, p)
		}
	}
	s.st.Pairings = out
	return s.saveLocked()
}

func (s *store) setPort(p int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Port == p {
		return nil
	}
	s.st.Port = p
	return s.saveLocked()
}

// confirm clears a pairing's pending mark.
func (s *store) confirm(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.st.Pairings {
		if p.ID == id && p.Pending {
			s.st.Pairings[i].Pending = false
			return true, s.saveLocked()
		}
	}
	return false, nil
}

// onlyPending reports whether there are pairings and all are pending.
func (s *store) onlyPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.st.Pairings {
		if !p.Pending {
			return false
		}
	}
	return len(s.st.Pairings) > 0
}

// resetPairings removes every pairing (used by "Reset pairing" in the UI).
func (s *store) resetPairings() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Pairings = nil
	return s.saveLocked()
}

// syncConfigNumber bumps c# when the accessory database changed, as HAP
// requires, so controllers re-read /accessories.
func (s *store) syncConfigNumber(db []byte) (int, error) {
	sum := sha256.Sum256(db)
	h := hex.EncodeToString(sum[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.DBHash == h {
		return s.st.ConfigNumber, nil
	}
	if s.st.DBHash != "" {
		s.st.ConfigNumber++
		if s.st.ConfigNumber > 65535 {
			s.st.ConfigNumber = 1
		}
	}
	s.st.DBHash = h
	return s.st.ConfigNumber, s.saveLocked()
}
