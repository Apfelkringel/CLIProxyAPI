package cliproxy

import (
	"context"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	log "github.com/sirupsen/logrus"
)

const kvStoreRetryInterval = time.Second

func (s *Service) applyKVStoreConfig(cfg *config.Config) error {
	cache.SetThoughtSignatureTTL(cfg.EffectiveThoughtSignatureTTL())
	if s == nil {
		if errShutdown := kvstore.ShutdownLocal(); errShutdown != nil {
			log.Errorf("failed to shutdown local kv store: %v", errShutdown)
			return errShutdown
		}
		return nil
	}
	s.kvStoreManaged.Store(true)
	if cfg == nil || cfg.Home.Enabled || home.Current() != nil || cfg.KVStore.Disabled {
		if errShutdown := kvstore.ShutdownLocal(); errShutdown != nil {
			log.Errorf("failed to shutdown local kv store: %v", errShutdown)
			return errShutdown
		}
		return nil
	}
	return kvstore.ConfigureLocal(
		true,
		cfg.EffectiveKVStorePath(),
		kvstore.WithSyncMode(cfg.EffectiveKVStoreSyncMode()),
		kvstore.WithSyncInterval(cfg.EffectiveKVStoreSyncInterval()),
		kvstore.WithTTLRefreshThreshold(cfg.EffectiveKVStoreTTLRefreshThreshold()),
	)
}

// startKVStore opens the local store, or waits in the background while another
// process holds it. A process that still drains requests after a takeover keeps
// the file until it exits. Until then the in-memory fallback is used.
func (s *Service) startKVStore(ctx context.Context, cfg *config.Config) {
	if !s.kvStoreHeld(cfg) {
		s.applyKVStoreConfig(cfg)
		return
	}
	log.Info("local kv store is in use by another process; opening it once released")
	go func() {
		ticker := time.NewTicker(kvStoreRetryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if s.kvStoreHeld(s.currentConfig()) {
				continue
			}
			if s.openReleasedKVStore(ctx) {
				return
			}
		}
	}()
}

// openReleasedKVStore reports whether waiting is over. After a failed open it
// returns to the in-memory fallback, because a configured store that failed to
// open makes every lookup fail.
func (s *Service) openReleasedKVStore(ctx context.Context) bool {
	s.kvStartMu.Lock()
	defer s.kvStartMu.Unlock()
	if ctx.Err() != nil || s.applyKVStoreConfig(s.currentConfig()) == nil {
		return true
	}
	if errShutdown := kvstore.ShutdownLocal(); errShutdown != nil {
		log.Errorf("failed to reset local kv store: %v", errShutdown)
	}
	return false
}

func (s *Service) kvStoreHeld(cfg *config.Config) bool {
	return cfg != nil && !cfg.KVStore.Disabled && kvstore.HeldByAnotherProcess(cfg.EffectiveKVStorePath())
}

func (s *Service) shutdownKVStore() error {
	if s == nil {
		return nil
	}
	// Shutdown canceled the run context, so startKVStore cannot reopen the store after this.
	s.kvStartMu.Lock()
	defer s.kvStartMu.Unlock()
	s.kvStoreManaged.Store(false)
	return kvstore.ShutdownLocal()
}
