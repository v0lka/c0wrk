package core

import (
	"fmt"
	"strings"

	"github.com/v0lka/fl1nt/llm"
)

// ValidateOpenCodeGoModelIDs rejects ambiguous fl1nt registry keys for enabled Go models.
// Provider URLs must already be expanded. See specs/domains/llm-providers.md.
func ValidateOpenCodeGoModelIDs(providers []llm.ProviderEntry, overrides []string) error {
	goIDs := make(map[string]string)
	for _, provider := range providers {
		if provider.ProviderType != "openai" || provider.TokenSource != nil || !isOpenCodeGoBaseURL(provider.BaseURL) {
			continue
		}
		for _, id := range provider.Models {
			goIDs[strings.ToLower(id)] = id
		}
	}
	if len(goIDs) == 0 {
		return nil
	}
	for _, provider := range providers {
		for _, id := range provider.Models {
			if goID, ok := goIDs[strings.ToLower(id)]; ok && goID != id {
				return fmt.Errorf("OpenCode Go model ID %q conflicts with enabled model ID %q on provider %q (case-insensitive protocol lookup); enable only one spelling", goID, id, provider.Name)
			}
		}
	}
	for _, id := range overrides {
		if goID, ok := goIDs[strings.ToLower(id)]; ok && goID != id {
			return fmt.Errorf("OpenCode Go model ID %q conflicts with llm.models override %q (case-insensitive protocol lookup); use the exact enabled ID for the override", goID, id)
		}
	}
	return nil
}
