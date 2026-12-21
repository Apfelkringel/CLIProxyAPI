package registry

import (
	"slices"
	"testing"

	"github.com/MoeForge/moego/json"
)

func preserveModelStore(t *testing.T) {
	t.Helper()
	store := modelsCatalogStore
	store.mu.Lock()
	base, extra, data := store.base, store.extra, store.data
	store.mu.Unlock()
	t.Cleanup(func() {
		store.mu.Lock()
		store.base, store.extra, store.data = base, extra, data
		store.mu.Unlock()
	})
}

func publishClaudeCatalog(t *testing.T, models ...*ModelInfo) []string {
	t.Helper()
	data, errMarshal := json.Marshal(map[string]any{"claude": models})
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	changed, errPublish := publishCatalogBytes(data)
	if errPublish != nil {
		t.Fatal(errPublish)
	}
	return changed
}

func TestExtraModelFollowsCatalog(t *testing.T) {
	preserveModelStore(t)
	old := &ModelInfo{ID: "claude-old", DisplayName: "Old", ContextLength: 100, Thinking: &ThinkingSupport{Levels: []string{"low", "max"}}}
	publishClaudeCatalog(t, old)

	extra := []ExtraModel{{Provider: "claude", ID: "claude-next", Like: "claude-old", DisplayName: "Next"}}
	if changed := setExtraModels(extra); !slices.Equal(changed, []string{"claude"}) {
		t.Fatalf("changed providers = %v", changed)
	}
	got := LookupStaticModelInfo("claude-next")
	if got == nil || got.DisplayName != "Next" || got.ContextLength != 100 || got.Thinking == nil || !slices.Equal(got.Thinking.Levels, old.Thinking.Levels) {
		t.Fatalf("extra model = %+v", got)
	}
	if source := LookupStaticModelInfo("claude-old"); source.DisplayName != "Old" {
		t.Fatalf("source model changed: %+v", source)
	}
	if changed := setExtraModels(slices.Clone(extra)); changed != nil {
		t.Fatalf("unchanged extra models reported %v", changed)
	}

	// A refresh keeps the extra model and picks up new capabilities of its source.
	old.ContextLength = 200
	publishClaudeCatalog(t, old)
	if got = LookupStaticModelInfo("claude-next"); got == nil || got.ContextLength != 200 {
		t.Fatalf("extra model after refresh = %+v", got)
	}

	// The catalog entry wins once the catalog lists the model.
	publishClaudeCatalog(t, old, &ModelInfo{ID: "claude-next", DisplayName: "Official", ContextLength: 300})
	if models := GetClaudeModels(); len(models) != 2 || models[1].DisplayName != "Official" {
		t.Fatalf("models with official entry = %+v", models)
	}

	publishClaudeCatalog(t, old)
	if changed := setExtraModels(nil); !slices.Equal(changed, []string{"claude"}) {
		t.Fatalf("changed providers after removal = %v", changed)
	}
	if got = LookupStaticModelInfo("claude-next"); got != nil {
		t.Fatalf("removed extra model remains: %+v", got)
	}
}

func TestExtraModelWithUnknownSourceIsSkipped(t *testing.T) {
	preserveModelStore(t)
	publishClaudeCatalog(t, &ModelInfo{ID: "claude-old"})
	setExtraModels([]ExtraModel{{Provider: "claude", ID: "claude-next", Like: "claude-missing"}})
	if models := GetClaudeModels(); len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
}
