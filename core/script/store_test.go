package script

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileStoreRoundTripAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !store.Write("k", "v") {
		t.Fatal("write failed")
	}
	if got, ok := store.Read("k"); !ok || got != "v" {
		t.Fatalf("read = %q, %v", got, ok)
	}
	reopened, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Read("k"); !ok || got != "v" {
		t.Fatalf("reopened read = %q, %v", got, ok)
	}
	if !reopened.Delete("k") {
		t.Fatal("delete failed")
	}
	if _, ok := reopened.Read("k"); ok {
		t.Fatal("key survived delete")
	}
	again, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Read("k"); ok {
		t.Fatal("delete was not persisted")
	}
}

func TestFileStoreCorruptFileIsIsolated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := OpenFileStore(path)
	if err == nil {
		t.Fatal("expected an error for the corrupt file")
	}
	matches, globErr := filepath.Glob(path + ".corrupt-*")
	if globErr != nil || len(matches) != 1 {
		t.Fatalf("quarantine = %v, %v", matches, globErr)
	}
	if !store.Write("fresh", "1") {
		t.Fatal("store must work after isolation")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("store file not rewritten: %v", err)
	}
}

func TestFileStoreLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if store.Write("", "v") {
		t.Fatal("empty key accepted")
	}
	if store.Write("big", strings.Repeat("x", storeMaxValueBytes+1)) {
		t.Fatal("oversized value accepted")
	}
	if !store.Write("big", strings.Repeat("x", storeMaxValueBytes)) {
		t.Fatal("boundary value rejected")
	}
}

func TestFileStoreKeyCapacity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	// Bypass the write-rate limit by filling through a fresh store's data.
	for i := 0; i < storeMaxKeys; i++ {
		store.data[string(rune('a'+i%26))+strings.Repeat("k", i/26)] = "v"
	}
	if store.Write("one-more", "v") {
		t.Fatal("key beyond capacity accepted")
	}
	if !store.Write("a", "updated") {
		t.Fatal("updating an existing key must not hit the capacity limit")
	}
}

func TestFileStoreWriteRateLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	accepted := 0
	for i := 0; i < storeWritesPerMinute+20; i++ {
		if store.Write("k", "v") {
			accepted++
		}
	}
	if accepted != storeWritesPerMinute {
		t.Fatalf("accepted = %d, want %d", accepted, storeWritesPerMinute)
	}
}
