package backend

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
)

func scheduledImageInput(t *testing.T, h *scheduledTaskTestHarness) ScheduledTaskInput {
	t.Helper()
	in := validScheduledTaskInput(h.projectID)
	path := filepath.Join(t.TempDir(), "new.png")
	if err := os.WriteFile(path, testScheduledPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	in.NewAttachmentPaths = []string{path}
	return in
}

func checkScheduledImageCopy(t *testing.T, h *scheduledTaskTestHarness, id string) {
	t.Helper()
	send, err := scheduledtasks.ParseFrozenSend(h.taskRow(t, id).Params)
	if err != nil || len(send.Images) != 1 {
		t.Fatalf("expected one persisted image: %v", err)
	}
	dir := h.scheduleTaskDir(id)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != send.Images[0].ID+".png" {
		t.Fatalf("image copies %v, %v; want only %s.png", entries, err, send.Images[0].ID)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil || !bytes.Equal(data, testScheduledPNG(t)) {
		t.Fatalf("missing or changed processed PNG: %v", err)
	}
}

func TestCreateScheduledTask_FailedSaveLeavesNoImageDir(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := scheduledImageInput(t, h)
	in.OriginSessionID = h.stageOriginImage(t)
	if _, err := h.db.ExecContext(t.Context(), `CREATE TRIGGER reject_create BEFORE INSERT ON scheduled_tasks
		BEGIN SELECT RAISE(ABORT, 'reject create'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.api.CreateScheduledTask(in); err == nil || !strings.Contains(err.Error(), "reject create") {
		t.Fatalf("expected insert failure, got %v", err)
	}
	root := filepath.Dir(h.scheduleTaskDir("unused"))
	if entries, err := os.ReadDir(root); !os.IsNotExist(err) && (err != nil || len(entries) != 0) {
		t.Fatalf("failed insert left task directories: %v, %v", entries, err)
	}
}

func TestUpdateScheduledTask_FailedSaveKeepsOnlyCommittedImage(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := scheduledImageInput(t, h)
	created, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID
	checkScheduledImageCopy(t, h, id)
	if _, err := h.db.ExecContext(t.Context(), `CREATE TRIGGER reject_edit BEFORE UPDATE ON scheduled_tasks
		BEGIN SELECT RAISE(ABORT, 'reject edit'); END`); err != nil {
		t.Fatal(err)
	}
	// No kept IDs: a successful edit would replace the original image with two new ones.
	in.OriginSessionID = h.stageOriginImage(t)
	if _, err := h.api.UpdateScheduledTask(id, in); err == nil || !strings.Contains(err.Error(), "reject edit") {
		t.Fatalf("expected update failure, got %v", err)
	}
	checkScheduledImageCopy(t, h, id)
}

func TestUpdateScheduledTask_ConcurrentImageEdits(t *testing.T) {
	h := newScheduledTaskHarness(t)
	h.db.SetMaxOpenConns(1) // SQLite :memory: has a separate schema per connection.
	in := scheduledImageInput(t, h)
	created, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	id := created.Task.ID
	start := make(chan struct{})
	done := make(chan error, 4)
	for range cap(done) {
		go func() {
			<-start
			_, err := h.api.UpdateScheduledTask(id, in)
			done <- err
		}()
	}
	close(start)
	for range cap(done) {
		if err := <-done; err != nil {
			t.Errorf("update: %v", err)
		}
	}
	checkScheduledImageCopy(t, h, id)
}

func TestScheduledTaskImages_EngineDeletesDuringSave(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := scheduledImageInput(t, h)
	created, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	row := h.taskRow(t, created.Task.ID)
	send, err := scheduledtasks.ParseFrozenSend(row.Params)
	if err != nil || len(send.Images) != 1 {
		t.Fatalf("expected one persisted image: %v", err)
	}
	// Delete between commit and reconciliation. The adapter's sweep must run last.
	done := make(chan struct{})
	err = h.api.saveScheduledTaskWithImages(row, send.Images, func(ctx context.Context, task session.ScheduledTask) error {
		if err := h.sessionStore.UpdateScheduledTaskRow(ctx, task); err != nil {
			return err
		}
		if err := h.sessionStore.DeleteScheduledTask(ctx, task.ID); err != nil {
			return err
		}
		go func() {
			defer close(done)
			(&scheduledTasksAdapter{f: h.api}).RemoveTaskDir(task.ProjectID, task.ID)
		}()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if err := h.api.saveScheduledTaskWithImages(row, send.Images, h.sessionStore.UpdateScheduledTaskRow); err == nil {
		t.Error("stale edit of deleted task succeeded")
	}
	if _, err := os.Stat(h.scheduleTaskDir(row.ID)); !os.IsNotExist(err) {
		t.Fatalf("deleted task directory was recreated: %v", err)
	}
}
