//go:build !darwin

package desktop

import "log/slog"

func reportNativeCrash(*slog.Logger, string) {}
