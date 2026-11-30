package openai

import (
	"strings"
	"testing"
)

func TestGPTImage26DefaultCatalog(t *testing.T) {
	want := map[string]bool{"gpt-image-2.6": false, "gpt-image-2.6-flare": false, "gpt-image-2.6-sunburst": false}
	for _, model := range DefaultModels {
		if !strings.HasPrefix(model.ID, "gpt-image-2.6") {
			continue
		}
		if _, ok := want[model.ID]; !ok {
			t.Fatalf("unexpected GPT Image 2.6 catalog entry %q", model.ID)
		}
		if want[model.ID] {
			t.Fatalf("duplicate catalog entry %q", model.ID)
		}
		want[model.ID] = true
		if model.OwnedBy != "openai" || model.Object != "model" || model.DisplayName == "" || model.Created != 1793750400 {
			t.Fatalf("invalid catalog metadata: %+v", model)
		}
	}
	for model, found := range want {
		if !found {
			t.Errorf("missing catalog model %s", model)
		}
	}
}

func TestGPTImage26ExactModels(t *testing.T) {
	for _, model := range []string{"gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst", " gpt-image-2.6 "} {
		if !IsGPTImage26Model(model) {
			t.Errorf("known model excluded: %q", model)
		}
	}
	for _, model := range []string{"gpt-image-2.5-flare", "gpt-image-2.6-future", "gpt-image-2.6-flare-2026-11-05", "gpt-image-2.6-sunburst-20261105", "gpt-image-2.60", ""} {
		if IsGPTImage26Model(model) {
			t.Errorf("unknown model included: %q", model)
		}
	}
}
