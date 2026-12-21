// Package core is Bunshare without a user interface: identity, pairing,
// discovery, the encrypted file server, and transfers.
package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Version is shown in Settings and used for every platform's package.
const Version = "1.2.0"

const DefaultPort = 47800

// Access levels a share can give a paired device. Absent means no access.
const (
	AccessRead  = "read"
	AccessWrite = "write"
)

type Peer struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Addr     string    `json:"addr,omitempty"` // last address that worked; only a hint
	PairedAt time.Time `json:"paired_at"`
}

type Share struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Path   string            `json:"path"`
	Access map[string]string `json:"access"` // peer ID -> AccessRead / AccessWrite
}

type Config struct {
	Name          string  `json:"name"`
	Port          int     `json:"port"`
	DownloadDir   string  `json:"download_dir"`
	Paused        bool    `json:"paused"`
	SetupDone     bool    `json:"setup_done"`
	SegoeFont     bool    `json:"segoe_font"` // Segoe UI instead of the classic Windows font
	NoUpdateCheck bool    `json:"no_update_check"`
	Peers         []Peer  `json:"peers"`
	Shares        []Share `json:"shares"`
}

func (c Config) Peer(id string) *Peer {
	for i := range c.Peers {
		if c.Peers[i].ID == id {
			return &c.Peers[i]
		}
	}
	return nil
}

func (c Config) Share(id string) *Share {
	for i := range c.Shares {
		if c.Shares[i].ID == id {
			return &c.Shares[i]
		}
	}
	return nil
}

func (c Config) clone() Config {
	out := c
	out.Peers = append([]Peer(nil), c.Peers...)
	out.Shares = append([]Share(nil), c.Shares...)
	for i := range out.Shares {
		m := make(map[string]string, len(out.Shares[i].Access))
		for k, v := range out.Shares[i].Access {
			m[k] = v
		}
		out.Shares[i].Access = m
	}
	return out
}

// Store keeps the settings in memory and on disk.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

func OpenStore(dir string, defaults Config) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "config.json"), cfg: defaults}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, s.save(s.cfg)
	}
	if err != nil {
		return nil, err
	}
	// A damaged file is an error. Starting over would silently drop pairings.
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		return nil, fmt.Errorf("settings file %s is damaged: %w", s.path, err)
	}
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.clone()
}

// Update applies fn to a copy, and keeps it only if it was also saved.
func (s *Store) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

func (s *Store) save(c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b)
}

func writeFileAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // created 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
