package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildDate(t *testing.T) {
	now := time.Date(2028, time.January, 14, 2, 0, 0, 0, time.FixedZone("UTC+3", 3*3600))
	for _, tc := range []struct {
		stamp string
		want  string
	}{
		{"2024-12-24T23:59:59Z", "appicon-default.png"},
		{"2024-12-25T00:00:00Z", "appicon-christmas.png"},
		{"2024-12-31", "appicon-christmas.png"},
		{"2025-01-01", "appicon-christmas.png"},
		{"2025-01-13T23:59:59.999Z", "appicon-christmas.png"},
		{"2025-01-14T00:00:00Z", "appicon-default.png"},
		{"2032-02-29", "appicon-default.png"},
		{"2032-12-25T02:00:00+03:00", "appicon-default.png"},
		{"2033-01-14T02:00:00+03:00", "appicon-christmas.png"},
		{"", "appicon-christmas.png"},
	} {
		got, err := iconName("linux", tc.stamp, now)
		if err != nil || got != tc.want {
			t.Errorf("BUILDDATE=%q: got %q, %v, want %q", tc.stamp, got, err, tc.want)
		}
	}
	if _, err := iconName("linux", "2024-12-32", now); err == nil {
		t.Fatal("invalid override silently fell back to the wall clock")
	}
}

func TestStageAcrossSeasons(t *testing.T) {
	for _, platform := range []string{"windows", "darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "build")
			windows := filepath.Join(dir, "windows")
			icons := filepath.Join(root, "desktop", "icon")
			for _, path := range []string{windows, icons} {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			regular, holiday := "appicon-default.png", "appicon-christmas.png"
			if platform == "darwin" {
				regular, holiday = "appicon-macos.png", "appicon-christmas-macos.png"
			}
			for _, name := range []string{regular, holiday} {
				data := read(t, filepath.Join("..", "..", "build", name))
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, tc := range []struct{ stamp, want string }{
				{"2029-12-24", regular}, {"2029-12-25", holiday},
				{"2030-01-13", holiday}, {"2030-01-14", regular},
			} {
				ico := filepath.Join(windows, "icon.ico")
				if err := os.WriteFile(ico, []byte("previous build"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := stage(dir, platform, tc.stamp, time.Time{}); err != nil {
					t.Fatal(err)
				}
				want := read(t, filepath.Join("..", "..", "build", tc.want))
				if !bytes.Equal(read(t, filepath.Join(dir, "appicon.png")), want) {
					t.Errorf("%s: wrong Wails icon, want %s", tc.stamp, tc.want)
				}
				if platform == "linux" && !bytes.Equal(read(t, filepath.Join(icons, "appicon-build.png")), want) {
					t.Errorf("%s: GTK icon differs from %s", tc.stamp, tc.want)
				}
				if _, err := os.Stat(ico); platform == "windows" && !errors.Is(err, os.ErrNotExist) ||
					platform != "windows" && err != nil {
					t.Errorf("%s: unexpected Windows icon cache state: %v", tc.stamp, err)
				}
			}
		})
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
