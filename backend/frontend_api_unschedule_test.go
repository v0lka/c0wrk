package backend

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
)

func TestPrepareScheduledTaskDraft(t *testing.T) {
	for _, mode := range []string{"CHAT", "CODE"} {
		t.Run(mode, func(t *testing.T) {
			h := newScheduledTaskHarness(t)
			pid := h.projectID
			if mode == "CHAT" {
				if _, err := h.api.projectManager.EnsureNoProject(); err != nil {
					t.Fatal(err)
				}
				pid = project.NoProjectID
			}
			path := filepath.Join(t.TempDir(), "image.png")
			if err := os.WriteFile(path, testScheduledPNG(t), 0o600); err != nil {
				t.Fatal(err)
			}
			in := validScheduledTaskInput(pid)
			in.NewAttachmentPaths = []string{path}
			saved, err := h.api.CreateScheduledTask(in)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			id := saved.Task.ID
			chip := saved.Task.Params.Attachments[0].ID
			draft, err := h.api.PrepareScheduledTaskDraft(id, pid, []string{chip}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if draft.ProjectID != pid || draft.ScheduledTaskID != "" {
				t.Fatalf("not an ordinary draft: %+v", draft)
			}
			h.taskRow(t, id)
			if err := h.api.DeleteScheduledTask(id); err != nil {
				t.Fatal(err)
			}
			files, err := h.manager.GetSessionAttachments(draft.ID)
			if err != nil || len(files) != 1 || files[0].ID != chip {
				t.Fatalf("restored files: %+v, %v", files, err)
			}
			if _, err := os.Stat(filepath.Join(config.SessionImagesDir(h.agentDir, pid, draft.ID), chip+".png")); err != nil {
				t.Fatal(err)
			}
			if messages, err := h.sessionStore.LoadMessages(t.Context(), draft.ID); err != nil || len(messages) != 0 {
				t.Fatalf("draft should be unsent: %+v, %v", messages, err)
			}
		})
	}
}

func TestPrepareScheduledTaskDraftFailureKeepsFrozenImage(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, testScheduledPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	in.NewAttachmentPaths = []string{path}
	saved, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	id := saved.Task.ID
	dir := config.ProjectScheduledDir(h.agentDir, h.projectID, id)
	image := saved.Task.Params.Attachments[0].ID + ".png"
	badDirs := []ScheduledTaskWorkDirDTO{{Path: filepath.Join(t.TempDir(), "missing")}}
	if _, err := h.api.PrepareScheduledTaskDraft(id, h.projectID, nil, []string{path}, badDirs); err == nil {
		t.Fatal("expected workdir failure after staging replacement")
	}
	h.taskRow(t, id)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != image {
		t.Fatalf("original attachment directory changed: %v, %v", entries, err)
	}
}

func TestPrepareScheduledTaskDraftFailureKeepsTask(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	saved, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	id := saved.Task.ID
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		ids, paths []string
		dirs       []ScheduledTaskWorkDirDTO
	}{
		{ids: []string{"unknown"}},
		{paths: []string{missing + ".png"}},
		{dirs: []ScheduledTaskWorkDirDTO{{Path: missing}}},
	} {
		if _, err := h.api.PrepareScheduledTaskDraft(id, h.projectID, tc.ids, tc.paths, tc.dirs); err == nil {
			t.Fatalf("expected preparation failure: %+v", tc)
		}
		if task := h.taskRow(t, id); task.MessageText != saved.Task.MessageText || task.NextRunAt == nil {
			t.Fatalf("task changed: %+v", task)
		}
	}
}
