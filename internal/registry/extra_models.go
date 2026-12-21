package registry

import (
	"fmt"
	"slices"
	"strings"

	log "github.com/sirupsen/logrus"
)

// ExtraModel adds a model the general catalog does not list yet. It copies the
// capabilities of Like, a model of the same provider, and changes the ID and name.
type ExtraModel struct {
	Provider    string `yaml:"provider" json:"provider"`
	ID          string `yaml:"id" json:"id"`
	Like        string `yaml:"like" json:"like"`
	DisplayName string `yaml:"display-name,omitempty" json:"display-name,omitempty"`
}

func (m ExtraModel) validate() error {
	if (&staticModelsJSON{}).extraSection(m.Provider) == nil {
		return fmt.Errorf("unsupported provider %q", m.Provider)
	}
	for name, value := range map[string]string{"id": m.ID, "like": m.Like} {
		if value == "" || strings.TrimSpace(value) != value {
			return fmt.Errorf("%s must be set without surrounding spaces", name)
		}
	}
	return nil
}

// extraSection returns the catalog section that accepts extra models for a provider.
// Codex and Devin are absent because their own catalogs also describe each model.
func (d *staticModelsJSON) extraSection(provider string) *[]*ModelInfo {
	switch provider {
	case "claude":
		return &d.Claude
	case "gemini":
		return &d.Gemini
	case "vertex":
		return &d.Vertex
	case "aistudio":
		return &d.AIStudio
	case "copilot":
		return &d.Copilot
	case "kimi":
		return &d.Kimi
	case "antigravity":
		return &d.Antigravity
	case "xai":
		return &d.XAI
	case "meta":
		return &d.Meta
	default:
		return nil
	}
}

// withExtraModels returns a copy of the catalog with extra models appended.
// A model the catalog already lists wins over an extra model with the same ID.
func (d *staticModelsJSON) withExtraModels(extra []ExtraModel) *staticModelsJSON {
	next := *d
	for _, item := range extra {
		section := next.extraSection(item.Provider)
		if section == nil || findStaticModel(*section, item.ID) != nil {
			continue
		}
		model := cloneModelInfo(findStaticModel(*section, item.Like))
		if model == nil {
			log.Warnf("extra model %s skipped: %s has no model %s in the catalog", item.ID, item.Provider, item.Like)
			continue
		}
		model.ID = item.ID
		model.DisplayName = item.DisplayName
		if model.DisplayName == "" {
			model.DisplayName = item.ID
		}
		if model.Name != "" {
			model.Name = strings.Replace(model.Name, item.Like, item.ID, 1)
		}
		*section = append(slices.Clone(*section), model)
	}
	return &next
}

// setExtraModels applies the configured extra models to the current catalog and
// reports the providers whose models changed.
func setExtraModels(extra []ExtraModel) []string {
	store := modelsCatalogStore
	store.mu.Lock()
	defer store.mu.Unlock()
	if slices.Equal(store.extra, extra) {
		return nil
	}
	store.extra = slices.Clone(extra)
	if store.base == nil {
		return nil
	}
	old := store.data
	store.data = store.base.withExtraModels(store.extra)
	store.data.ApplyCodexEffortUpdates(store.codex)
	return detectChangedProviders(old, store.data)
}
