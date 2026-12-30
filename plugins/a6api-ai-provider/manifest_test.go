package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestManifestMatchesDeclaredProviderAndCommands(t *testing.T) {
	raw, err := os.ReadFile("gonavi.plugin.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Icon        string   `json:"icon"`
		Permissions []string `json:"permissions"`
		Window      struct {
			Entry string `json:"entry"`
		} `json:"window"`
		Contributes struct {
			Commands []struct {
				ID string `json:"id"`
			} `json:"commands"`
			AIProviders []struct {
				ID             string `json:"id"`
				Name           string `json:"name"`
				Command        string `json:"command"`
				Icon           string `json:"icon"`
				DefaultBaseURL string `json:"defaultBaseUrl"`
				SupportsTools  bool   `json:"supportsTools"`
				Models         []struct {
					ID              string `json:"id"`
					Name            string `json:"name"`
					ContextWindow   int    `json:"contextWindow"`
					MaxOutputTokens int    `json:"maxOutputTokens"`
				} `json:"models"`
			} `json:"aiProviders"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if manifest.ID != "com.gonavi.a6api-ai" {
		t.Fatalf("unexpected id: %q", manifest.ID)
	}
	if manifest.Icon != "" {
		t.Fatalf("top-level icon must stay unset so GoNavi 1.2.8 resolves contributes.aiProviders icon under plugins/a6api-ai-provider/: got %q", manifest.Icon)
	}
	if len(manifest.Contributes.AIProviders) != 1 {
		t.Fatalf("expected 1 aiProvider, got %d", len(manifest.Contributes.AIProviders))
	}
	p := manifest.Contributes.AIProviders[0]
	if p.ID != providerID || p.Name != providerName || p.DefaultBaseURL != defaultBaseURL {
		t.Fatalf("provider mismatch: %+v", p)
	}
	if _, err := os.Stat(p.Icon); err != nil {
		t.Fatalf("missing provider icon %q: %v", p.Icon, err)
	}
	if _, err := os.Stat(manifest.Window.Entry); err != nil {
		t.Fatalf("missing window entry %q: %v", manifest.Window.Entry, err)
	}
	codeModels := providerModels()
	if len(p.Models) != len(codeModels) {
		t.Fatalf("model count mismatch: manifest=%d code=%d", len(p.Models), len(codeModels))
	}
	for i, model := range codeModels {
		if model.ContextWindow < 1024 || model.ContextWindow > 262144 {
			t.Fatalf("model[%d] contextWindow=%d outside market/host contract bounds [1024, 262144]", i, model.ContextWindow)
		}
		if p.Models[i].ID != model.ID || p.Models[i].Name != model.Name || p.Models[i].ContextWindow != model.ContextWindow || p.Models[i].MaxOutputTokens != model.MaxOutputTokens {
			t.Fatalf("model[%d] mismatch: manifest=%+v code=%+v", i, p.Models[i], model)
		}
	}
	handlers := newHandlers(nil, &accountService{})
	for _, cmd := range manifest.Contributes.Commands {
		if _, ok := handlers[cmd.ID]; !ok {
			t.Fatalf("manifest command %q has no registered handler", cmd.ID)
		}
	}
	if len(manifest.Contributes.Commands) != len(handlers) {
		t.Fatalf("command count mismatch: manifest=%d handlers=%d", len(manifest.Contributes.Commands), len(handlers))
	}
}
