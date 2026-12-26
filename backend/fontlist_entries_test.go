package backend

import (
	"reflect"
	"testing"
)

func TestFontFamiliesFromEntries(t *testing.T) {
	tests := []struct {
		name      string
		entries   []fontEntry
		monospace bool
		want      []string
	}{
		{
			name: "full listing keeps every named family",
			entries: []fontEntry{
				{name: "Helvetica"},
				{name: "Menlo", fixedPitch: true},
				{name: "Geneva"},
			},
			want: []string{"Geneva", "Helvetica", "Menlo"},
		},
		{
			name: "monospace keeps only the fixed-pitch entries",
			entries: []fontEntry{
				{name: "Helvetica"},
				{name: "Menlo", fixedPitch: true},
				{name: "Geneva"},
				{name: "Courier", fixedPitch: true},
			},
			monospace: true,
			want:      []string{"Courier", "Menlo"},
		},
		{
			name: "repeated family names (one record per face) collapse",
			entries: []fontEntry{
				{name: "Menlo", fixedPitch: true},
				{name: "Menlo", fixedPitch: true},
				{name: "Menlo", fixedPitch: true},
			},
			monospace: true,
			want:      []string{"Menlo"},
		},
		{
			name: "case-insensitive duplicate keeps the first spelling",
			entries: []fontEntry{
				{name: "MENLO", fixedPitch: true},
				{name: "Menlo", fixedPitch: true},
			},
			monospace: true,
			want:      []string{"MENLO"},
		},
		{
			name: "a family with any fixed-pitch face stays in the mono list",
			// A platform may report one family through faces with mixed
			// pitch flags; the family survives the narrowing when at least
			// one face is fixed-pitch and stays in the full listing too —
			// the mono-subset invariant.
			entries: []fontEntry{
				{name: "Family", fixedPitch: false},
				{name: "Family", fixedPitch: true},
			},
			monospace: true,
			want:      []string{"Family"},
		},
		{
			name:    "empty entries yield an empty non-nil slice",
			entries: nil,
			want:    []string{},
		},
		{
			name: "all-proportional entries with monospace=true yield empty",
			entries: []fontEntry{
				{name: "Helvetica"},
				{name: "Geneva"},
			},
			monospace: true,
			want:      []string{},
		},
		{
			name: "sorted case-insensitively, not by ASCII case",
			entries: []fontEntry{
				{name: "Banana"},
				{name: "apple"},
			},
			want: []string{"apple", "Banana"},
		},
		{
			name: "whitespace-only names are dropped",
			entries: []fontEntry{
				{name: "  "},
				{name: "Menlo", fixedPitch: true},
			},
			monospace: true,
			want:      []string{"Menlo"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fontFamiliesFromEntries(tt.entries, tt.monospace)
			if got == nil {
				t.Fatal("fontFamiliesFromEntries() = nil, want a non-nil slice (wire shape must serialize as [])")
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fontFamiliesFromEntries(%+v, %v) = %q, want %q", tt.entries, tt.monospace, got, tt.want)
			}
		})
	}
}

// TestFontFamiliesFromEntries_MonoSubsetOfFull pins the picker's core
// invariant without a live OS: whatever the platform's fixed-pitch verdicts,
// the narrowed listing is always a subset of the full listing.
func TestFontFamiliesFromEntries_MonoSubsetOfFull(t *testing.T) {
	entries := []fontEntry{
		{name: "Helvetica"},
		{name: "Menlo", fixedPitch: true},
		{name: "Geneva"},
		{name: "Courier", fixedPitch: true},
		{name: "Mixed", fixedPitch: true},
		{name: "Mixed", fixedPitch: false},
	}
	full := fontFamiliesFromEntries(entries, false)
	mono := fontFamiliesFromEntries(entries, true)
	fullSet := make(map[string]struct{}, len(full))
	for _, name := range full {
		fullSet[name] = struct{}{}
	}
	for _, name := range mono {
		if _, ok := fullSet[name]; !ok {
			t.Errorf("monospace listing contains %q, which the full listing lacks", name)
		}
	}
}
