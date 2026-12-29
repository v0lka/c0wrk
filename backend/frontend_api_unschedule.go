package backend

import (
	"errors"
	"fmt"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
)

// PrepareScheduledTaskDraft stages a fresh ordinary session. The caller must
// install the unsent text before committing with DeleteScheduledTask.
func (f *FrontendAPI) PrepareScheduledTaskDraft(taskID, projectID string, keepIDs, paths []string, dirs []ScheduledTaskWorkDirDTO) (*session.SessionInfo, error) {
	f.seedAcquire()
	if f.store == nil || f.projectManager == nil || f.appCell() == nil || f.app.Manager() == nil {
		return nil, errors.New("session services not initialized")
	}
	ctx, cancel := f.storeOpCtx()
	task, err := f.store.LoadScheduledTask(ctx, taskID)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("load scheduled task: %w", err)
	}
	if task == nil || task.ProjectID != projectID {
		return nil, errors.New("scheduled task not found in project")
	}
	proj, err := f.projectManager.GetProject(projectID)
	if err != nil {
		return nil, fmt.Errorf("load project: %w", err)
	}
	if proj == nil || proj.Archived {
		return nil, errors.New("scheduled task project unavailable or archived")
	}
	if _, err := scheduledtasks.ParseFrozenSend(task.Params); err != nil {
		return nil, fmt.Errorf("read frozen send: %w", err)
	}
	retained := retainedScheduledAttachments(f, *task, keepIDs)
	if len(retained.Docs)+len(retained.Images) != len(keepIDs) {
		return nil, errors.New("scheduled attachments changed; reopen the task")
	}

	mgr := f.app.Manager()
	info, err := mgr.CreateSession(projectID, proj.WorkspacePath)
	if err != nil {
		return nil, fmt.Errorf("create draft session: %w", err)
	}
	ready := false
	defer func() {
		if !ready {
			if err := f.DeleteSession(info.ID); err != nil {
				f.log().Warn("failed to discard draft session", "error", err)
			}
		}
	}()
	ctx, cancel = f.storeOpCtx()
	err = f.store.SaveSession(ctx, *info)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("persist draft session: %w", err)
	}
	frozen := retained
	if len(paths) > 0 {
		// Freeze reconciles its destination, so never use the live task's directory here.
		dest := config.SessionImagesDir(f.agentDir, projectID, info.ID)
		var failures []session.AttachmentFailure
		frozen, failures, err = mgr.FreezeScheduledTaskAttachments(f.ctx(), retained, "", paths, dest)
		if err != nil {
			return nil, fmt.Errorf("prepare draft attachments: %w", err)
		}
		if len(failures) != 0 {
			return nil, fmt.Errorf("prepare attachment %s: %s", failures[0].Path, failures[0].Error)
		}
	}
	if err := mgr.SeedSessionPendingAttachments(info.ID, frozen.Docs, frozen.Images); err != nil {
		return nil, fmt.Errorf("stage draft attachments: %w", err)
	}
	for _, dir := range dirs {
		if err := f.AddWorkDirectory(workDirScopeSession, info.ID, dir.Path, dir.Description); err != nil {
			return nil, fmt.Errorf("restore working directory: %w", err)
		}
	}
	ready = true
	f.emitSessionsChanged()
	return info, nil
}
