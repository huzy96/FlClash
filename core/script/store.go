package script

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store capacity and frequency limits. Every script shares one keyspace, so
// a runaway script must not grow the file or the write rate without bound.
const (
	storeMaxKeys         = 1024
	storeMaxValueBytes   = 128 << 10
	storeMaxFileBytes    = 8 << 20
	storeWritesPerMinute = 120
)

// FileStore is the persistent $persistentStore backend: one JSON object on
// disk, serialized access, and every mutation lands through write-temp,
// fsync, rename so a crash mid-write never corrupts the last good state.
type FileStore struct {
	mu     sync.Mutex
	path   string
	data   map[string]string
	writes []time.Time
}

// OpenFileStore loads the store at path. An unreadable or corrupt file is
// moved aside and the store starts empty; the error is in the logs, never
// on the script path.
func OpenFileStore(path string) (*FileStore, error) {
	s := &FileStore{path: path, data: map[string]string{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if len(raw) > storeMaxFileBytes {
		return s, isolateStore(path, errors.New("store file too large"))
	}
	decoded := map[string]string{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return s, isolateStore(path, err)
	}
	for key, value := range decoded {
		if len(key) == 0 || len(s.data) >= storeMaxKeys {
			continue
		}
		if len(value) > storeMaxValueBytes {
			continue
		}
		s.data[key] = value
	}
	return s, nil
}

// isolateStore moves a corrupt file out of the way so the next start does
// not trip over it again.
func isolateStore(path string, cause error) error {
	quarantine := path + ".corrupt-" + time.Now().Format("20060102-150405")
	if err := os.Rename(path, quarantine); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (s *FileStore) Read(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.data[key]
	return value, ok
}

// Write sets one key and persists; it reports false when a limit or the
// disk refuses, matching the Surge convention of a boolean result.
func (s *FileStore) Write(key, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == "" || len(value) > storeMaxValueBytes {
		return false
	}
	if _, exists := s.data[key]; !exists && len(s.data) >= storeMaxKeys {
		return false
	}
	if !s.allowWriteLocked() {
		return false
	}
	s.data[key] = value
	if err := s.persistLocked(); err != nil {
		delete(s.data, key)
		return false
	}
	return true
}

// Delete removes one key; deleting an absent key still succeeds.
func (s *FileStore) Delete(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[key]; !exists {
		return true
	}
	if !s.allowWriteLocked() {
		return false
	}
	old := s.data[key]
	delete(s.data, key)
	if err := s.persistLocked(); err != nil {
		s.data[key] = old
		return false
	}
	return true
}

// allowWriteLocked admits storeWritesPerMinute mutations on a sliding
// window, so a script in a loop cannot hammer the disk.
func (s *FileStore) allowWriteLocked() bool {
	now := time.Now()
	cutoff := now.Add(-time.Minute)
	kept := s.writes[:0]
	for _, at := range s.writes {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	s.writes = kept
	if len(s.writes) >= storeWritesPerMinute {
		return false
	}
	s.writes = append(s.writes, now)
	return true
}

// persistLocked writes the whole store atomically: temp file in the same
// directory, fsync, rename, then fsync the directory so the rename itself
// survives a crash.
func (s *FileStore) persistLocked() error {
	raw, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".script-store-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	if dirFd, err := os.Open(dir); err == nil {
		_ = dirFd.Sync()
		_ = dirFd.Close()
	}
	return nil
}
