package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// scheduledTaskTestHarness wires the scheduled-task RPC surface: real
// stores, a real project manager with one project, a session manager with a
// stub orchestrator factory (no dispatch reaches task start here), and a
// captured emit funnel for the scheduled:changed assertions.
type scheduledTaskTestHarness struct {
	db           *sql.DB
	api          *FrontendAPI
	manager      *session.Manager
	sessionStore *session.SQLiteSessionStore
	projectID    string
	agentDir     string
	emitted      chan string
}

func newScheduledTaskHarness(t *testing.T) *scheduledTaskTestHarness {
	t.Helper()

	dbConn := openProjectSwitchTestDB(t)
	t.Cleanup(func() { _ = dbConn.Close() })

	projectStore, err := project.NewSQLiteProjectStore(dbConn)
	if err != nil {
		t.Fatalf("project store: %v", err)
	}
	sessionStore, err := session.NewSQLiteSessionStore(dbConn)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}

	agentDir := t.TempDir()
	projectManager := project.NewManager(projectStore, agentDir, nil)
	created, err := projectManager.CreateProject("Scheduled Project", "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	emitted := make(chan string, 32)
	// CHAT sets NoProjectMode even when the session is only used for staging.
	factory := session.OrchestratorFactory(func(_ core.Emitter, _ *slog.Logger, _, _ string, _ core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return &core.Orchestrator{}, nil
	})
	manager := session.NewManager(factory, func(session.Event) {}, agentDir)
	manager.SetSessionStore(sessionStore)
	t.Cleanup(manager.Shutdown)

	api := &FrontendAPI{
		app:            &Application{manager: manager},
		store:          sessionStore,
		projectManager: projectManager,
		agentDir:       agentDir,
		emitEvent: func(name string, _ ...any) {
			select {
			case emitted <- name:
			default: // the funnel is generously buffered; a drop means a bug elsewhere
			}
		},
	}
	api.seedPublished.Store(true)

	return &scheduledTaskTestHarness{
		db:           dbConn,
		api:          api,
		manager:      manager,
		sessionStore: sessionStore,
		projectID:    created.ID,
		agentDir:     agentDir,
		emitted:      emitted,
	}
}

// countScheduledEvents drains the captured funnel and counts the named event.
func (h *scheduledTaskTestHarness) countScheduledEvents() int {
	count := 0
	for {
		select {
		case name := <-h.emitted:
			if name == EventScheduledChanged {
				count++
			}
		default:
			return count
		}
	}
}

// validScheduledTaskInput builds a fully-populated, valid input.
func validScheduledTaskInput(projectID string) ScheduledTaskInput {
	return ScheduledTaskInput{
		ProjectID:     projectID,
		Name:          "Nightly report",
		MessageText:   "Собери ночной отчёт по CI",
		NextRunAt:     time.Now().Add(time.Hour).Format(time.RFC3339),
		Recurrence:    &ScheduledTaskRecurrenceDTO{Kind: "daily", Time: "09:00"},
		SingleSession: true,
		ActiveSkills:  []string{"research-paper"},
		ModelOverride: "openai/gpt-5",
		Workspace:     &ScheduledTaskWorkspaceDTO{Branch: "nightly"},
		WorkDirs:      []ScheduledTaskWorkDirDTO{{Path: "/repo/fl1nt", Description: "SDK"}},
	}
}

// scheduleTaskDir resolves the task-owned frozen-attachments dir.
func (h *scheduledTaskTestHarness) scheduleTaskDir(taskID string) string {
	return config.ProjectScheduledDir(h.agentDir, h.projectID, taskID)
}

// taskRow loads the task row from the store.
func (h *scheduledTaskTestHarness) taskRow(t *testing.T, taskID string) session.ScheduledTask {
	t.Helper()
	task, err := h.sessionStore.LoadScheduledTask(context.Background(), taskID)
	if err != nil || task == nil {
		t.Fatalf("LoadScheduledTask(%s) = %v, %v; want the row", taskID, task, err)
	}
	return *task
}

// stageOriginImage stages one pending image on a fresh origin session via
// the real AttachFiles pipeline (a real tiny PNG — portable, no markitdown).
func (h *scheduledTaskTestHarness) stageOriginImage(t *testing.T) string {
	t.Helper()
	info, err := h.manager.CreateSession(h.projectID, t.TempDir())
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	imgPath := filepath.Join(t.TempDir(), "origin-shot.png")
	if err := os.WriteFile(imgPath, testScheduledPNG(t), 0o644); err != nil {
		t.Fatalf("write source image: %v", err)
	}
	if _, err := h.manager.AttachFiles(context.Background(), info.ID, []string{imgPath}); err != nil {
		t.Fatalf("AttachFiles: %v", err)
	}
	return info.ID
}

// testScheduledPNG encodes a tiny 2x2 RGBA PNG (the backend-package
// stand-in for the session package's pngBytes helper — processImage passes
// within-limit images through byte-identical, so equality assertions hold).
func testScheduledPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255})
	img.Set(1, 1, color.RGBA{G: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestCreateScheduledTask_HappyPath pins the create contract: validation
// passes, the row persists with the recurrence blob and the frozen-send
// params blob, the returned DTO carries the sanitized view, and
// scheduled:changed is announced.
func TestCreateScheduledTask_HappyPath(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)

	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	task := result.Task
	if task.ID == "" || task.Name != "Nightly report" || task.MessageText != in.MessageText {
		t.Fatalf("task DTO = %+v, want identity and text echoed", task)
	}
	if task.Recurrence == nil || task.Recurrence.Kind != "daily" || task.Recurrence.Time != "09:00" {
		t.Fatalf("task recurrence = %+v, want the daily schedule", task.Recurrence)
	}
	if task.NextRunAt == nil || !task.NextRunAt.After(time.Now()) {
		t.Fatalf("task next_run_at = %v, want the future firing", task.NextRunAt)
	}
	if !task.SingleSession {
		t.Error("task single_session must echo the input")
	}
	if task.Runs.Total != 0 || task.Runs.Last != nil {
		t.Errorf("task runs = %+v, want the zero summary of a never-run task", task.Runs)
	}
	// The sanitized params view: mentions, model, workspace, workdirs; no
	// attachment content ever crosses.
	if len(task.Params.ActiveSkills) != 1 || task.Params.ActiveSkills[0] != "research-paper" {
		t.Errorf("params skills = %v, want the frozen mention", task.Params.ActiveSkills)
	}
	if task.Params.ModelOverride != "openai/gpt-5" {
		t.Errorf("params model = %q, want the pin", task.Params.ModelOverride)
	}
	if task.Params.Workspace == nil || task.Params.Workspace.Branch != "nightly" {
		t.Errorf("params workspace = %+v, want the frozen choice", task.Params.Workspace)
	}
	if len(task.Params.WorkDirs) != 1 || task.Params.WorkDirs[0].Path != "/repo/fl1nt" {
		t.Errorf("params workdirs = %+v, want the frozen aux dir", task.Params.WorkDirs)
	}
	if len(task.Params.Attachments) != 0 {
		t.Errorf("params attachments = %+v, want none", task.Params.Attachments)
	}
	if len(result.FailedAttachments) != 0 {
		t.Errorf("failed attachments = %+v, want none", result.FailedAttachments)
	}

	// The persisted row carries the real blobs the engine replays.
	row := h.taskRow(t, task.ID)
	rec, err := scheduledtasks.ParseRecurrence(row.Recurrence)
	if err != nil || rec.Kind != scheduledtasks.RecurrenceDaily || rec.TimeOfDay != "09:00" {
		t.Fatalf("stored recurrence = %s (%v), want the daily schedule", row.Recurrence, err)
	}
	send, err := scheduledtasks.ParseFrozenSend(row.Params)
	if err != nil {
		t.Fatalf("ParseFrozenSend: %v", err)
	}
	if len(send.ActiveSkills) != 1 || send.ModelOverride != "openai/gpt-5" ||
		send.Workspace == nil || send.Workspace.Branch != "nightly" || len(send.WorkDirs) != 1 {
		t.Fatalf("stored params = %+v, want the full frozen send", send)
	}

	if got := h.countScheduledEvents(); got != 1 {
		t.Errorf("scheduled:changed count = %d, want 1", got)
	}
}

// TestCreateScheduledTask_DefaultsNameFromMessage — an empty name derives
// from the message through the truncateTitle fallback heuristic.
func TestCreateScheduledTask_DefaultsNameFromMessage(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	in.Name = ""
	in.MessageText = "первое второе третье четвертое пятое шестое слово"

	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	if result.Task.Name == "" {
		t.Fatal("name must default to a derived title, got empty")
	}
	if !strings.HasSuffix(result.Task.Name, "...") {
		t.Errorf("derived name = %q, want the fallback heuristic's ellipsis", result.Task.Name)
	}
}

// TestCreateScheduledTask_FreezesAndRestoresAttachments pins the freeze →
// restore round-trip the acceptance criteria name: the origin session's
// pending image freezes into the params blob (self-contained seed) and the
// task-owned scheduled dir, and the STORED blob re-stages on a fresh session
// through the engine's seeding path.
func TestCreateScheduledTask_FreezesAndRestoresAttachments(t *testing.T) {
	h := newScheduledTaskHarness(t)
	originID := h.stageOriginImage(t)

	in := validScheduledTaskInput(h.projectID)
	in.OriginSessionID = originID
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}

	// The DTO shows the chip (metadata only — thumbnail, no base64).
	if len(result.Task.Params.Attachments) != 1 {
		t.Fatalf("params attachments = %+v, want the frozen image chip", result.Task.Params.Attachments)
	}
	chip := result.Task.Params.Attachments[0]
	if !chip.IsImage || chip.Format != "png" || chip.Thumbnail == "" {
		t.Fatalf("image chip = %+v, want a png chip with a thumbnail", chip)
	}

	// The persisted params blob carries the self-contained seed, and the
	// scheduled dir holds the task-owned durable copy.
	row := h.taskRow(t, result.Task.ID)
	send, err := scheduledtasks.ParseFrozenSend(row.Params)
	if err != nil {
		t.Fatalf("ParseFrozenSend: %v", err)
	}
	if len(send.Images) != 1 {
		t.Fatalf("frozen images = %d, want 1", len(send.Images))
	}
	seed := send.Images[0]
	dirCopy, err := os.ReadFile(filepath.Join(h.scheduleTaskDir(result.Task.ID), seed.ID+".png"))
	if err != nil {
		t.Fatalf("read scheduled dir copy: %v", err)
	}
	seedBytes, err := base64.StdEncoding.DecodeString(seed.Base64Data)
	if err != nil {
		t.Fatalf("decode seed: %v", err)
	}
	if len(dirCopy) == 0 || !bytes.Equal(dirCopy, seedBytes) {
		t.Error("the scheduled dir copy must hold the frozen seed's bytes")
	}

	// RESTORE: the engine's dispatch path replays the stored blob onto a
	// fresh target session.
	target, err := h.manager.CreateSession(h.projectID, t.TempDir())
	if err != nil {
		t.Fatalf("CreateSession(target): %v", err)
	}
	if err := h.manager.SeedSessionPendingAttachments(target.ID, send.Attachments, send.Images); err != nil {
		t.Fatalf("SeedSessionPendingAttachments: %v", err)
	}
	staged, err := h.manager.GetSessionAttachments(target.ID)
	if err != nil || len(staged) != 1 || staged[0].ID != seed.ID || !staged[0].IsImage {
		t.Fatalf("restored chips = %+v (err %v), want the frozen image staged", staged, err)
	}
	restored, err := os.ReadFile(filepath.Join(
		config.SessionImagesDir(h.agentDir, h.projectID, target.ID), seed.ID+".png"))
	if err != nil {
		t.Fatalf("read restored image file: %v", err)
	}
	if !bytes.Equal(restored, seedBytes) {
		t.Error("the restored image file must hold the frozen bytes")
	}
}

// TestCreateScheduledTask_ConvertsNewPaths — files picked in the schedule
// dialog freeze at save time through the shared conversion loop.
func TestCreateScheduledTask_ConvertsNewPaths(t *testing.T) {
	h := newScheduledTaskHarness(t)
	imgPath := filepath.Join(t.TempDir(), "pick.png")
	if err := os.WriteFile(imgPath, testScheduledPNG(t), 0o644); err != nil {
		t.Fatalf("write pick: %v", err)
	}

	in := validScheduledTaskInput(h.projectID)
	in.NewAttachmentPaths = []string{imgPath, filepath.Join(t.TempDir(), "doc.xyz")}
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	if len(result.Task.Params.Attachments) != 1 || !result.Task.Params.Attachments[0].IsImage {
		t.Fatalf("params attachments = %+v, want the converted image chip", result.Task.Params.Attachments)
	}
	if len(result.FailedAttachments) != 1 || result.FailedAttachments[0].Path != "doc.xyz" {
		t.Fatalf("failed attachments = %+v, want the unsupported pick reported", result.FailedAttachments)
	}

	row := h.taskRow(t, result.Task.ID)
	send, err := scheduledtasks.ParseFrozenSend(row.Params)
	if err != nil || len(send.Images) != 1 {
		t.Fatalf("stored images = %d (err %v), want the frozen seed", len(send.Images), err)
	}
	if _, err := os.Stat(filepath.Join(h.scheduleTaskDir(result.Task.ID), send.Images[0].ID+".png")); err != nil {
		t.Fatalf("scheduled dir copy missing: %v", err)
	}
}

// TestCreateScheduledTask_Validation pins the fail-closed contract: invalid
// recurrence, past/unparseable dates, empty message/project, and unknown
// projects are all rejected BEFORE any state is touched.
func TestScheduledTaskIntervalRoundTrip(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	created, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatal(err)
	}
	if r := created.Task.Recurrence; r == nil || r.Interval == nil || *r.Interval != 1 {
		t.Fatalf("missing default interval: %+v", r)
	}
	step := 3
	in.Recurrence.Interval = &step
	updated, err := h.api.UpdateScheduledTask(created.Task.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if r := updated.Task.Recurrence; r == nil || r.Interval == nil || *r.Interval != step {
		t.Fatalf("lost interval: %+v", r)
	}
	rule, err := scheduledtasks.ParseRecurrence(h.taskRow(t, created.Task.ID).Recurrence)
	if err != nil || rule.Interval != step {
		t.Fatalf("stored recurrence = %+v, %v", rule, err)
	}
}

func TestCreateScheduledTask_Validation(t *testing.T) {
	h := newScheduledTaskHarness(t)

	future := time.Now().Add(time.Hour).Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).Format(time.RFC3339)

	cases := []struct {
		name string
		mut  func(in *ScheduledTaskInput)
		want string
	}{
		{"past_next_run", func(in *ScheduledTaskInput) { in.NextRunAt = past }, "future"},
		{"unparseable_next_run", func(in *ScheduledTaskInput) { in.NextRunAt = "tomorrow" }, "RFC3339"},
		{"empty_next_run", func(in *ScheduledTaskInput) { in.NextRunAt = "" }, "RFC3339"},
		{"zero_interval", func(in *ScheduledTaskInput) {
			in.Recurrence.Interval = new(int)
		}, "interval"},
		{"oversized_interval", func(in *ScheduledTaskInput) {
			step := 366
			in.Recurrence.Interval = &step
		}, "interval"},
		{"one_shot_interval", func(in *ScheduledTaskInput) {
			step := 2
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Interval: &step}
		}, "one-shot"},
		{"unknown_kind", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "hourly", Time: "09:00"}
		}, "recurrence"},
		{"weekly_without_weekdays", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "weekly", Time: "09:00"}
		}, "weekday"},
		{"weekday_out_of_range", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "weekly", Time: "09:00", Weekdays: []int{7}}
		}, "range"},
		{"bad_time", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "daily", Time: "25:00"}
		}, "range"},
		{"day_of_month_zero", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "monthly", Time: "09:00", DayOfMonth: 0}
		}, "range"},
		{"day_of_month_32", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "monthly", Time: "09:00", DayOfMonth: 32}
		}, "range"},
		{"one_shot_with_schedule_fields", func(in *ScheduledTaskInput) {
			in.Recurrence = &ScheduledTaskRecurrenceDTO{Time: "09:00"}
		}, "one-shot"},
		{"empty_message", func(in *ScheduledTaskInput) { in.MessageText = "   " }, "message"},
		{"goal", func(in *ScheduledTaskInput) { in.MessageText = "/goal audit" }, "/goal"},
		{"goal_after_mentions", func(in *ScheduledTaskInput) {
			in.ActiveAgents = []string{" reviewer "}
			in.ActiveMCPServers = []string{"tools"}
			in.MessageText = "/research-paper /reviewer /tools /goal:3 audit"
		}, "/goal"},
		{"ghost_goal", func(in *ScheduledTaskInput) {
			in.ActiveSkills = []string{"goal"}
			in.MessageText = "/goal audit"
		}, "/goal"},
		{"empty_project", func(in *ScheduledTaskInput) { in.ProjectID = "" }, "project"},
		{"unknown_project", func(in *ScheduledTaskInput) { in.ProjectID = "no-such-project" }, "not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validScheduledTaskInput(h.projectID)
			in.NextRunAt = future
			tc.mut(&in)
			if _, err := h.api.CreateScheduledTask(in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CreateScheduledTask error = %v, want it to mention %q", err, tc.want)
			}
		})
	}

	// Fail-closed: nothing was persisted by any rejected input.
	tasks, err := h.api.GetScheduledTasks(h.projectID)
	if err != nil {
		t.Fatalf("GetScheduledTasks: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks after rejected creates = %d, want 0", len(tasks))
	}
	if got := h.countScheduledEvents(); got != 0 {
		t.Errorf("scheduled:changed count = %d, want 0 (no mutation happened)", got)
	}

	// A one-shot (nil recurrence) with a valid future time is legal and
	// stores NO recurrence blob.
	in := validScheduledTaskInput(h.projectID)
	in.Recurrence = nil
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("one-shot create: %v", err)
	}
	if result.Task.Recurrence != nil {
		t.Errorf("one-shot recurrence DTO = %+v, want nil", result.Task.Recurrence)
	}
	if row := h.taskRow(t, result.Task.ID); len(row.Recurrence) != 0 {
		t.Errorf("one-shot recurrence blob = %s, want none", row.Recurrence)
	}
}

// TestUpdateScheduledTask_KeepsRetainedAndSweepsDropped pins the update
// contract: the keep-list retains the chosen frozen attachments (params
// survive verbatim), the dropped ones vanish from the params blob AND the
// scheduled dir, the schedule/message rewrite applies, and the engine-owned
// bookkeeping (created_at, pinned, last_run_at) survives.
func TestUpdateScheduledTask_KeepsRetainedAndSweepsDropped(t *testing.T) {
	h := newScheduledTaskHarness(t)

	// Seed a task whose params carry two docs and two images; the dir holds
	// all four files plus an orphan.
	in := validScheduledTaskInput(h.projectID)
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	taskID := result.Task.ID
	dir := h.scheduleTaskDir(taskID)

	keepDoc := conductor.Attachment{ID: "keep-doc", OriginalName: "keep.md", Format: "md", MarkdownContent: "# Keep"}
	dropDoc := conductor.Attachment{ID: "drop-doc", OriginalName: "drop.md", Format: "md", MarkdownContent: "# Drop"}
	keepImg := session.ImageSeed{ID: "keep-img", OriginalName: "keep.png", MediaType: "image/png",
		Base64Data: base64.StdEncoding.EncodeToString([]byte("keep-bytes")), SizeBytes: 10}
	dropImg := session.ImageSeed{ID: "drop-img", OriginalName: "drop.png", MediaType: "image/png",
		Base64Data: base64.StdEncoding.EncodeToString([]byte("drop-bytes")), SizeBytes: 10}
	params, err := json.Marshal(scheduledtasks.FrozenSend{
		Attachments: []conductor.Attachment{keepDoc, dropDoc},
		Images:      []session.ImageSeed{keepImg, dropImg},
	})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	row := h.taskRow(t, taskID)
	row.Params = params
	if err := h.sessionStore.SaveScheduledTask(context.Background(), row); err != nil {
		t.Fatalf("reseed params: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("seed scheduled dir: %v", err)
	}
	for _, name := range []string{"keep-doc.md", "drop-doc.md", "keep-img.png", "drop-img.png", "orphan.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed dir file %s: %v", name, err)
		}
	}

	// The update keeps keep-doc/keep-img, rewrites the message and schedule.
	upd := validScheduledTaskInput(h.projectID)
	upd.MessageText = "Обновлённый ночной отчёт"
	upd.Recurrence = &ScheduledTaskRecurrenceDTO{Kind: "weekly", Time: "10:30", Weekdays: []int{1, 3}}
	upd.KeepAttachmentIDs = []string{"keep-doc", "keep-img"}
	h.countScheduledEvents() // drain create's event

	update, err := h.api.UpdateScheduledTask(taskID, upd)
	if err != nil {
		t.Fatalf("UpdateScheduledTask: %v", err)
	}
	if update.Task.MessageText != upd.MessageText {
		t.Errorf("updated message = %q, want the rewrite", update.Task.MessageText)
	}
	if update.Task.Recurrence == nil || update.Task.Recurrence.Kind != "weekly" || len(update.Task.Recurrence.Weekdays) != 2 {
		t.Fatalf("updated recurrence = %+v, want the weekly rewrite", update.Task.Recurrence)
	}
	if len(update.Task.Params.Attachments) != 2 {
		t.Fatalf("updated chips = %+v, want the two kept attachments", update.Task.Params.Attachments)
	}

	stored := h.taskRow(t, taskID)
	send, err := scheduledtasks.ParseFrozenSend(stored.Params)
	if err != nil {
		t.Fatalf("ParseFrozenSend: %v", err)
	}
	if len(send.Attachments) != 1 || send.Attachments[0].ID != "keep-doc" || send.Attachments[0].MarkdownContent != "# Keep" {
		t.Fatalf("kept docs = %+v, want keep-doc verbatim", send.Attachments)
	}
	if len(send.Images) != 1 || send.Images[0].ID != "keep-img" {
		t.Fatalf("kept images = %+v, want keep-img only", send.Images)
	}

	// The dir is reconciled: the kept image's file (with its frozen bytes)
	// and nothing else.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep-img.png" {
		t.Fatalf("scheduled dir = %v (err %v), want exactly keep-img.png", entries, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "keep-img.png"))
	if err != nil || string(got) != "keep-bytes" {
		t.Errorf("kept image copy = %q (err %v), want the frozen bytes", got, err)
	}

	if got := h.countScheduledEvents(); got != 1 {
		t.Errorf("scheduled:changed count = %d, want 1 (the update)", got)
	}
}

func TestScheduledTaskLegacyGoalFailsBeforeSession(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		params     json.RawMessage
	}{
		{"direct", "/goal audit", nil},
		{"after_mention", "/reviewer /goal:3 audit", json.RawMessage(`{"active_agents":["reviewer"]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newScheduledTaskHarness(t)
			h.api.config = modelProfilesNarrowingConfig("")
			engine, err := scheduledtasks.NewManager(scheduledtasks.Deps{
				Store: h.sessionStore, Sessions: h.manager, API: &scheduledTasksAdapter{f: h.api},
				Location: time.UTC, Logger: h.api.log(),
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			start := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
			task := session.ScheduledTask{
				ID: "legacy", Name: "Audit", ProjectID: h.projectID, MessageText: tc.text, Params: tc.params,
				CreatedAt: start, NextRunAt: &start, Recurrence: json.RawMessage(`{"kind":"daily","time":"09:00"}`),
			}
			if err := h.sessionStore.SaveScheduledTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			for day := range 2 {
				engine.Tick(ctx, start.AddDate(0, 0, day))
				runs, err := h.sessionStore.ListScheduledTaskRuns(ctx, task.ID)
				if err != nil || len(runs) != day+1 || runs[0].Status != session.ScheduledRunFailed ||
					runs[0].SessionID != "" || !strings.Contains(runs[0].Error, "/goal") {
					t.Errorf("attempt %d: runs=%+v err=%v", day+1, runs, err)
				}
				if rows, err := h.sessionStore.ListSessionsByScheduledTask(ctx, task.ID); err != nil || len(rows) != 0 {
					t.Errorf("attempt %d: created %d sessions, err=%v", day+1, len(rows), err)
				}
				for len(h.emitted) > 0 {
					if <-h.emitted == EventSessionsChanged {
						t.Errorf("attempt %d announced a session", day+1)
					}
				}
			}
		})
	}
}

// TestUpdateScheduledTask_Rules pins the update's fail-closed rules:
// not-found, project immutability, empty id, and the same schedule
// validation as create.
func TestUpdateScheduledTask_Rules(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}

	if _, err := h.api.UpdateScheduledTask("no-such-task", in); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("update of a missing task = %v, want the not-found error", err)
	}
	if _, err := h.api.UpdateScheduledTask("", in); err == nil {
		t.Fatal("empty task id must fail")
	}
	goal := in
	goal.MessageText = "/research-paper /goal audit"
	if _, err := h.api.UpdateScheduledTask(result.Task.ID, goal); err == nil || !strings.Contains(err.Error(), "/goal") {
		t.Fatalf("update with goal prefix = %v, want /goal rejection", err)
	}
	if got := h.taskRow(t, result.Task.ID).MessageText; got != in.MessageText {
		t.Fatalf("rejected edit changed stored text to %q", got)
	}
	moved := in
	moved.ProjectID = "other-project"
	if _, err := h.api.UpdateScheduledTask(result.Task.ID, moved); err == nil ||
		!strings.Contains(err.Error(), "immutable") {
		t.Fatalf("project move = %v, want the immutability error", err)
	}
	past := in
	past.NextRunAt = time.Now().Add(-time.Hour).Format(time.RFC3339)
	if _, err := h.api.UpdateScheduledTask(result.Task.ID, past); err == nil ||
		!strings.Contains(err.Error(), "future") {
		t.Fatalf("past next run = %v, want the future rejection", err)
	}
}

// TestUpdateScheduledTask_RevivesParkedTask — a parked task (next_run_at
// cleared by the engine) revives through an update's fresh first firing.
func TestUpdateScheduledTask_RevivesParkedTask(t *testing.T) {
	h := newScheduledTaskHarness(t)
	in := validScheduledTaskInput(h.projectID)
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	taskID := result.Task.ID

	// Simulate the engine parking the task: the CAS write clears
	// next_run_at, matching the row's current value.
	row := h.taskRow(t, taskID)
	if err := h.sessionStore.UpdateScheduledTaskSchedule(context.Background(), taskID, row.NextRunAt, nil, nil); err != nil {
		t.Fatalf("park the task: %v", err)
	}
	parked := h.taskRow(t, taskID)
	if parked.NextRunAt != nil {
		t.Fatal("precondition: the task must be parked")
	}

	upd := validScheduledTaskInput(h.projectID)
	update, err := h.api.UpdateScheduledTask(taskID, upd)
	if err != nil {
		t.Fatalf("UpdateScheduledTask: %v", err)
	}
	if update.Task.NextRunAt == nil || !update.Task.NextRunAt.After(time.Now()) {
		t.Fatalf("revived next_run_at = %v, want the fresh firing", update.Task.NextRunAt)
	}
}

// TestDeleteScheduledTask removes the row, cascades the ledger and sweeps
// the task-owned attachments dir.
func TestDeleteScheduledTask(t *testing.T) {
	h := newScheduledTaskHarness(t)
	imgPath := filepath.Join(t.TempDir(), "pick.png")
	if err := os.WriteFile(imgPath, testScheduledPNG(t), 0o644); err != nil {
		t.Fatalf("write pick: %v", err)
	}
	in := validScheduledTaskInput(h.projectID)
	in.NewAttachmentPaths = []string{imgPath}
	result, err := h.api.CreateScheduledTask(in)
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	taskID := result.Task.ID
	if err := h.sessionStore.SaveSession(t.Context(), session.SessionInfo{
		ID: "sess", ProjectID: h.projectID, Name: "Former recurring session", Archived: true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), ScheduledTaskID: taskID, ScheduledTaskRecurring: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.sessionStore.SaveScheduledTaskRun(context.Background(), session.ScheduledTaskRun{
		ID: "run-del", TaskID: taskID, SessionID: "sess", StartedAt: time.Now(), Status: session.ScheduledRunDispatched,
	}); err != nil {
		t.Fatalf("SaveScheduledTaskRun: %v", err)
	}
	if _, err := os.Stat(h.scheduleTaskDir(taskID)); err != nil {
		t.Fatalf("precondition: the attachments dir must exist: %v", err)
	}

	if err := h.api.DeleteScheduledTask(taskID); err != nil {
		t.Fatalf("DeleteScheduledTask: %v", err)
	}
	if task, err := h.sessionStore.LoadScheduledTask(context.Background(), taskID); err != nil || task != nil {
		t.Fatalf("task after delete = %v, %v; want gone", task, err)
	}
	if runs, err := h.sessionStore.ListScheduledTaskRuns(context.Background(), taskID); err != nil || len(runs) != 0 {
		t.Fatalf("runs after delete = %d, %v; want the cascade", len(runs), err)
	}
	if got, err := h.sessionStore.LoadSession(t.Context(), "sess"); err != nil || got == nil || !got.Archived || got.ScheduledTaskID != taskID || !got.ScheduledTaskRecurring {
		t.Fatalf("archived session after deletion = %+v, %v", got, err)
	}
	if _, err := os.Stat(h.scheduleTaskDir(taskID)); !os.IsNotExist(err) {
		t.Errorf("attachments dir after delete: stat err = %v, want gone", err)
	}

	if err := h.api.DeleteScheduledTask(taskID); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("double delete = %v, want the not-found error", err)
	}
	if err := h.api.DeleteScheduledTask("  "); err == nil {
		t.Fatal("empty task id must fail")
	}
}

// TestGetScheduledTasks_ListAndSummary pins the list contract: project
// scoping, the pinned-first ordering, the run summaries, and the params
// views; unknown projects read empty.
func TestGetScheduledTasks_ListAndSummary(t *testing.T) {
	h := newScheduledTaskHarness(t)

	first := validScheduledTaskInput(h.projectID)
	first.Name = "First"
	firstResult, err := h.api.CreateScheduledTask(first)
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second := validScheduledTaskInput(h.projectID)
	second.Name = "Second"
	second.Recurrence = nil
	secondResult, err := h.api.CreateScheduledTask(second)
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if err := h.api.PinScheduledTask(secondResult.Task.ID, true); err != nil {
		t.Fatalf("pin second: %v", err)
	}

	s1 := time.Now().Add(-2 * time.Hour)
	s2 := s1.Add(time.Hour)
	for _, run := range []session.ScheduledTaskRun{
		{ID: "r1", TaskID: firstResult.Task.ID, StartedAt: s1, Status: session.ScheduledRunFailed, Error: "provider down"},
		{ID: "r2", TaskID: firstResult.Task.ID, SessionID: "sess-a", StartedAt: s2, Status: session.ScheduledRunDispatched},
	} {
		if err := h.sessionStore.SaveScheduledTaskRun(context.Background(), run); err != nil {
			t.Fatalf("SaveScheduledTaskRun: %v", err)
		}
	}

	tasks, err := h.api.GetScheduledTasks(h.projectID)
	if err != nil {
		t.Fatalf("GetScheduledTasks: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(tasks))
	}
	// Pinned first.
	if tasks[0].ID != secondResult.Task.ID || !tasks[0].Pinned {
		t.Fatalf("first row = %s (pinned %v), want the pinned second task", tasks[0].ID, tasks[0].Pinned)
	}
	if tasks[0].Recurrence != nil {
		t.Errorf("second task recurrence = %+v, want nil (one-shot)", tasks[0].Recurrence)
	}
	// The unpinned task carries its ledger summary.
	unpinned := tasks[1]
	if unpinned.ID != firstResult.Task.ID {
		t.Fatalf("second row = %s, want the unpinned first task", unpinned.ID)
	}
	if unpinned.Runs.Total != 2 || unpinned.Runs.Dispatched != 1 || unpinned.Runs.Failed != 1 {
		t.Errorf("runs summary = %+v, want total=2 dispatched=1 failed=1", unpinned.Runs)
	}
	if unpinned.Runs.Last == nil || unpinned.Runs.Last.ID != "r2" || unpinned.Runs.Last.SessionID != "sess-a" {
		t.Errorf("last run = %+v, want r2 dispatched into sess-a", unpinned.Runs.Last)
	}

	// Project scoping: another project reads empty; an empty id is rejected.
	other, err := h.api.projectManager.CreateProject("Other", "")
	if err != nil {
		t.Fatalf("create other project: %v", err)
	}
	otherTasks, err := h.api.GetScheduledTasks(other.ID)
	if err != nil || len(otherTasks) != 0 {
		t.Fatalf("other project tasks = %d, %v; want empty", len(otherTasks), err)
	}
	if _, err := h.api.GetScheduledTasks(""); err == nil {
		t.Fatal("empty project id must fail")
	}
}

// TestListScheduledTaskRuns maps the ledger newest-first.
func TestListScheduledTaskRuns(t *testing.T) {
	h := newScheduledTaskHarness(t)
	result, err := h.api.CreateScheduledTask(validScheduledTaskInput(h.projectID))
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	taskID := result.Task.ID

	s1 := time.Now().Add(-2 * time.Hour)
	for _, run := range []session.ScheduledTaskRun{
		{ID: "old", TaskID: taskID, StartedAt: s1, Status: session.ScheduledRunSkipped, Error: "busy"},
		{ID: "new", TaskID: taskID, SessionID: "sess-r", StartedAt: s1.Add(time.Hour), Status: session.ScheduledRunDispatched},
	} {
		if err := h.sessionStore.SaveScheduledTaskRun(context.Background(), run); err != nil {
			t.Fatalf("SaveScheduledTaskRun: %v", err)
		}
	}

	runs, err := h.api.ListScheduledTaskRuns(taskID)
	if err != nil {
		t.Fatalf("ListScheduledTaskRuns: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "new" || runs[1].ID != "old" {
		t.Fatalf("runs = %+v, want newest-first", runs)
	}
	if runs[0].SessionID != "sess-r" || runs[1].Error != "busy" {
		t.Errorf("run fidelity = %+v", runs)
	}

	if _, err := h.api.ListScheduledTaskRuns("no-such-task"); err != nil || len(runs) != 2 {
		t.Fatalf("unknown task runs = %v (err %v), want an empty list without error", runs, err)
	}
	if _, err := h.api.ListScheduledTaskRuns(""); err == nil {
		t.Fatal("empty task id must fail")
	}
}

// TestRenameAndPinScheduledTask pin the two light mutations: rename
// persists through the full-row upsert, pin flips the ordering flag, and
// both fail closed on missing tasks and empty values.
func TestRenameAndPinScheduledTask(t *testing.T) {
	h := newScheduledTaskHarness(t)
	result, err := h.api.CreateScheduledTask(validScheduledTaskInput(h.projectID))
	if err != nil {
		t.Fatalf("CreateScheduledTask: %v", err)
	}
	taskID := result.Task.ID

	if err := h.api.RenameScheduledTask(taskID, "Renamed report"); err != nil {
		t.Fatalf("RenameScheduledTask: %v", err)
	}
	if row := h.taskRow(t, taskID); row.Name != "Renamed report" {
		t.Errorf("renamed row = %q, want the new name", row.Name)
	}
	if err := h.api.RenameScheduledTask(taskID, "   "); err == nil {
		t.Fatal("empty name must fail")
	}
	if err := h.api.RenameScheduledTask("no-such-task", "x"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("rename of a missing task = %v, want the not-found error", err)
	}

	if err := h.api.PinScheduledTask(taskID, true); err != nil {
		t.Fatalf("PinScheduledTask: %v", err)
	}
	if row := h.taskRow(t, taskID); !row.Pinned {
		t.Error("pinned row must carry the flag")
	}
	if err := h.api.PinScheduledTask("no-such-task", true); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("pin of a missing task = %v, want the not-found error", err)
	}

	// Both mutations announce the change.
	if got := h.countScheduledEvents(); got < 2 {
		t.Errorf("scheduled:changed count = %d, want the rename and pin emissions", got)
	}
}

// TestSuggestScheduledTaskTitle pins the 1-shot title suggestion: without a
// wired LLM generator the truncateTitle fallback heuristic answers (five
// words, capped at 60 runes), and empty text fails closed.
func TestSuggestScheduledTaskTitle(t *testing.T) {
	h := newScheduledTaskHarness(t)

	title, err := h.api.SuggestScheduledTaskTitle("один два три четыре пять шесть семь", "short")
	if err != nil {
		t.Fatalf("SuggestScheduledTaskTitle: %v", err)
	}
	if !strings.HasSuffix(title, "...") {
		t.Errorf("fallback title = %q, want the five-word heuristic's ellipsis", title)
	}

	long := strings.Repeat("слово", 30)
	title, err = h.api.SuggestScheduledTaskTitle(long, "long")
	if err != nil {
		t.Fatalf("SuggestScheduledTaskTitle(long): %v", err)
	}
	runes := []rune(title)
	if len(runes) > 60 {
		t.Errorf("fallback title length = %d runes, want the 60-rune cap", len(runes))
	}

	if _, err := h.api.SuggestScheduledTaskTitle("   ", "empty"); err == nil {
		t.Fatal("empty text must fail")
	}
	if _, err := h.api.SuggestScheduledTaskTitle("text", "   "); err == nil {
		t.Fatal("empty request ID must fail")
	}
}

type scheduledTitleCaller chan context.Context

func (c scheduledTitleCaller) GenerateTitle(ctx context.Context, _ string, _ []string) (string, error) {
	c <- ctx
	<-ctx.Done()
	return "late reply", nil
}

func TestCancelScheduledTaskTitle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := make(scheduledTitleCaller)
		api := &FrontendAPI{app: &Application{titleGen: session.NewTitleGenerator(caller)}, config: &config.Config{}}
		api.config.Timeouts.ServiceLLMRequestTimeout = 7
		api.seedPublished.Store(true)
		start := func(id string) (context.Context, <-chan string) {
			done := make(chan string, 1)
			go func() {
				title, err := api.SuggestScheduledTaskTitle("same message", id)
				if err != nil {
					t.Errorf("suggest %s: %v", id, err)
				}
				done <- title
			}()
			return <-caller, done
		}
		first, firstDone := start("first")
		second, secondDone := start("second")
		defer api.CancelScheduledTaskTitle("second")
		defer api.CancelScheduledTaskTitle("first")
		if deadline, ok := first.Deadline(); !ok || time.Until(deadline) != 7*time.Second {
			t.Fatal("missing configured service deadline")
		}
		if _, err := api.SuggestScheduledTaskTitle("duplicate", "first"); err == nil {
			t.Fatal("duplicate ID replaced an active caller")
		}
		api.CancelScheduledTaskTitle("first")
		if title := <-firstDone; title != "" || first.Err() != context.Canceled {
			t.Fatalf("cancelled title = %q, context = %v", title, first.Err())
		}
		api.CancelScheduledTaskTitle("first")
		if second.Err() != nil {
			t.Fatal("cancelled another dialog")
		}
		api.CancelScheduledTaskTitle("second")
		if title := <-secondDone; title != "" || second.Err() != context.Canceled {
			t.Fatalf("second title = %q, context = %v", title, second.Err())
		}
		if _, ok := api.scheduledTitleCancels.Load("first"); ok {
			t.Fatal("finished request is still registered")
		}
	})
}
