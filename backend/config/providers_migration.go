package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/v0lka/fl1nt/llm"
	"gopkg.in/yaml.v3"
)

// The anthropic / chatgpt / kimi provider sections are multi-instance maps,
// but builds before that carried each as a single flat record (the
// "singleton shape": api_key / models / auth / output_token_reserve /
// auto_retry_seconds directly under the section key). providers_migration.go
// bridges the two:
//
//   - UnmarshalYAML detects a legacy singleton at the RAW YAML level (the
//     map type cannot hold it — decoding `{api_key: ...}` into
//     map[string]AnthropicConfig fails), wraps the record into the map
//     shape under the section's own name, and remembers the section;
//   - migrateLegacyProviders (the same load-time shape as the legacy
//     single-LLM section migration: after ApplyDefaults, before validate,
//     warnings surface through configLoadErrors) reports the rewrite, drops
//     a rewritten singleton that was never configured (no credential, no
//     models, no oauth mode — no typed instance is materialized, the user
//     creates the provider themselves; a pristine drop is silent,
//     non-default knobs warn), and reconciles the names a kept typed
//     instance now owns — a compatible entry of the same name is
//     SHADOWED: it stays in the YAML but leaves every provider enumeration,
//     a default_model pin left dangling by the shadowing is re-pointed
//     fail-soft, and service_models pins naming the shadowed provider are
//     kept with a warning.
//
// The rewrite happens at decode, so the first save persists the map shape
// and the migration is naturally one-shot: a singleton that was already
// migrated re-decodes as the map it has become, and an operator instance
// under the section's own name never enters the legacy path again.

// legacyProviderSectionKeys is the complete key set of the singleton
// records: a section whose every top-level key is in this set (and whose
// values have the singleton's scalar/sequence shape) is legacy.
var legacyProviderSectionKeys = map[string]bool{
	"api_key":              true,
	"models":               true,
	"auth":                 true,
	"output_token_reserve": true,
	"auto_retry_seconds":   true,
}

// legacyProviderAuthKeys is the key set inside a singleton auth: record
// (ChatGPTAuthConfig.Mode, KimiAuthConfig.Mode/Region).
var legacyProviderAuthKeys = map[string]bool{
	"mode":   true,
	"region": true,
}

// legacyProviderSectionOrder fixes the warning order for the migrated
// sections, independent of their order in the document.
var legacyProviderSectionOrder = []string{"anthropic", "chatgpt", "kimi"}

// UnmarshalYAML decodes the llm section, accepting the legacy singleton
// shape of the anthropic / chatgpt / kimi sections: each is rewritten into
// the map shape under its own section name before decoding, and the
// rewritten sections are recorded on the config for
// migrateLegacyProviders to report.
func (c *LLMConfig) UnmarshalYAML(value *yaml.Node) error {
	legacy, err := rewriteLegacyProviderSections(value)
	if err != nil {
		return err
	}
	type plainLLMConfig LLMConfig
	var plain plainLLMConfig
	if err := value.Decode(&plain); err != nil {
		return err
	}
	*c = LLMConfig(plain)
	c.legacyProviderSections = legacy
	return nil
}

// unwrapAliasNode resolves one YAML alias to its anchored value: a provider
// section arriving as `anthropic: *anchor` is otherwise invisible to the
// singleton rewrite and the ambiguous-shape error alike (neither inspects
// AliasNode contents), and the decode that would surface instead fails with
// a map-form error naming neither the section nor the key.
func unwrapAliasNode(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		return node.Alias
	}
	return node
}

// rewriteLegacyProviderSections walks the llm mapping node and rewrites
// every legacy singleton provider section into the map shape
// (`anthropic: {api_key: k}` → `anthropic: {anthropic: {api_key: k}}`).
// It returns the rewritten section names in canonical order; nil when the
// document already uses the map shape. It returns an error when a provider
// section mixes singleton fields with keys the singleton shape does not
// define, or with map-form instance records named like singleton fields:
// decoding such a section as the map form cannot work faithfully (a scalar
// under an unknown key is not an instance record; a mixed record-named
// entry turns the singleton half into garbage instances) and the unmarshal
// error that would surface instead names neither the section nor the key.
// A top-level auth key holding a non-mapping value is diagnosed first
// (providerAuthShapeError): the wrapped singleton would hand it to the
// auth struct's decode, which fails naming neither the section nor the
// key — and an anthropic section loses the key outright. An llm-level
// merge key (`<<`) is expanded before the scan: the merge feeds the plain
// decode the anchor mapping's own nodes, so singleton-shaped provider
// sections inside the anchor must be classified and rewritten in place or
// they reach the decode unwrapped and die with raw type errors naming
// neither the section nor the merge key.
func rewriteLegacyProviderSections(node *yaml.Node) ([]string, error) {
	return rewriteLegacyProviderSectionsNode(node, map[*yaml.Node]bool{})
}

// rewriteLegacyProviderSectionsNode is the recursive body of
// rewriteLegacyProviderSections. visited guards alias cycles (a
// self-referencing anchor is pathological but must not loop forever): an
// anchor already walked is skipped — its pairs were rewritten by the
// first visit, and the shared nodes make the rewrite visible to every
// later reference.
func rewriteLegacyProviderSectionsNode(node *yaml.Node, visited map[*yaml.Node]bool) ([]string, error) {
	if node == nil || node.Kind != yaml.MappingNode || visited[node] {
		return nil, nil
	}
	visited[node] = true
	var migrated map[string]bool
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], unwrapAliasNode(node.Content[i+1])
		if keyNode.Value == "<<" {
			// yaml.v3's merge rules: the merge value is a mapping (literal
			// or alias) or a sequence of mappings merged in order; anything
			// else is the decode's own error, unchanged from before the
			// typed schema.
			merged := []*yaml.Node{valueNode}
			if valueNode.Kind == yaml.SequenceNode {
				merged = valueNode.Content
			}
			for _, entry := range merged {
				entry = unwrapAliasNode(entry)
				names, err := rewriteLegacyProviderSectionsNode(entry, visited)
				if err != nil {
					return nil, err
				}
				for _, name := range names {
					if migrated == nil {
						migrated = make(map[string]bool, 1)
					}
					migrated[name] = true
				}
			}
			continue
		}
		if !slices.Contains(legacyProviderSectionOrder, keyNode.Value) {
			continue
		}
		if err := providerAuthShapeError(keyNode.Value, valueNode); err != nil {
			return nil, err
		}
		if !isLegacyProviderSection(valueNode) {
			if err := ambiguousLegacyProviderError(keyNode.Value, valueNode); err != nil {
				return nil, err
			}
			continue
		}
		name := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: keyNode.Value}
		wrapped := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{name, valueNode}}
		node.Content[i+1] = wrapped
		if migrated == nil {
			migrated = make(map[string]bool, 1)
		}
		migrated[keyNode.Value] = true
	}
	if len(migrated) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(migrated))
	for _, section := range legacyProviderSectionOrder {
		if migrated[section] {
			names = append(names, section)
		}
	}
	return names, nil
}

// isLegacyProviderSection reports whether the node carries the singleton
// record: a non-empty mapping whose every top-level key is one of the
// singleton fields, with the singleton's value shapes — api_key /
// models / output_token_reserve / auto_retry_seconds hold scalars or
// sequences (a mapping there is a map-form instance record instead), and
// auth holds either a mapping whose mode/region values are scalars or is
// itself treated as an instance name (a degenerate map-form instance). An
// empty section is map-form (an empty instance set), not a legacy singleton.
// Values are inspected through aliases: `mode: *m` anchored to a scalar is
// the singleton shape, anchored to a mapping a map-form record.
func isLegacyProviderSection(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.MappingNode || len(node.Content) < 2 {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], unwrapAliasNode(node.Content[i+1])
		if !legacyProviderSectionKeys[keyNode.Value] {
			return false
		}
		if keyNode.Value == "auth" && valueNode.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(valueNode.Content); j += 2 {
				if !legacyProviderAuthKeys[valueNode.Content[j].Value] {
					return false
				}
				// The singleton auth values are scalars; a mapping or
				// sequence under a known key is a map-form record, not the
				// singleton shape — wrapping it would make the load error
				// describe a doubled section absent from the document.
				// Aliases read through to their anchored value: `mode: *m`
				// anchored to a scalar is the singleton shape.
				if unwrapAliasNode(valueNode.Content[j+1]).Kind != yaml.ScalarNode {
					return false
				}
			}
			continue
		}
		if valueNode.Kind == yaml.MappingNode {
			return false
		}
	}
	return true
}

// providerAuthShapeError diagnoses a provider section whose top-level auth
// key cannot survive the singleton rewrite: a non-mapping auth value fails
// the wrapped singleton's auth decode naming neither the section nor the
// key (an anthropic section loses the key outright — its singleton record
// has no auth field), and an anthropic auth mapping alongside singleton
// fields is dropped by the same wrap decode. A YAML-null auth (`auth:`
// empty, `auth: null`/`~`, an alias to a null anchor) is not a violation:
// it is an unset key that decoded to the zero auth record before the typed
// schema — and still does inside a map-form instance record — so refusing
// it would break a previously-loading hand-edited config with a message
// that misdescribes the input ("holds a scalar or sequence" — nothing is
// held). nil when every top-level auth value survives its section's shape:
// a mapping under auth is the chatgpt/kimi singleton auth record, or a
// legal map-form instance named "auth" (the only auth shape an anthropic
// section without singleton fields may carry).
func providerAuthShapeError(section string, node *yaml.Node) error {
	node = unwrapAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	var (
		authValue     *yaml.Node
		singletonKeys []string
	)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], unwrapAliasNode(node.Content[i+1])
		if key.Value == "auth" && authValue == nil {
			authValue = value
			continue
		}
		// A mapping value under a singleton key is a map-form instance
		// record (an instance literally named e.g. "models"), matching
		// ambiguousLegacyProviderError's singleton test.
		if legacyProviderSectionKeys[key.Value] && value.Kind != yaml.MappingNode {
			singletonKeys = append(singletonKeys, key.Value)
		}
	}
	if authValue == nil {
		return nil
	}
	if authValue.Kind == yaml.ScalarNode && authValue.Tag == "!!null" {
		// An unambiguous unset, not a shape violation — let the wrapped
		// singleton decode produce the zero auth record, as it does for a
		// map-form instance record.
		return nil
	}
	switch section {
	case "anthropic":
		if authValue.Kind == yaml.MappingNode {
			if len(singletonKeys) == 0 {
				return nil
			}
			return fmt.Errorf(
				"llm.anthropic.auth holds a mapping alongside the singleton fields %s; the anthropic singleton record has no auth field — drop the auth key, or write the provider as llm.anthropic.<name>: instance records",
				quotedNameList(singletonKeys))
		}
		return errors.New(
			"llm.anthropic.auth holds a scalar or sequence; the anthropic singleton record has no auth field — drop the auth key, or write the provider as llm.anthropic.<name>: instance records")
	case "chatgpt":
		if authValue.Kind == yaml.MappingNode {
			return nil
		}
		return errors.New(
			"llm.chatgpt.auth holds a scalar or sequence; the auth record must be a mapping — the singleton auth record holds only \"mode\"")
	case "kimi":
		if authValue.Kind == yaml.MappingNode {
			return nil
		}
		return errors.New(
			"llm.kimi.auth holds a scalar or sequence; the auth record must be a mapping — the singleton auth record holds \"mode\" and \"region\"")
	}
	return nil
}

// ambiguousLegacyProviderError reports the load-stopping error for a
// provider section that carries singleton fields the singleton shape does
// not fully cover (an unknown top-level key or unknown keys inside the
// auth record), a merge key whose anchor cannot produce instance
// records (mergeProducesInstanceRecords), or singleton fields (or the
// auth record) standing alongside map-form instance records named like
// singleton fields: decoding such a section as the map form cannot work
// faithfully, and the YAML error that would surface instead names neither
// the section nor the offending key — before ADR-171 the non-strict decode
// silently ignored such fields, so a migrated config file is the likeliest
// source. nil when the section carries no singleton fields and every
// unknown key holds a mapping (a pure map-form section — the decode
// proceeds and validate() owns its errors; a mapping-only entry named like
// a singleton field is the documented degenerate instance); an unknown key
// holding a scalar or sequence is diagnosed regardless, since no legal
// map-form entry can hold a non-mapping value and the decode error would
// name neither the section nor the key. A section carrying singleton
// fields therefore never returns nil: a fully singleton-named mixed
// section load-stops naming both halves, and a non-scalar value under a
// known auth key load-stops naming the key.
func ambiguousLegacyProviderError(section string, node *yaml.Node) error {
	node = unwrapAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	var unknownTop, unknownAuth, strayScalar []string
	// singletonFields names the singleton-shaped halves in document order
	// (scalar/sequence fields, plus "auth" once its record carries a known
	// key); recordKeys names the singleton-keyed entries carrying map-form
	// instance records; nonScalarAuthKeys names the auth record's KNOWN
	// keys whose values are not scalars.
	var singletonFields, recordKeys, nonScalarAuthKeys []string
	var namedAuth bool
	hasSingleton := false
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], unwrapAliasNode(node.Content[i+1])
		switch {
		case keyNode.Value == "auth" && valueNode.Kind == yaml.MappingNode:
			for j := 0; j+1 < len(valueNode.Content); j += 2 {
				if !legacyProviderAuthKeys[valueNode.Content[j].Value] {
					unknownAuth = append(unknownAuth, valueNode.Content[j].Value)
					continue
				}
				if !namedAuth {
					// Name the auth record among the singleton fields at
					// its document position (its first known key claims it).
					singletonFields = append(singletonFields, "auth")
					namedAuth = true
				}
				hasSingleton = true
				if unwrapAliasNode(valueNode.Content[j+1]).Kind != yaml.ScalarNode {
					nonScalarAuthKeys = append(nonScalarAuthKeys, valueNode.Content[j].Value)
				}
			}
		case legacyProviderSectionKeys[keyNode.Value]:
			// A mapping value under a singleton key is a map-form instance
			// record (an instance literally named e.g. "api_key"), not a
			// singleton field.
			if valueNode.Kind != yaml.MappingNode {
				singletonFields = append(singletonFields, keyNode.Value)
				hasSingleton = true
			} else {
				recordKeys = append(recordKeys, keyNode.Value)
			}
		case keyNode.Value == "<<":
			// yaml.v3 resolves a section-level merge whose anchor holds
			// instance records into the section's map decode exactly like
			// its inlined twin, so that shape decodes and the loop moves on;
			// only an anchor that cannot produce instance records is
			// unrepresentable — its merged keys would land as scalar garbage
			// the decode rejects naming neither the section nor the key.
			if !mergeProducesInstanceRecords(valueNode) {
				return fmt.Errorf(
					"llm.%s carries a YAML merge key (<<) whose value is not a map of instance records — write the instances as llm.%s.<name>: records, one mapping per instance (a merge inside an instance record itself is fine)",
					section, section)
			}
		default:
			if valueNode.Kind != yaml.MappingNode {
				strayScalar = append(strayScalar, keyNode.Value)
			}
			unknownTop = append(unknownTop, keyNode.Value)
		}
	}
	if !hasSingleton {
		if len(strayScalar) == 0 {
			return nil
		}
		return fmt.Errorf(
			"llm.%s carries unknown %s %s whose values cannot be map-form instance records; write instances as llm.%s.<name>: records, one mapping per instance",
			section, keyWord(len(strayScalar)), quotedNameList(strayScalar), section)
	}
	if len(unknownTop) > 0 && len(unknownAuth) > 0 {
		// Both halves violated at once: name BOTH key sets in one error, so
		// the operator fixes the section in one pass instead of discovering
		// the auth-half violation only after the top-level one is repaired.
		return fmt.Errorf(
			"llm.%s carries unknown %s %s alongside singleton fields, and llm.%s.auth carries unknown %s %s; write instances as llm.%s.<name>: records, one mapping per instance; %s",
			section, keyWord(len(unknownTop)), quotedNameList(unknownTop),
			section, keyWord(len(unknownAuth)), quotedNameList(unknownAuth),
			section, singletonAuthFieldsNote(section))
	}
	if len(unknownTop) > 0 {
		return fmt.Errorf(
			"llm.%s carries unknown %s %s alongside singleton fields; write instances as llm.%s.<name>: records, one mapping per instance",
			section, keyWord(len(unknownTop)), quotedNameList(unknownTop), section)
	}
	if len(unknownAuth) > 0 {
		return fmt.Errorf(
			"llm.%s.auth carries unknown %s %s; %s",
			section, keyWord(len(unknownAuth)), quotedNameList(unknownAuth), singletonAuthFieldsNote(section))
	}
	// Every remaining key is singleton-named, yet the section failed
	// isLegacyProviderSection — the only remaining ways are singleton
	// fields (or the auth record) standing alongside map-form instance
	// records named like singleton fields, or a known auth key carrying a
	// non-scalar. The map decode cannot represent either faithfully: the
	// singleton half decodes into garbage instances whose inner keys the
	// non-strict decode silently drops (the auth record's mode vanishes,
	// the operator's subscription mode is lost), a scalar singleton field
	// fails its instance-record decode naming neither the section nor the
	// key, and a non-scalar auth value is silently dropped the same way.
	// Load-stop naming both halves instead.
	if len(recordKeys) > 0 {
		return fmt.Errorf(
			"llm.%s carries the singleton fields %s alongside map-form instance records named like singleton fields %s; a section is either the one singleton record or a map of instance records — write the instances as llm.%s.<name>: records, one mapping per instance",
			section, quotedNameList(singletonFields), quotedNameList(recordKeys), section)
	}
	return fmt.Errorf(
		"llm.%s.auth carries a mapping or sequence under %s; no legal shape carries records under the singleton auth keys — write the instances as llm.%s.<name>: records, one mapping per instance",
		section, quotedNameList(nonScalarAuthKeys), section)
}

// mergeProducesInstanceRecords reports whether the merge key's value node
// contributes only mappings whose own values are all mappings — the shape
// yaml.v3 resolves into the provider section's map decode as instance
// records. Accepted: a literal mapping, an alias to a mapping, and a
// literal sequence of such entries (yaml.v3's merge rules merge the
// entries one by one). Rejected: a scalar anchor, an alias to a sequence
// (yaml.v3's merge accepts an alias only to a mapping), a sequence with a
// non-mapping entry, and any accepted mapping carrying a scalar or
// sequence value — every rejected shape merges keys the instance-record
// decode refuses, so the caller load-stops with the diagnosis naming the
// section and the merge key instead.
func mergeProducesInstanceRecords(node *yaml.Node) bool {
	var mappings []*yaml.Node
	switch {
	case node == nil:
		return false
	case node.Kind == yaml.AliasNode:
		target := unwrapAliasNode(node)
		if target == nil || target.Kind != yaml.MappingNode {
			return false
		}
		mappings = []*yaml.Node{target}
	case node.Kind == yaml.SequenceNode:
		mappings = make([]*yaml.Node, 0, len(node.Content))
		for _, entry := range node.Content {
			entry = unwrapAliasNode(entry)
			if entry == nil || entry.Kind != yaml.MappingNode {
				return false
			}
			mappings = append(mappings, entry)
		}
	case node.Kind == yaml.MappingNode:
		mappings = []*yaml.Node{node}
	default:
		return false
	}
	for _, m := range mappings {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if unwrapAliasNode(m.Content[i+1]).Kind != yaml.MappingNode {
				return false
			}
		}
	}
	return true
}

// singletonAuthFieldsNote names the auth fields the section's singleton
// record actually supports: chatgpt carries "mode", kimi adds "region",
// and the anthropic singleton record has no auth field at all.
func singletonAuthFieldsNote(section string) string {
	switch section {
	case "anthropic":
		return "the anthropic singleton record has no auth field — subscription auth exists only for the chatgpt and kimi sections"
	case "chatgpt":
		return "the singleton auth record supports only \"mode\""
	default:
		return "the singleton auth record supports only \"mode\" and \"region\""
	}
}

// keyWord pluralizes the unknown-key count in the migration errors.
func keyWord(n int) string {
	if n == 1 {
		return "key"
	}
	return "keys"
}

// quotedNameList renders the quoted, comma-separated key list the migration
// errors name.
func quotedNameList(keys []string) string {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = fmt.Sprintf("%q", key)
	}
	return strings.Join(quoted, ", ")
}

// migrateLegacyProviders reconciles a loaded config with the multi-instance
// provider schema, reporting one load warning per action (fail-soft:
// nothing here fails the load). Purely in-memory; must run after
// ApplyDefaults and before validate, so a default_model left dangling by
// the shadowing cannot fail the load — except the no-enabled-models
// corner, where the pin is cleared and validate refuses with the generic
// "not set" refusal while the dedicated diagnostic names the cause (the
// re-point block below). See the file comment for the shape of the
// migration.
//
// The legacy singletons were already rewritten at decode; only their
// warnings remain. A rewritten singleton that carries no credential, no
// enabled models and no subscription oauth mode is the pre-ADR-171 default
// record the operator never filled in: its same-named typed instance is
// dropped instead of materialized — the user creates the provider
// themselves once it is needed — silently when the record was pristine,
// with a knob warning otherwise (keepOrDropLegacySingleton). The drop
// precedes everything below: it un-shadows a compatible entry named like
// the dropped family, and the pin reconciliation sees the post-drop state.
// A compatible entry (openai_compatible /
// anthropic_compatible) whose name a typed instance now owns is shadowed:
// it stays in the YAML but is hidden from every provider enumeration — the
// typed instance wins the name. Pins are reconciled against the shadowing
// only: a default_model that no longer resolves because its provider part
// was shadowed falls back to the first provider with an enabled model
// (allProviderEntries order, deterministic), while a service_models pin
// naming the shadowed provider is kept with a warning — the name still
// exists, so the pin may still resolve against the typed instance.
func migrateLegacyProviders(cfg *Config) []string {
	var warnings []string

	// The singleton rewrites (the markers exist only when this load decoded
	// legacy sections; cleared so they can never leak into a save).
	migrated := cfg.LLM.legacyProviderSections
	cfg.LLM.legacyProviderSections = nil

	// The unconfigured-singleton rule, per rewritten section (canonical
	// order): a record with no credential, no enabled models and no
	// subscription oauth mode is the pre-ADR-171 default the operator never
	// filled in — no typed instance is materialized for it, the user
	// creates the provider themselves once it is needed. A pristine drop is
	// silent; non-default knobs warn (nothing the operator wrote disappears
	// unnoticed). The drop MUST run before the shadowing and pin
	// reconciliation below: it un-shadows a compatible entry named like the
	// dropped family and gives the default_model re-point the post-drop
	// state.
	for _, section := range legacyProviderSectionOrder {
		if !slices.Contains(migrated, section) {
			continue
		}
		var kept bool
		var knobs string
		switch section {
		case "anthropic":
			kept, knobs = keepOrDropLegacySingleton(cfg.LLM.Anthropic, section,
				func(c AnthropicConfig) bool { return c.APIKey != "" || len(c.Models) > 0 },
				func(c AnthropicConfig) string {
					return legacyKnobSummary(c.OutputTokenReserve, c.AutoRetrySeconds, "")
				})
		case "chatgpt":
			kept, knobs = keepOrDropLegacySingleton(cfg.LLM.ChatGPT, section,
				func(c ChatGPTConfig) bool {
					return c.APIKey != "" || len(c.Models) > 0 || c.Auth.Mode == ChatGPTAuthModeOAuth
				},
				func(c ChatGPTConfig) string {
					return legacyKnobSummary(c.OutputTokenReserve, c.AutoRetrySeconds, "")
				})
		case "kimi":
			kept, knobs = keepOrDropLegacySingleton(cfg.LLM.Kimi, section,
				func(c KimiConfig) bool {
					return c.APIKey != "" || len(c.Models) > 0 || c.Auth.Mode == KimiAuthModeOAuth
				},
				func(c KimiConfig) string {
					return legacyKnobSummary(c.OutputTokenReserve, c.AutoRetrySeconds, c.Auth.Region)
				})
		}
		if kept {
			warnings = append(warnings, fmt.Sprintf(
				"llm.%s was written in the retired singleton shape; it is migrated to the same-named typed instance %q and the next save persists the multi-instance form",
				section, section))
			continue
		}
		if knobs != "" {
			warnings = append(warnings, fmt.Sprintf(
				"llm.%s was written in the retired singleton shape but carries no credential or models, so the same-named typed instance is not materialized; its non-default knobs (%s) are dropped — set them again on the instance once the provider is configured",
				section, knobs))
		}
	}

	// The typed-beats-compatible rule: report every shadowed compatible
	// entry, sorted by name so the warnings are deterministic.
	shadowed := cfg.LLM.shadowedCompatibleNames()
	warnings = append(warnings, ProviderShadowingWarnings(&cfg.LLM)...)

	// A default_model pin whose provider part was shadowed re-points only
	// when it no longer resolves against the typed instance that took the
	// name; every other pin is untouched (validate() reports pre-existing
	// dangles as before).
	if cfg.LLM.DefaultModel != "" {
		if provider, _, ok := llm.ParseCompositeModelID(cfg.LLM.DefaultModel); ok && shadowed[provider] {
			if _, _, err := cfg.LLM.ResolveDefaultModelProvider(); err != nil {
				previous := cfg.LLM.DefaultModel
				cfg.LLM.DefaultModel = cfg.LLM.firstEnabledCompositeModel()
				if cfg.LLM.DefaultModel != "" {
					warnings = append(warnings, fmt.Sprintf(
						"llm.default_model %q pointed at the compatible provider %q shadowed by the typed instance of the same name and was re-pointed to %q",
						previous, provider, cfg.LLM.DefaultModel))
				} else {
					// No provider exposes an enabled model, so the pin cannot
					// be re-pointed: it is cleared, and validate refuses the
					// load with the generic "not set" refusal — this dedicated
					// diagnostic is what names the cause (the shadowing) and
					// the remedy (rename one side to un-shadow the record's
					// models, then pin again).
					warnings = append(warnings, fmt.Sprintf(
						"llm.default_model %q pointed at the compatible provider %q shadowed by the typed instance of the same name; no provider exposes an enabled model, so the pin was cleared and the load will refuse it — rename the typed instance or the shadowed compatible record so the record's models resolve, then set llm.default_model",
						previous, provider))
				}
			}
		}
	}

	// A default_model pin naming a shadowed provider but still resolving —
	// against the typed instance that took the name — is kept with the same
	// attention-needed advisory the service-models pins get: the pin was
	// silently re-aimed at a different backend, so only the operator's
	// attention is needed, not a rewrite.
	warnings = append(warnings, DefaultModelShadowPinWarnings(&cfg.LLM)...)

	// service_models pins naming a shadowed provider are kept with a
	// warning: the provider name still resolves — to the typed instance —
	// so only the operator's attention is needed, not a rewrite.
	warnings = append(warnings, serviceModelsShadowPinWarnings(shadowed, cfg.LLM.ServiceModels)...)

	return warnings
}

// keepOrDropLegacySingleton applies the unconfigured-singleton rule to one
// rewritten section's own-named instance. Configured — a credential, an
// enabled model, or (chatgpt / kimi) a subscription oauth mode — keeps the
// instance; the caller emits the ordinary migration warning. Unconfigured
// is the pre-ADR-171 default record the operator never filled in: the
// instance is deleted from the section map (in memory only — the first
// save persists the map shape without it), and the caller warns only when
// knobSummary names a non-default knob (D6: a pristine drop is silent). A
// section marker whose instance is absent cannot arise via the load
// pipeline (the decode always materializes the one-entry map); if a future
// caller ever reaches that branch, it reports nothing — a record that does
// not exist has nothing to migrate, and a migration warning naming an
// unmaterialized instance would lie.
func keepOrDropLegacySingleton[V any](section map[string]V, name string, configured func(V) bool, knobSummary func(V) string) (kept bool, knobs string) {
	inst, ok := section[name]
	if !ok {
		return false, ""
	}
	if configured(inst) {
		return true, ""
	}
	delete(section, name)
	return false, knobSummary(inst)
}

// legacyKnobSummary renders the non-default singleton knobs the drop
// warning must name, in a fixed order: "output_token_reserve=4096,
// auto_retry_seconds=30", plus "region=mainland_cn" for a kimi record
// whose region is neither empty nor the global default. Empty when the
// record was pristine.
func legacyKnobSummary(outputTokenReserve, autoRetrySeconds int, kimiRegion string) string {
	var knobs []string
	if outputTokenReserve != 0 {
		knobs = append(knobs, fmt.Sprintf("output_token_reserve=%d", outputTokenReserve))
	}
	if autoRetrySeconds != 0 {
		knobs = append(knobs, fmt.Sprintf("auto_retry_seconds=%d", autoRetrySeconds))
	}
	if kimiRegion != "" && kimiRegion != KimiRegionGlobal {
		knobs = append(knobs, "region="+kimiRegion)
	}
	return strings.Join(knobs, ", ")
}

// ProviderShadowingWarnings returns one warning per compatible-provider
// RECORD (openai_compatible / anthropic_compatible) shadowed by a typed
// instance of the same name — the typed-beats-compatible rule's
// operator-facing surface. Deterministic: openai_compatible records first,
// then anthropic_compatible, names sorted within each. A name carried by
// BOTH compatible sections is two shadowed records (both leave the
// enumeration; the name-uniqueness gate skips shadowed names, so the config
// stays valid) and warns twice — every hidden record names itself, none
// disappears silently behind a differently-labeled sibling's warning. The
// shared source for the load-time migration report and the live settings
// save (both surface through the UI's configLoadErrors channel): the
// shadowed record stays in the YAML but leaves every provider enumeration
// until removed or renamed.
func ProviderShadowingWarnings(c *LLMConfig) []string {
	shadowed := c.shadowedCompatibleNames()
	if len(shadowed) == 0 {
		return nil
	}
	warnings := make([]string, 0, len(shadowed))
	for _, section := range []string{"openai_compatible", "anthropic_compatible"} {
		names := sortedMapKeys(c.OpenAICompatible)
		if section == "anthropic_compatible" {
			names = sortedMapKeys(c.AnthropicCompatible)
		}
		for _, name := range names {
			if !shadowed[name] {
				continue
			}
			warnings = append(warnings, fmt.Sprintf(
				"llm.%s.%s is shadowed by the typed instance of the same name and is hidden from the provider list; the record stays in the file until removed or renamed",
				section, name))
		}
	}
	return warnings
}

// ShadowedCompatibleNames returns the compatible-provider names a typed
// instance takes precedence over (the exported view of
// shadowedCompatibleNames for callers outside the config package). The save
// boundary uses it to keep its per-entry validation in lockstep with the
// load gate: a shadowed record is inert — hidden from every enumeration,
// the settings draft included — so an out-of-range value on a carried record
// must not block saves naming a record the operator cannot see, edit or
// delete in the UI; it is validated again once the record becomes visible.
// Removing or renaming the shadowing typed instance therefore restores the
// record — unless the restored record fails the save gates (an invalid
// hand-edited value, or a same-named record in the other compatible
// section): the removal save is rejected and the operator fixes
// config.yaml by hand.
func (c *LLMConfig) ShadowedCompatibleNames() map[string]bool {
	if c == nil {
		return nil
	}
	return c.shadowedCompatibleNames()
}

// serviceModelsShadowPinWarnings is the shared service-models advisory loop:
// one warning per pin whose composite provider names a compatible record
// shadowed by the typed instance of the same name (the pin still resolves —
// to the typed instance — so only the operator's attention is needed, not a
// rewrite). The load pipeline and the runtime rebuild (via
// ServiceModelsShadowPinWarnings) share this one body, so the warning text
// and the deterministic order can never drift.
func serviceModelsShadowPinWarnings(shadowed map[string]bool, serviceModels map[string]string) []string {
	var warnings []string
	for _, key := range sortedServiceModelKeys(serviceModels) {
		value := serviceModels[key]
		provider, _, ok := llm.ParseCompositeModelID(value)
		if !ok || !shadowed[provider] {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"llm.service_models.%s kept: %q targets the compatible provider shadowed by the typed instance of the same name — verify the pin still resolves",
			key, value))
	}
	return warnings
}

// ServiceModelsShadowPinWarnings recomputes the load pipeline's
// service-models advisory from a live config: a pin naming a compatible
// provider shadowed by the typed instance of the same name is KEPT (the
// provider name still resolves, to the typed instance) with a warning —
// a condition a settings save does not heal (CarryShadowedCompatible rides
// the shadowed record through and CleanServiceModels drops only
// format-invalid pins), so the runtime rebuilds
// (FrontendAPI.rebuildLoadWarningsLocked) recompute it into the same
// configLoadErrors channel; dropping it there would hide the advisory until
// the next restart. Pure: reads c, mutates nothing.
func ServiceModelsShadowPinWarnings(c *LLMConfig) []string {
	if c == nil {
		return nil
	}
	return serviceModelsShadowPinWarnings(c.shadowedCompatibleNames(), c.ServiceModels)
}

// DefaultModelShadowPinWarnings recomputes the load pipeline's default_model
// advisory from a live config: a pin whose composite provider names a
// compatible record shadowed by the typed instance of the same name is KEPT
// when it still resolves — against the typed instance — with a warning, the
// same attention-needed contract as the service-models pins: the shadowing
// silently re-aimed the pin at a different backend, and the condition is one
// a settings save does not heal (CarryShadowedCompatible rides the shadowed
// record through; the pin itself survives every save), so the runtime
// rebuilds (FrontendAPI.rebuildLoadWarningsLocked) recompute it into the
// same configLoadErrors channel — dropping it there would hide the advisory
// until the next restart. The no-longer-resolving variant is the load
// pipeline's re-point, which warns separately; a live config never carries
// that state, so the recompute reports nothing for it. The load pipeline and
// this recompute share the one body, so the warning text can never drift.
// Pure: reads c, mutates nothing.
func DefaultModelShadowPinWarnings(c *LLMConfig) []string {
	if c == nil || c.DefaultModel == "" {
		return nil
	}
	provider, _, ok := llm.ParseCompositeModelID(c.DefaultModel)
	if !ok || !c.shadowedCompatibleNames()[provider] {
		return nil
	}
	if _, _, err := c.ResolveDefaultModelProvider(); err != nil {
		return nil
	}
	return []string{fmt.Sprintf(
		"llm.default_model kept: %q targets the compatible provider shadowed by the typed instance of the same name — verify the pin still targets the intended provider",
		c.DefaultModel)}
}

// CarryShadowedCompatible copies into c every compatible record of prev that
// prev's typed instances shadowed and c itself does not carry. A shadowed
// record is hidden from every provider enumeration — the settings draft
// included — so a full-replacement save (UpdateLLMConfig's five section
// maps) cannot name it: dropping it would silently delete operator data the
// shadowing contract keeps byte-for-byte until the typed instance is removed
// or renamed (ADR-171). The copy is the exact persisted record; an entry the
// request DOES name under the same key is addressed normally and replaces it.
func (c *LLMConfig) CarryShadowedCompatible(prev *LLMConfig) {
	if c == nil || prev == nil {
		return
	}
	shadowed := prev.shadowedCompatibleNames()
	if len(shadowed) == 0 {
		return
	}
	carryShadowedCompatible(shadowed, prev.OpenAICompatible, c.OpenAICompatible)
	carryShadowedCompatible(shadowed, prev.AnthropicCompatible, c.AnthropicCompatible)
}

// carryShadowedCompatible copies the shadowed prev entries cur lacks; a nil
// cur carries nothing (no section to hold the records).
func carryShadowedCompatible[V any](shadowed map[string]bool, prev, cur map[string]V) {
	if cur == nil {
		return
	}
	for name, cfg := range prev {
		if !shadowed[name] {
			continue
		}
		if _, ok := cur[name]; ok {
			continue
		}
		cur[name] = cfg
	}
}
