package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestSkillsResourceRootsAllowed pins the gate's polarity vocabulary: absent
// (nil) is the TRUE default; an explicit false is honored. This is the
// polarity the ApplyDefaults seeding and the session-manager wiring both
// rely on (mirrors TestMRTREnabledDefault).
func TestSkillsResourceRootsAllowed(t *testing.T) {
	var absent SkillsConfig
	if !absent.ResourceRootsAllowed() {
		t.Error("ResourceRootsAllowed(absent) = false, want true (the default posture is ON)")
	}
	trueV := true
	on := SkillsConfig{AllowResourceRoots: &trueV}
	if !on.ResourceRootsAllowed() {
		t.Error("ResourceRootsAllowed(explicit true) = false, want true")
	}
	falseV := false
	off := SkillsConfig{AllowResourceRoots: &falseV}
	if off.ResourceRootsAllowed() {
		t.Error("ResourceRootsAllowed(explicit false) = true, want false")
	}
}

// TestApplyDefaults_SeedsSkillResourceRoots pins the defaults materialization:
// a pristine config gains the explicit switch (a saved config carries the
// flip surface), while an explicit false survives verbatim. Mirrors the
// mcp.mrtr seeding contract (TestApplyDefaults_SeedsMRTRSwitch).
func TestApplyDefaults_SeedsSkillResourceRoots(t *testing.T) {
	cfg := &Config{}
	ApplyDefaults(cfg)
	if cfg.Skills.AllowResourceRoots == nil {
		t.Fatal("ApplyDefaults left skills.allow_resource_roots nil; want the seeded true switch")
	}
	if !*cfg.Skills.AllowResourceRoots {
		t.Error("after ApplyDefaults, skills.allow_resource_roots = false, want true (the default posture)")
	}
	if !cfg.Skills.ResourceRootsAllowed() {
		t.Error("after ApplyDefaults, ResourceRootsAllowed() = false, want true")
	}

	// An explicit false survives ApplyDefaults.
	falseV := false
	cfg = &Config{}
	cfg.Skills.AllowResourceRoots = &falseV
	ApplyDefaults(cfg)
	if cfg.Skills.AllowResourceRoots == nil || *cfg.Skills.AllowResourceRoots {
		t.Error("ApplyDefaults overrode an explicit skills.allow_resource_roots=false; want the operator's opt-out preserved")
	}
}

// TestSkillsConfigYAMLRoundTrip pins the persisted vocabulary: the switch
// marshals as allow_resource_roots and parses back with its polarity — a
// tag typo would silently drop the operator's opt-out.
func TestSkillsConfigYAMLRoundTrip(t *testing.T) {
	falseV := false
	out, err := yaml.Marshal(SkillsConfig{AllowResourceRoots: &falseV})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), "allow_resource_roots: false") {
		t.Errorf("marshaled skills section = %q, want it to contain %q", out, "allow_resource_roots: false")
	}

	var parsed SkillsConfig
	if err := yaml.Unmarshal([]byte("allow_resource_roots: false\n"), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.ResourceRootsAllowed() {
		t.Error("parsed allow_resource_roots=false resolved to true, want false")
	}
}
