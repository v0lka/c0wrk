package backend

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

func TestOpenCodeGoRejectsCaseDistinctSettings(t *testing.T) {
	const provider = "fixture-go"
	f, _, path := newTestAPI(t)
	t.Setenv("C0WRK_TEST_GO_URL", "https://opencode.ai/inference/go/openai/v1")
	req := LLMFullConfigRequest{OpenAICompatible: map[string]ProviderConfigRequest{
		provider: {BaseURL: "${C0WRK_TEST_GO_URL}", APIKey: "fixture-key", Models: &[]string{"Model"}},
	}}
	if err := f.UpdateLLMConfig(req); err != nil {
		t.Fatalf("enable Model: %v", err)
	}
	pin := ModelConfigRequest{ContextWindow: 128000, OutputLimit: 16000, Protocol: "responses"}
	if err := f.SetModelConfig("Model", pin); err != nil {
		t.Fatalf("pin exact Go ID: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	entry := req.OpenAICompatible[provider]
	entry.Models = &[]string{"Model", "model"}
	req.OpenAICompatible[provider] = entry
	if err := f.UpdateLLMConfig(req); err == nil || !strings.Contains(err.Error(), "case-insensitive protocol lookup") {
		t.Errorf("enable Model and model: got %v, want case collision", err)
	}
	pin.Protocol = "chat_completions"
	if err := f.SetModelConfig("model", pin); err == nil || !strings.Contains(err.Error(), "case-insensitive protocol lookup") {
		t.Errorf("pin alternate spelling model: got %v, want case collision", err)
	}
	if got := f.config.LLM.OpenAICompatible[provider].Models; !slices.Equal(got, []string{"Model"}) {
		t.Errorf("enabled Go IDs = %v, want [Model]", got)
	}
	if got := f.config.LLM.Models; got["Model"].Protocol != "responses" || got["model"] != (config.ModelOverride{}) {
		t.Errorf("model overrides = %v, want original Responses pin only", got)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("rejected OpenCode Go settings changed the saved config")
	}
}
