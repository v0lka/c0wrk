package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/workspace"
)

// The scheduled-task trigger engine's desktop wiring: startup starts the
// ticker (the StartAutoFetchBackground pattern — exactly once, after the
// backend is ready), Shutdown joins it (the JoinGitBackground pattern —
// package-level so the stop path never lands on the Wails binding surface
// as an RPC). The engine itself is backend/scheduledtasks; this file only
// adapts its seams onto FrontendAPI.

// Compile-time check: the production store satisfies the engine's Store
// seam (the scheduled-task store plus the session-row write).
var _ scheduledtasks.Store = (*session.SQLiteSessionStore)(nil)

// ScheduledTasksShutdownJoinBudget bounds Shutdown's wait for an in-flight
// scheduled-task firing. The serial tick's own work is bounded (store
// writes, session creation, the SendMessage dispatch); a fired message's
// task runs asynchronously and is joined by the application teardown, not
// by the ticker loop.
const ScheduledTasksShutdownJoinBudget = 10 * time.Second

// StartScheduledTasksBackground starts the scheduled-task trigger engine
// exactly once after the backend is ready: a minute-granularity ticker
// whose immediate first tick is the startup catch-up (every firing missed
// while the app was closed fires once, its schedule advanced past now).
// Infrastructure, never a Wails RPC. The engine handle lives on
// FrontendAPI for the shutdown join (JoinScheduledTasksBackground).
func StartScheduledTasksBackground(f *FrontendAPI) {
	f.scheduledTasksMu.Lock()
	defer f.scheduledTasksMu.Unlock()
	if f.scheduledTasks != nil {
		return
	}
	if f.store == nil || f.appCell() == nil || f.appCell().Manager() == nil {
		f.log().Warn("scheduled tasks: engine not started — store or session manager missing")
		return
	}
	mgr, err := scheduledtasks.NewManager(scheduledtasks.Deps{
		Store:    f.store,
		Sessions: f.appCell().Manager(),
		API:      &scheduledTasksAdapter{f: f},
		Logger:   f.log(),
	})
	if err != nil {
		f.log().Warn("scheduled tasks: engine not started", "error", err)
		return
	}
	f.scheduledTasks = mgr
	mgr.Start()
}

// JoinScheduledTasksBackground stops the engine and waits up to budget for
// the in-flight firing to finish. Idempotent; package-level on purpose —
// an exported FrontendAPI method would be promoted onto the Wails binding
// surface as a renderer-callable RPC (the JoinGitBackground rule).
func JoinScheduledTasksBackground(f *FrontendAPI, budget time.Duration) {
	f.scheduledTasksMu.Lock()
	mgr := f.scheduledTasks
	f.scheduledTasksMu.Unlock()
	if mgr == nil {
		return
	}
	mgr.Stop(budget)
}

// emitScheduledChanged emits the global scheduled:changed event (no
// payload — consumers re-read via the scheduled-task RPC surface) after an
// engine-side mutation, through the shared emit funnel.
func (f *FrontendAPI) emitScheduledChanged() {
	f.seedAcquire()
	if f.emitEvent != nil {
		f.emitEvent(EventScheduledChanged)
	}
}

// scheduledTasksAdapter maps the engine's BackendAPI seams onto
// FrontendAPI. The SendMessage dispatch forwards to the RPC method
// verbatim — every gate applies to a scheduled send exactly as to a user
// send: archived-project refusal, send-time workspace binding, live-send
// validation, E2S/goal exclusivity, the message persistence.
type scheduledTasksAdapter struct {
	f *FrontendAPI
}

func (a *scheduledTasksAdapter) ValidateMessage(text string, skills, agents, servers []string) error {
	return a.f.validateScheduledMessage(text, skills, agents, servers)
}

// SendMessage dispatches one frozen send through the existing SendMessage
// gates. The scheduler-fixed arguments are pinned here: goal/e2s/review
// are off (a scheduled send is a plain task send), the goal budget is
// empty, and clientSendID is empty (an internal send has no optimistic
// card to dedup). The workspace choice is threaded only by the engine's
// first-binding rule.
func (a *scheduledTasksAdapter) SendMessage(req scheduledtasks.SendRequest) error {
	var choice *SessionWorkspaceChoice
	if req.Workspace != nil {
		choice = &SessionWorkspaceChoice{
			Branch:       req.Workspace.Branch,
			CreateBranch: req.Workspace.CreateBranch,
			StartPoint:   req.Workspace.StartPoint,
		}
	}
	return a.f.SendMessage(req.SessionID, req.Text, req.ActiveSkills, req.ActiveAgents, req.ActiveMCPServers,
		req.ModelOverride, req.ReasoningEffort, false, "", false, false, "", choice)
}

// ProjectRoot checks fresh-session prerequisites before creating a sidebar entry.
func (a *scheduledTasksAdapter) ProjectRoot(projectID string, choice *scheduledtasks.FrozenWorkspace) (string, error) {
	if a.f.projectManager == nil {
		return "", errors.New("project manager not initialized")
	}
	proj, err := a.f.projectManager.GetProject(projectID)
	if err != nil {
		return "", fmt.Errorf("load project %s: %w", projectID, err)
	}
	if proj == nil {
		return "", fmt.Errorf("project %s not found", projectID)
	}
	if proj.Archived {
		return "", fmt.Errorf("%w: scheduled task %q cannot fire into it", project.ErrProjectArchived, proj.Name)
	}
	if choice != nil && !choice.CreateBranch {
		branch := strings.TrimSpace(choice.Branch)
		ctx, cancel := a.f.storeOpCtx()
		defer cancel()
		exists, err := workspace.BranchExists(ctx, proj.WorkspacePath, branch)
		if err != nil {
			return "", fmt.Errorf("checking scheduled branch %q: %w", branch, err)
		}
		if !exists {
			return "", fmt.Errorf("scheduled branch %q no longer exists", branch)
		}
	}
	return proj.WorkspacePath, nil
}

// Reserve only an ID until Git succeeds. An eager session would already
// be visible to users and could no longer be safely deleted on failure.
func (a *scheduledTasksAdapter) CreateWorkspaceSession(ctx context.Context, info session.SessionInfo, root string, choice scheduledtasks.FrozenWorkspace) error {
	if info.ProjectID == project.NoProjectID {
		return errors.New("CHAT (No Project) sessions cannot own a managed worktree")
	}
	ctx, cancel := context.WithTimeout(ctx, managedProvisionTimeout)
	defer cancel()
	branch := strings.TrimSpace(choice.Branch)
	if branch == "" && choice.CreateBranch {
		branch = "session-" + shortIdentity(info.ID)
	}
	binding := &session.WorkspaceBinding{Kind: session.WorkspaceManagedWorktree, Branch: branch, WorktreeName: managedTreeName(info.ID)}
	if _, err := session.NormalizeWorkspaceBinding(info.ProjectID, root, binding); err != nil {
		return err
	}
	// Serialize adoption and the first owner INSERT with last-owner release.
	a.f.managedTreeMu.Lock()
	defer a.f.managedTreeMu.Unlock()
	owner := a.f.worktreeOwner()
	trees, err := owner.List(ctx, root)
	if err != nil {
		return err
	}
	if holder := branchHolder(trees, branch); holder != nil {
		switch holder.Kind {
		case workspace.WorktreeMain:
			info.WorkspaceBinding = &session.WorkspaceBinding{Kind: session.WorkspaceLocal, WorkspacePath: root}
		case workspace.WorktreeManaged:
			if _, err := owner.Recreate(ctx, root, holder.Name, branch, holder.Path); err != nil {
				return err
			}
			binding.WorktreeName, binding.WorkspacePath = holder.Name, holder.Path
			info.WorkspaceBinding = binding
		default:
			return fmt.Errorf("%w: branch %s is checked out in external worktree %s", workspace.ErrBranchBusy, branch, holder.Path)
		}
		return a.f.store.SaveSession(ctx, info)
	}
	prov, err := a.f.newWorktreeOwner(info.ProjectID)
	if err != nil {
		return err
	}
	exists, err := workspace.BranchExists(ctx, root, branch)
	if err != nil {
		return err
	}
	var tree workspace.WorktreeInfo
	if choice.CreateBranch && !exists {
		tree, err = prov.ProvisionNewBranch(ctx, root, binding.WorktreeName, branch, choice.StartPoint)
	} else {
		tree, err = prov.ProvisionBranch(ctx, root, binding.WorktreeName, branch)
	}
	if err != nil {
		return err
	}
	binding.WorkspacePath = tree.Path
	info.WorkspaceBinding = binding
	if err := a.f.store.SaveSession(ctx, info); err != nil {
		cleanupCtx, stop := a.f.storeOpCtx()
		defer stop()
		a.f.compensateProvisionedTree(cleanupCtx, root, binding.WorktreeName, "scheduled session insert failed")
		return err
	}
	return nil
}

// InsertSessionWorkDir rides the AddWorkDirectory RPC path unchanged — the
// same canonicalization, existence validation, persistence, event and
// git-config risk scan a user-added directory goes through.
func (a *scheduledTasksAdapter) InsertSessionWorkDir(sessionID, path, description string) error {
	return a.f.AddWorkDirectory(workDirScopeSession, sessionID, path, description)
}

// RemoveTaskDir sweeps a task's frozen-attachment directory after the
// engine deleted the task row — the same best-effort sweep the explicit
// delete RPC runs, so a fired one-shot's dir does not outlive its row.
func (a *scheduledTasksAdapter) RemoveTaskDir(projectID, taskID string) {
	a.f.removeScheduledTaskDir(projectID, taskID)
}

// EmitScheduledChanged announces an engine-side scheduled-task mutation.
func (a *scheduledTasksAdapter) EmitScheduledChanged() {
	a.f.emitScheduledChanged()
}

// EmitSessionsChanged announces a scheduler-spawned session (the sidebar's
// list refresh — the CreateSession RPC contract).
func (a *scheduledTasksAdapter) EmitSessionsChanged() {
	a.f.emitSessionsChanged()
}

// AppCtx is the application context the ticker loop derives from, so the
// engine also dies with the app.
func (a *scheduledTasksAdapter) AppCtx() context.Context {
	return a.f.ctx()
}
