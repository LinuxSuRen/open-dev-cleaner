package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Record keeps track of one migration performed by this tool. Reverting is
// only allowed for recorded migrations: a symlink created by hand may point
// anywhere, and blindly moving its target back could destroy user data.
type Record struct {
	ID         string    `json:"id"`
	Tool       string    `json:"tool"`
	Source     string    `json:"source"`
	Target     string    `json:"target"`
	Strategy   string    `json:"strategy"`
	MigratedAt time.Time `json:"migratedAt"`
	// PrevDataRoot is the Docker data-root value before migration (empty
	// when the key did not exist). Only used by the Docker strategy.
	PrevDataRoot string `json:"prevDataRoot,omitempty"`
	// ConfigBackup is the path of the daemon.json backup, if one exists.
	ConfigBackup string `json:"configBackup,omitempty"`
}

// State is the persisted migration ledger. It lives in the user config
// directory (override with ODC_STATE for tests).
type State struct {
	mu         sync.Mutex
	Version    int      `json:"version"`
	Migrations []Record `json:"migrations"`

	path string
}

const stateVersion = 1

// LoadState reads the ledger; a missing or unreadable file yields an empty
// ledger so a broken state file never blocks planning.
func LoadState() *State {
	return &State{Version: stateVersion, path: statePath()}
}

// reloadLocked refreshes the in-memory ledger from disk. Planner and engine
// keep separate State values, so a migration recorded by one must be
// visible to the other without restarting the process.
func (s *State) reloadLocked() {
	if s.path == "" {
		s.path = statePath()
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.Migrations = nil
		}
		return
	}
	var loaded struct {
		Version    int      `json:"version"`
		Migrations []Record `json:"migrations"`
	}
	if json.Unmarshal(raw, &loaded) == nil && loaded.Version > 0 {
		s.Migrations = loaded.Migrations
	}
}

// statePath resolves the ledger location.
func statePath() string {
	if p := os.Getenv("ODC_STATE"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		// Fall back next to the user's home rather than a temp dir: a
		// reboot must not lose revert records.
		if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
			return filepath.Join(home, ".open-dev-cleaner", "migrations.json")
		}
		return filepath.Join(os.TempDir(), "open-dev-cleaner-migrations.json")
	}
	return filepath.Join(dir, "open-dev-cleaner", "migrations.json")
}

// Find returns the record for source.
func (s *State) Find(source string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for _, r := range s.Migrations {
		if samePath(r.Source, source) {
			return r, true
		}
	}
	return Record{}, false
}

// Has reports whether source was migrated to target by this tool.
func (s *State) Has(source, target string) bool {
	r, ok := s.Find(source)
	return ok && samePath(r.Target, target)
}

// FindByID returns the record with the given candidate ID. Docker records
// are keyed by their candidate ID rather than a source path.
func (s *State) FindByID(id string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	for _, r := range s.Migrations {
		if r.ID == id {
			return r, true
		}
	}
	return Record{}, false
}

// Put inserts or replaces the record of source and persists the ledger.
func (s *State) Put(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	kept := s.Migrations[:0]
	for _, old := range s.Migrations {
		if !samePath(old.Source, r.Source) {
			kept = append(kept, old)
		}
	}
	s.Migrations = append(kept, r)
	return s.saveLocked()
}

// Delete removes the record of source and persists the ledger.
func (s *State) Delete(source string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	kept := s.Migrations[:0]
	for _, old := range s.Migrations {
		if !samePath(old.Source, source) {
			kept = append(kept, old)
		}
	}
	s.Migrations = kept
	return s.saveLocked()
}

// Records returns a copy of the ledger.
func (s *State) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	out := make([]Record, len(s.Migrations))
	copy(out, s.Migrations)
	return out
}

// saveLocked writes atomically: temp file in the same directory + rename.
func (s *State) saveLocked() error {
	if s.path == "" {
		s.path = statePath()
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	s.Version = stateVersion
	if s.Migrations == nil {
		s.Migrations = []Record{}
	}
	raw, err := json.MarshalIndent(struct {
		Version    int      `json:"version"`
		Migrations []Record `json:"migrations"`
	}{s.Version, s.Migrations}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".migrations-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(raw); err != nil {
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
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	syncDir(filepath.Dir(s.path))
	return nil
}

// samePath compares two paths, folding case on case-insensitive platforms.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
