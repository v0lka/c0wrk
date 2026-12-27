//go:build darwin

package embedding

import "golang.org/x/sys/unix"

// The darwin build wires the informational CoreML device name to the sysctl
// model identifier. The override is package-init-only: the untagged seam var
// (coremlDeviceName) is read by listCoreMLGPUDevices on every OS, so this
// assignment is the darwin-only piece of an otherwise platform-neutral
// source.
func init() {
	coremlDeviceName = func() string {
		// Best-effort informational name: the Mac model identifier
		// ("Mac16,7"). An unreadable sysctl degrades to the empty string,
		// which the caller renders as the static fallback name — the picker
		// entry stays present either way.
		model, err := unix.Sysctl("hw.model")
		if err != nil {
			return ""
		}
		return model
	}
}
