package providerauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/v0lka/c0wrk/backend/config"
)

type regionRejection struct {
	Region string `json:"region"`
}

// regionRejectionPath returns the marker file for one kimi instance: the
// pre-instances shared path when instance is empty (legacy profiles),
// otherwise the instance-scoped path. The instance segment feeds a
// filename, so it must satisfy the provider-instance name contract — an
// invalid name fails closed instead of writing outside agentDir.
func regionRejectionPath(agentDir, instance string) (string, error) {
	if agentDir == "" {
		return "", errors.New("providerauth: AgentDir is required for region rejection")
	}
	if instance == "" {
		return config.KimiAuthRegionRejectionPath(agentDir), nil
	}
	if !config.ValidProviderInstanceName(instance) {
		return "", fmt.Errorf("providerauth: region rejection instance name %q is invalid", instance)
	}
	return config.KimiAuthRegionInstanceRejectionPath(agentDir, instance), nil
}

func writeRegionRejection(agentDir, instance, region string) error {
	path, err := regionRejectionPath(agentDir, instance)
	if err != nil {
		return err
	}
	data, err := json.Marshal(regionRejection{Region: region})
	if err != nil {
		return fmt.Errorf("providerauth: encoding region rejection: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("providerauth: persisting region rejection: %w", err)
	}
	return nil
}

// errRegionRejectionCorrupt marks a region-rejection marker that exists but
// cannot be used: truncated, non-JSON, or carrying no region. The marker is
// advisory (it only forces a re-auth on the next region mismatch) and is
// written non-atomically with os.WriteFile during restore, so a crash
// mid-write leaves exactly such a file on disk. Per the load doctrine an
// UNUSABLE record degrades recoverably instead of failing construction —
// the manager's load() treats this error class as a fail-closed rejection
// (sign out + clear the credential), never as a construction failure.
var errRegionRejectionCorrupt = errors.New("providerauth: region rejection marker is corrupt")

func readRegionRejection(agentDir, instance string) (region string, rejected bool, err error) {
	path, err := regionRejectionPath(agentDir, instance)
	if err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("providerauth: reading region rejection: %w", err)
	}
	var rejection regionRejection
	if err := json.Unmarshal(data, &rejection); err != nil {
		// Single-line detail (%s of the text, not a wrapped chain): the
		// message lands verbatim in the loadWarning UI surface, where a
		// two-line errors.Join text would render split.
		return "", false, fmt.Errorf("%w: decoding region rejection failed (%s)", errRegionRejectionCorrupt, err.Error())
	}
	if rejection.Region == "" {
		return "", false, fmt.Errorf("%w: the marker carries no region", errRegionRejectionCorrupt)
	}
	return rejection.Region, true, nil
}

func clearRegionRejection(agentDir, instance string) error {
	path, err := regionRejectionPath(agentDir, instance)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("providerauth: clearing region rejection: %w", err)
	}
	return nil
}
