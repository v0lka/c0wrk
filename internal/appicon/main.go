// Command appicon stages the native Wails icon. See specs/architecture/layers.md.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/safeio"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: appicon <os/arch>")
		os.Exit(2)
	}
	// Wails executes hooks in build/bin, before generating application assets.
	target, _, _ := strings.Cut(os.Args[1], "/")
	if err := stage("..", target, os.Getenv("BUILDDATE"), time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "staging application icon:", err)
		os.Exit(1)
	}
}

func iconName(target, stamp string, now time.Time) (string, error) {
	if stamp != "" {
		layout := time.RFC3339
		if len(stamp) == len(time.DateOnly) {
			layout = time.DateOnly
		}
		parsed, err := time.Parse(layout, stamp)
		if err != nil {
			return "", fmt.Errorf("invalid BUILDDATE: %w", err)
		}
		now = parsed
	}
	_, month, day := now.UTC().Date()
	christmas := month == time.December && day >= 25 || month == time.January && day <= 13
	switch {
	case christmas && target == "darwin":
		return "appicon-christmas-macos.png", nil
	case christmas:
		return "appicon-christmas.png", nil
	case target == "darwin":
		return "appicon-macos.png", nil
	default:
		return "appicon-default.png", nil
	}
}

func stage(dir, target, stamp string, now time.Time) error {
	name, err := iconName(target, stamp, now)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if target == "windows" {
		// Wails skips ICO generation whenever a previous build left one behind.
		if err := os.Remove(filepath.Join(dir, "windows", "icon.ico")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if target == "linux" {
		// The GTK icon has to be in the desktop package for go:embed.
		path := filepath.Join(dir, "..", "desktop", "icon", "appicon-build.png")
		if err := safeio.WriteFileAtomic(path, data, 0o644); err != nil {
			return err
		}
	}
	return safeio.WriteFileAtomic(filepath.Join(dir, "appicon.png"), data, 0o644)
}
