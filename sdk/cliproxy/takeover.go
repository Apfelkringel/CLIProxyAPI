package cliproxy

import (
	"context"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// takeoverModelWait bounds how long queued connections wait for credentials
// whose model list needs the network or stays empty.
const takeoverModelWait = 10 * time.Second

// waitForAuthModels blocks until every loaded credential has registered models.
// Requests served earlier would fail with "unknown provider for model". It
// returns false when the service stops first.
func (s *Service) waitForAuthModels(ctx context.Context) bool {
	timeout := time.NewTimer(takeoverModelWait)
	defer timeout.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		pending := s.authWithoutModels()
		if pending == "" {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-timeout.C:
			log.Warnf("serving before credential %s registered any models", pending)
			return true
		case <-ticker.C:
		}
	}
}

func (s *Service) authWithoutModels() string {
	if s.coreManager == nil {
		return ""
	}
	cfg := s.currentConfig()
	for _, auth := range s.coreManager.List() {
		if auth == nil || auth.Disabled || auth.Status == coreauth.StatusDisabled || !sdkAuth.OAuthProviderEnabled(cfg, auth.Provider) {
			continue
		}
		if len(registry.GetGlobalRegistry().GetModelsForClient(auth.ID)) == 0 {
			return auth.ID
		}
	}
	return ""
}
