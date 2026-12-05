package sdd

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Signature declares independent workspace-format evidence; see specs/domains/sdd-dsl.md.
type Signature struct {
	AllOf []string `yaml:"all_of,omitempty"`
	AnyOf []string `yaml:"any_of,omitempty"`
}

func (s *Signature) validate(fail func(string, string, ...any)) {
	if s == nil {
		return
	}
	if s.empty() {
		fail("detect.signature", "at least one all_of or any_of artifact is required")
	}
	for _, group := range []struct {
		name     string
		patterns []string
	}{
		{"all_of", s.AllOf},
		{"any_of", s.AnyOf},
	} {
		for i, pattern := range group.patterns {
			if !validSignaturePattern(pattern) {
				fail(fmt.Sprintf("detect.signature.%s[%d]", group.name, i),
					"must be a clean workspace-relative file path with at most one '*' directory segment, got %q", pattern)
			}
		}
	}
}

func (s *Signature) empty() bool {
	return len(s.AllOf) == 0 && len(s.AnyOf) == 0
}

func validSignaturePattern(pattern string) bool {
	if !cleanRelative(pattern) || strings.ContainsAny(pattern, `<>:"|?[]`) || strings.ContainsFunc(pattern, unicode.IsControl) {
		return false
	}
	wildcard := false
	segments := strings.Split(pattern, "/")
	for i, segment := range segments {
		switch {
		case segment == "*" && !wildcard && i < len(segments)-1:
			wildcard = true
		case strings.Contains(segment, "*") || strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " "):
			return false
		}
	}
	return true
}

// ProbeSignatures returns the IDs whose declared artifact groups match workspace.
// An omitted signature, inaccessible workspace or artifact, or incomplete group never confirms a format.
func ProbeSignatures(workspace string, catalog []Definition) map[string]bool {
	matches := make(map[string]bool)
	if workspace == "" || !slices.ContainsFunc(catalog, func(def Definition) bool {
		return def.Detect.Signature != nil
	}) {
		return matches
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return matches
	}
	defer func() { _ = root.Close() }()

	for _, def := range catalog {
		if s := def.Detect.Signature; s != nil && s.matches(func(pattern string) bool {
			return signatureArtifactPresent(root, def.Roots, pattern)
		}) {
			matches[def.ID] = true
		}
	}
	return matches
}

func (s *Signature) matches(present func(string) bool) bool {
	if s.empty() {
		return false
	}
	for _, pattern := range s.AllOf {
		if !validSignaturePattern(pattern) || !present(pattern) {
			return false
		}
	}
	alternativeMatched := len(s.AnyOf) == 0
	for _, pattern := range s.AnyOf {
		if !validSignaturePattern(pattern) {
			return false
		}
		alternativeMatched = alternativeMatched || present(pattern)
	}
	return alternativeMatched
}

const signatureScanLimit = 8192

func signatureArtifactPresent(root *os.Root, roots []Root, pattern string) bool {
	prefix, suffix, wildcard := strings.Cut(pattern, "*/")
	if !wildcard {
		return signatureFileExists(root, roots, pattern)
	}
	parent := strings.TrimSuffix(prefix, "/")
	if parent == "" {
		parent = "."
	}
	// OpenRoot only opens directories, so a special file cannot block enumeration.
	dirRoot, err := root.OpenRoot(filepath.FromSlash(parent))
	if err != nil {
		return false
	}
	defer func() { _ = dirRoot.Close() }()
	dir, err := dirRoot.Open(".")
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()

	for remaining := signatureScanLimit; remaining > 0; {
		names, err := dir.Readdirnames(min(remaining, 128))
		for _, name := range names {
			if signatureFileExists(root, roots, path.Join(parent, name, suffix)) {
				return true
			}
		}
		if err != nil || len(names) == 0 {
			return false
		}
		remaining -= len(names)
	}
	return false
}

func signatureFileExists(root *os.Root, roots []Root, name string) bool {
	info, err := root.Stat(filepath.FromSlash(name))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	// Match the parser's WalkDir policy below a declared root, without
	// imposing the tree layout on auxiliary markers outside its roots.
	for _, treeRoot := range roots {
		if treeRoot.Path != "." && !strings.HasPrefix(name, treeRoot.Path+"/") {
			continue
		}
		for dir := path.Dir(name); dir != treeRoot.Path; dir = path.Dir(dir) {
			if prunedDirNames[path.Base(dir)] {
				return false
			}
			info, err := root.Lstat(filepath.FromSlash(dir))
			if err != nil || !info.IsDir() {
				return false
			}
		}
		break
	}
	return true
}
