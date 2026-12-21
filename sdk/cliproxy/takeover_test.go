package cliproxy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
)

func TestReleasedKVStoreOpensAfterFailedAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	other, errOpen := kvstore.OpenBoltStore(path)
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	cfg := &config.Config{}
	cfg.KVStore.Path = path
	s := &Service{cfg: cfg}
	t.Cleanup(func() { _ = s.shutdownKVStore() })
	if !s.kvStoreHeld(cfg) || s.openReleasedKVStore(t.Context()) {
		t.Fatal("store opened while another holder has it")
	}
	if errClose := other.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	if !s.openReleasedKVStore(t.Context()) || !s.kvStoreHeld(cfg) {
		t.Fatal("released store was not opened")
	}
	if errShutdown := s.shutdownKVStore(); errShutdown != nil {
		t.Fatal(errShutdown)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if !s.openReleasedKVStore(stopped) || s.kvStoreHeld(cfg) {
		t.Fatal("store reopened after shutdown")
	}
}
