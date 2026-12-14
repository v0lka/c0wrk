package backend

import (
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/fl1nt/llm"
)

func TestGetConfig_DeepSeekVisionFromRegistry(t *testing.T) {
	const provider = "deepseek"
	models := []string{"deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro"}
	f, mock, _ := newTestAPI(t)
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		provider: {BaseURL: "https://api.deepseek.com", Models: models},
	}
	reg := llm.NewModelRegistry(nil)
	mock.registry = reg

	resp := f.GetConfig()
	if !resp.LLM.ModelsReady {
		t.Fatal("GetConfig() ModelsReady = false, want true with a live registry")
	}
	got := make(map[string]bool, len(models))
	for _, model := range resp.LLM.AllModels {
		if model.Provider == provider {
			got[model.Name] = model.Vision
		}
	}
	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			meta, known := reg.ResolveLocal(model)
			if !known || meta.Capabilities == nil {
				t.Fatalf("ResolveLocal(%q) = (%+v, %t), want known capabilities", model, meta, known)
			}
			if vision, found := got[model]; !found || vision != meta.Capabilities.Attachment {
				t.Errorf("GetConfig() Vision for %s/%s = (%t, present=%t), want (%t, present=true)",
					provider, model, vision, found, meta.Capabilities.Attachment)
			}
		})
	}
}
