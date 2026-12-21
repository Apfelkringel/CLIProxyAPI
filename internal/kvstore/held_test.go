package kvstore

import (
	"path/filepath"
	"testing"
)

func TestHeldByAnotherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	if HeldByAnotherProcess(path) {
		t.Fatal("missing store reported as held")
	}
	store, errOpen := OpenBoltStore(path)
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	if !HeldByAnotherProcess(path) {
		t.Fatal("open store not reported as held")
	}
	if errClose := store.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	if HeldByAnotherProcess(path) {
		t.Fatal("closed store reported as held")
	}
}
