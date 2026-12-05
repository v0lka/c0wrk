package backend

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
)

// sddWorkspace resolves the explicitly supplied session without restoring it.
// See specs/domains/specs.md.
func (f *FrontendAPI) sddWorkspace(p *project.ProjectInfo, sessionID string) (string, error) {
	checkout := sddCheckout(p)
	if sessionID == "" {
		return checkout, nil
	}
	if strings.TrimSpace(sessionID) == "" {
		return "", errors.New("invalid Specs session ID")
	}
	if f.store == nil {
		return "", errors.New("session subsystem not initialized")
	}
	ctx, cancel := f.storeOpCtx()
	defer cancel()
	info, err := f.store.LoadSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("failed to load Specs session: %w", err)
	}
	if info == nil || info.ProjectID != p.ID || info.Archived {
		return "", errors.New("session is missing, archived, or does not belong to the Specs project")
	}
	binding, err := session.NormalizeWorkspaceBinding(p.ID, checkout, info.WorkspaceBinding)
	if err != nil {
		return "", fmt.Errorf("invalid Specs session workspace: %w", err)
	}
	return binding.WorkspacePath, nil
}

// sddCheckout returns the project checkout path — the root the checkout-local
// operator DSL file is read from. It deliberately does NOT follow the session:
// the file is repository data, not agent output. "" for nil, No Project, or a
// workspace-less project.
func sddCheckout(p *project.ProjectInfo) string {
	if p == nil || p.IsNoProject {
		return ""
	}
	return p.WorkspacePath
}

// sddRootPath returns the absolute path of one declared framework root inside
// workspace. The declared path is workspace-relative and slash separated.
func sddRootPath(workspace, declared string) string {
	if workspace == "" || declared == "" {
		return ""
	}
	return filepath.Join(workspace, filepath.FromSlash(declared))
}
