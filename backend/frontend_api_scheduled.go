package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
)

// RPC surface of the scheduled-task feature: the CRUD the schedule dialog
// and the task list consume, plus the one-shot title suggestion. The
// trigger engine (backend/scheduledtasks, wired in
// scheduledtasks_bridge.go) fires the persisted rows; this layer owns
// task AUTHORING — validation, the attachment freeze, and the sanitized
// DTO views. See specs/contracts/desktop-frontend.md (Scheduled Tasks).

// ScheduledTaskRecurrenceDTO is the schedule wire form — the mirror of the
// engine's recurrence blob. A nil DTO (or an empty Kind) is a one-shot: the
// task fires once at next_run_at and is then removed.
type ScheduledTaskRecurrenceDTO struct {
	Kind       string `json:"kind"`                   // "" | daily | weekly | monthly
	Interval   *int   `json:"interval,omitempty"`     // nil defaults to 1; explicit zero is invalid.
	Time       string `json:"time,omitempty"`         // "HH:MM", 24-hour local wall-clock
	Weekdays   []int  `json:"weekdays,omitempty"`     // weekly: 0=Sunday..6=Saturday
	DayOfMonth int    `json:"day_of_month,omitempty"` // monthly: 1..31, clamped to the month
}

// ScheduledTaskWorkspaceDTO is the frozen send-time workspace choice
// (ADR-091) — applied only to sessions a firing creates.
type ScheduledTaskWorkspaceDTO struct {
	Branch       string `json:"branch"`
	CreateBranch bool   `json:"create_branch"`
	StartPoint   string `json:"start_point"`
}

// ScheduledTaskWorkDirDTO is one frozen session-scoped auxiliary working
// directory, inserted into the firing's target session best-effort.
type ScheduledTaskWorkDirDTO struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

// ScheduledTaskAttachmentDTO is one frozen attachment chip — metadata only:
// the converted markdown and the image base64 never cross the RPC boundary
// (they live in the params blob the engine replays).
type ScheduledTaskAttachmentDTO struct {
	ID           string `json:"id"`
	OriginalName string `json:"original_name"`
	Format       string `json:"format"` // document extension or image media subtype
	IsImage      bool   `json:"is_image"`
	SizeBytes    int64  `json:"size_bytes"`
	Thumbnail    string `json:"thumbnail,omitempty"` // JPEG data URI for image chips
}

// ScheduledTaskParamsDTO is the sanitized view of the frozen send bundle:
// everything the edit dialog needs to round-trip the task EXCEPT the frozen
// content (attachments appear as ID-carrying chips; the update keeps them
// by ID through KeepAttachmentIDs).
type ScheduledTaskParamsDTO struct {
	ActiveSkills     []string                     `json:"active_skills"`
	ActiveAgents     []string                     `json:"active_agents"`
	ActiveMCPServers []string                     `json:"active_mcp_servers"`
	ModelOverride    string                       `json:"model_override"`
	ReasoningEffort  string                       `json:"reasoning_effort"`
	Workspace        *ScheduledTaskWorkspaceDTO   `json:"workspace,omitempty"`
	WorkDirs         []ScheduledTaskWorkDirDTO    `json:"workdirs"`
	Attachments      []ScheduledTaskAttachmentDTO `json:"attachments"`
}

// ScheduledTaskRunDTO is one dispatch-attempt ledger row.
type ScheduledTaskRunDTO struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	SessionID string    `json:"session_id"`
	StartedAt time.Time `json:"started_at"`
	Status    string    `json:"status"` // dispatched | failed | skipped
	Error     string    `json:"error,omitempty"`
}

// ScheduledTaskRunSummaryDTO aggregates a task's run ledger for the list
// card: attempt counts by terminal status plus the newest attempt.
type ScheduledTaskRunSummaryDTO struct {
	Total      int                  `json:"total"`
	Dispatched int                  `json:"dispatched"`
	Failed     int                  `json:"failed"`
	Skipped    int                  `json:"skipped"`
	Last       *ScheduledTaskRunDTO `json:"last,omitempty"`
}

// ScheduledTaskDTO is one task of GetScheduledTasks.
type ScheduledTaskDTO struct {
	ID            string                      `json:"id"`
	ProjectID     string                      `json:"project_id"`
	Name          string                      `json:"name"`
	MessageText   string                      `json:"message_text"`
	NextRunAt     *time.Time                  `json:"next_run_at,omitempty"` // nil = not scheduled (parked)
	Recurrence    *ScheduledTaskRecurrenceDTO `json:"recurrence,omitempty"`  // nil = one-shot
	SingleSession bool                        `json:"single_session"`
	Pinned        bool                        `json:"pinned"`
	CreatedAt     time.Time                   `json:"created_at"`
	LastRunAt     *time.Time                  `json:"last_run_at,omitempty"`
	Runs          ScheduledTaskRunSummaryDTO  `json:"runs"`
	Params        ScheduledTaskParamsDTO      `json:"params"`
}

// ScheduledTaskInput is the create/update payload: the task's schedule and
// frozen send. NextRunAt is RFC3339 and names the FIRST firing (the UI
// derives it from the schedule); the recurrence fields carry the cadence.
// Attachments freeze from three sources, merged ID-deduped: the retained
// set (update: KeepAttachmentIDs of the existing frozen attachments), the
// origin session's pending snapshot (OriginSessionID), and NewAttachmentPaths
// converted at save time.
type ScheduledTaskInput struct {
	ProjectID     string                      `json:"project_id"`
	Name          string                      `json:"name"` // empty = derived from the message
	MessageText   string                      `json:"message_text"`
	NextRunAt     string                      `json:"next_run_at"`
	Recurrence    *ScheduledTaskRecurrenceDTO `json:"recurrence"` // nil/empty kind = one-shot
	SingleSession bool                        `json:"single_session"`

	ActiveSkills     []string                   `json:"active_skills"`
	ActiveAgents     []string                   `json:"active_agents"`
	ActiveMCPServers []string                   `json:"active_mcp_servers"`
	ModelOverride    string                     `json:"model_override"`
	ReasoningEffort  string                     `json:"reasoning_effort"`
	Workspace        *ScheduledTaskWorkspaceDTO `json:"workspace"`
	WorkDirs         []ScheduledTaskWorkDirDTO  `json:"workdirs"`

	KeepAttachmentIDs  []string `json:"keep_attachment_ids,omitempty"`
	OriginSessionID    string   `json:"origin_session_id,omitempty"`
	NewAttachmentPaths []string `json:"new_attachment_paths,omitempty"`
}

// ScheduledTaskSaveResult is the create/update return: the persisted task
// (list-card view) plus the per-file attachment-freeze failures — partial
// success by design (the AttachFiles contract: a failed pick never blocks
// the others; the UI surfaces the failures and the task stands with the
// successfully frozen set).
type ScheduledTaskSaveResult struct {
	Task              ScheduledTaskDTO            `json:"task"`
	FailedAttachments []session.AttachmentFailure `json:"failed_attachments,omitempty"`
}

// CreateScheduledTask freezes the send and persists it before copying images.
func (f *FrontendAPI) CreateScheduledTask(in ScheduledTaskInput) (ScheduledTaskSaveResult, error) {
	f.seedAcquire()
	if f.store == nil {
		return ScheduledTaskSaveResult{}, errors.New("session store not initialized")
	}

	projectID, err := f.requireScheduledTaskProject(in.ProjectID)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	message, err := f.scheduledTaskMessage(&in)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	recurrence, nextRun, err := parseScheduledTaskSchedule(&in, time.Now())
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}

	taskID := uuid.NewString()
	frozen, failures, err := f.freezeScheduledTaskAttachments(&in, session.FrozenAttachments{})
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	params, err := buildScheduledTaskParams(&in, frozen)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}

	task := session.ScheduledTask{
		ID:            taskID,
		ProjectID:     projectID,
		Name:          scheduledTaskName(in.Name, message),
		MessageText:   message,
		NextRunAt:     &nextRun,
		Recurrence:    recurrence,
		SingleSession: in.SingleSession,
		Params:        params,
		CreatedAt:     time.Now(),
	}

	if err := f.saveScheduledTaskWithImages(task, frozen.Images, f.store.SaveScheduledTask); err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	f.emitScheduledChanged()

	dto := f.scheduledTaskDTO(task, session.ScheduledTaskRunSummary{})
	return ScheduledTaskSaveResult{Task: dto, FailedAttachments: failures}, nil
}

// UpdateScheduledTask replaces the frozen send and schedule without resurrecting
// a one-shot deleted during conversion (specs/domains/scheduled-tasks.md).
func (f *FrontendAPI) UpdateScheduledTask(taskID string, in ScheduledTaskInput) (ScheduledTaskSaveResult, error) {
	f.seedAcquire()
	if f.store == nil {
		return ScheduledTaskSaveResult{}, errors.New("session store not initialized")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ScheduledTaskSaveResult{}, errors.New("scheduled task id is empty")
	}

	ctx, cancel := f.storeOpCtx()
	existing, err := f.store.LoadScheduledTask(ctx, taskID)
	cancel()
	if err != nil {
		return ScheduledTaskSaveResult{}, fmt.Errorf("load scheduled task: %w", err)
	}
	if existing == nil {
		return ScheduledTaskSaveResult{}, fmt.Errorf("scheduled task %q not found", taskID)
	}

	in.ProjectID = strings.TrimSpace(in.ProjectID)
	if in.ProjectID == "" {
		in.ProjectID = existing.ProjectID
	}
	if in.ProjectID != existing.ProjectID {
		return ScheduledTaskSaveResult{}, errors.New("scheduled task project is immutable")
	}

	message, err := f.scheduledTaskMessage(&in)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	recurrence, nextRun, err := parseScheduledTaskSchedule(&in, time.Now())
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}

	retained := retainedScheduledAttachments(f, *existing, in.KeepAttachmentIDs)
	frozen, failures, err := f.freezeScheduledTaskAttachments(&in, retained)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	params, err := buildScheduledTaskParams(&in, frozen)
	if err != nil {
		return ScheduledTaskSaveResult{}, err
	}

	task := *existing
	task.Name = scheduledTaskName(in.Name, message)
	task.MessageText = message
	task.NextRunAt = &nextRun
	task.Recurrence = recurrence
	task.SingleSession = in.SingleSession
	task.Params = params

	if err := f.saveScheduledTaskWithImages(task, frozen.Images, f.store.UpdateScheduledTaskRow); err != nil {
		return ScheduledTaskSaveResult{}, err
	}
	f.emitScheduledChanged()

	ctx, cancel = f.storeOpCtx()
	defer cancel()
	dto := f.scheduledTaskDTO(task, f.scheduledTaskRunSummary(ctx, taskID))
	return ScheduledTaskSaveResult{Task: dto, FailedAttachments: failures}, nil
}

func (f *FrontendAPI) saveScheduledTaskWithImages(task session.ScheduledTask, images []session.ImageSeed, save func(context.Context, session.ScheduledTask) error) error {
	f.scheduledImagesMu.Lock()
	defer f.scheduledImagesMu.Unlock()

	ctx, cancel := f.storeOpCtx()
	err := save(ctx, task)
	cancel()
	if err != nil {
		return fmt.Errorf("failed to save scheduled task: %w", err)
	}
	if len(images) == 0 {
		f.removeScheduledTaskDirLocked(task.ProjectID, task.ID)
		return nil
	}
	// Freezing a nonempty image set requires a manager.
	f.appCell().Manager().ReconcileFrozenImageDir(images, config.ProjectScheduledDir(f.agentDir, task.ProjectID, task.ID))
	return nil
}

func (f *FrontendAPI) removeScheduledTaskDir(projectID, taskID string) {
	f.scheduledImagesMu.Lock()
	defer f.scheduledImagesMu.Unlock()
	f.removeScheduledTaskDirLocked(projectID, taskID)
}

func (f *FrontendAPI) removeScheduledTaskDirLocked(projectID, taskID string) {
	dir := config.ProjectScheduledDir(f.agentDir, projectID, taskID)
	if rmErr := os.RemoveAll(dir); rmErr != nil && !os.IsNotExist(rmErr) {
		f.log().Warn("failed to remove scheduled task attachments dir", "path", dir, "error", rmErr)
	}
}

// DeleteScheduledTask removes the task and runs, then sweeps frozen attachments best-effort.
func (f *FrontendAPI) DeleteScheduledTask(taskID string) error {
	f.seedAcquire()
	if f.store == nil {
		return errors.New("session store not initialized")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("scheduled task id is empty")
	}

	ctx, cancel := f.storeOpCtx()
	task, err := f.store.LoadScheduledTask(ctx, taskID)
	cancel()
	if err != nil {
		return fmt.Errorf("load scheduled task: %w", err)
	}
	if task == nil {
		return fmt.Errorf("scheduled task %q not found", taskID)
	}

	ctx, cancel = f.storeOpCtx()
	defer cancel()
	if err := f.store.DeleteScheduledTask(ctx, taskID); err != nil {
		return fmt.Errorf("delete scheduled task: %w", err)
	}

	f.removeScheduledTaskDir(task.ProjectID, task.ID)
	f.emitScheduledChanged()
	return nil
}

// GetScheduledTasks returns the project's tasks (pinned first, soonest
// firing first — the store's list order) with each task's run-ledger
// summary and the sanitized params view. An unknown project yields an
// empty list, matching the project-scoped reads' contract.
func (f *FrontendAPI) GetScheduledTasks(projectID string) ([]ScheduledTaskDTO, error) {
	f.seedAcquire()
	if f.store == nil {
		return nil, errors.New("session store not initialized")
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, errors.New("project id is empty")
	}

	ctx, cancel := f.storeOpCtx()
	defer cancel()
	tasks, err := f.store.ListScheduledTasksByProject(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("failed to list scheduled tasks: %w", err)
	}

	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	summaries, err := f.store.ListScheduledTaskRunSummaries(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to summarize scheduled task runs: %w", err)
	}

	out := make([]ScheduledTaskDTO, 0, len(tasks))
	for _, task := range tasks {
		summary := summaries[task.ID] // absent = zero summary (never ran)
		out = append(out, f.scheduledTaskDTO(task, summary))
	}
	return out, nil
}

// ListScheduledTaskRuns returns one task's dispatch ledger, newest first.
func (f *FrontendAPI) ListScheduledTaskRuns(taskID string) ([]ScheduledTaskRunDTO, error) {
	f.seedAcquire()
	if f.store == nil {
		return nil, errors.New("session store not initialized")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("scheduled task id is empty")
	}

	ctx, cancel := f.storeOpCtx()
	defer cancel()
	runs, err := f.store.ListScheduledTaskRuns(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to list scheduled task runs: %w", err)
	}
	out := make([]ScheduledTaskRunDTO, 0, len(runs))
	for _, run := range runs {
		out = append(out, scheduledTaskRunDTO(run))
	}
	return out, nil
}

// RenameScheduledTask renames a task through the store's targeted
// single-column write — it can neither resurrect an engine-deleted row nor
// touch the firing bookkeeping (the SetScheduledTaskPinned shape). Sessions
// already spawned keep their names; only firings after the rename spawn
// newly named sessions.
func (f *FrontendAPI) RenameScheduledTask(taskID, name string) error {
	f.seedAcquire()
	if f.store == nil {
		return errors.New("session store not initialized")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("scheduled task id is empty")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("scheduled task name is empty")
	}

	ctx, cancel := f.storeOpCtx()
	defer cancel()
	if err := f.store.RenameScheduledTask(ctx, taskID, name); err != nil {
		return fmt.Errorf("failed to rename scheduled task: %w", err)
	}
	f.emitScheduledChanged()
	return nil
}

// PinScheduledTask flips the list-ordering flag (pinned tasks sort first).
func (f *FrontendAPI) PinScheduledTask(taskID string, pinned bool) error {
	f.seedAcquire()
	if f.store == nil {
		return errors.New("session store not initialized")
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("scheduled task id is empty")
	}

	ctx, cancel := f.storeOpCtx()
	defer cancel()
	task, err := f.store.LoadScheduledTask(ctx, taskID)
	if err != nil {
		return fmt.Errorf("load scheduled task: %w", err)
	}
	if task == nil {
		return fmt.Errorf("scheduled task %q not found", taskID)
	}

	if err := f.store.SetScheduledTaskPinned(ctx, taskID, pinned); err != nil {
		return fmt.Errorf("failed to pin scheduled task: %w", err)
	}
	f.emitScheduledChanged()
	return nil
}

// SuggestScheduledTaskTitle uses the session title service, not the chat budget.
func (f *FrontendAPI) SuggestScheduledTaskTitle(text, requestID string) (string, error) {
	f.seedAcquire()
	if strings.TrimSpace(requestID) == "" {
		return "", errors.New("title request ID is required")
	}
	ctx, cancel := context.WithTimeout(f.ctx(), f.serviceLLMTimeout())
	defer cancel()
	if _, loaded := f.scheduledTitleCancels.LoadOrStore(requestID, cancel); loaded {
		return "", errors.New("title request already in progress")
	}
	defer f.scheduledTitleCancels.Delete(requestID)

	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("message text is empty")
	}

	gen := session.NewTitleGenerator(nil) // fallback-only (truncateTitle heuristic)
	if app := f.appCell(); app != nil && app.TitleGenerator() != nil {
		gen = app.TitleGenerator()
	}
	title := gen.Generate(ctx, text, nil)
	if errors.Is(ctx.Err(), context.Canceled) {
		return "", nil // Discard even the fallback on explicit cancellation.
	}
	if title == "" {
		return "", errors.New("no title could be suggested")
	}
	return title, nil
}

func (f *FrontendAPI) CancelScheduledTaskTitle(requestID string) {
	value, _ := f.scheduledTitleCancels.Load(requestID)
	if cancel, ok := value.(context.CancelFunc); ok {
		cancel()
	}
}

// --- shared save-path helpers ----------------------------------------------

// requireScheduledTaskProject validates the task's project: non-empty and
// resolvable through the project manager (the No Project row included — a
// CHAT task is authored like any other). Fail-closed before any freeze
// work happens.
func (f *FrontendAPI) requireScheduledTaskProject(projectID string) (string, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return "", errors.New("scheduled task project is required")
	}
	if f.projectManager == nil {
		return "", errors.New("project manager not initialized")
	}
	proj, err := f.projectManager.GetProject(projectID)
	if err != nil {
		return "", fmt.Errorf("load project: %w", err)
	}
	if proj == nil {
		return "", fmt.Errorf("project %q not found", projectID)
	}
	return projectID, nil
}

// Normalize the exact mention lists that buildScheduledTaskParams will freeze.
func (f *FrontendAPI) scheduledTaskMessage(in *ScheduledTaskInput) (string, error) {
	message := strings.TrimSpace(in.MessageText)
	in.ActiveSkills = trimScheduledMentions(in.ActiveSkills)
	in.ActiveAgents = trimScheduledMentions(in.ActiveAgents)
	in.ActiveMCPServers = trimScheduledMentions(in.ActiveMCPServers)
	return message, f.validateScheduledMessage(message, in.ActiveSkills, in.ActiveAgents, in.ActiveMCPServers)
}

func (f *FrontendAPI) validateScheduledMessage(text string, skills, agents, servers []string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("scheduled task message is empty")
	}
	if _, _, _, isGoal := f.resolveGoalPrefix(text, skills, agents, servers); isGoal {
		return errors.New("scheduled tasks cannot start goal mode — remove the /goal command")
	}
	return nil
}

// scheduledTaskName resolves the task's name: the trimmed input, or — when
// the user left it empty — the TitleGenerator fallback heuristic over the
// message (no LLM call: the nil-caller generator's fallback path).
func scheduledTaskName(name, message string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	return session.NewTitleGenerator(nil).Generate(context.Background(), message, nil)
}

// parseScheduledTaskSchedule validates the input's schedule fields
// fail-closed and returns the persisted recurrence blob (nil for a
// one-shot) plus the first firing time: the next run must be present and
// RFC3339-parseable; a one-shot must not carry schedule fields; a
// recurring kind must survive ParseRecurrence's validation (unknown kind,
// malformed or out-of-range time, weekly without weekdays, weekday out of
// 0..6, day-of-month out of 1..31). A first firing not strictly in the
// future is rejected — the engine's catch-up semantics would fire it
// immediately.
func parseScheduledTaskSchedule(in *ScheduledTaskInput, now time.Time) (json.RawMessage, time.Time, error) {
	nextRun, err := time.Parse(time.RFC3339, strings.TrimSpace(in.NextRunAt))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("scheduled task next run time must be RFC3339: %w", err)
	}
	if !nextRun.After(now) {
		return nil, time.Time{}, errors.New("scheduled task next run time must be in the future")
	}

	if in.Recurrence == nil || strings.TrimSpace(in.Recurrence.Kind) == "" {
		if in.Recurrence != nil && (in.Recurrence.Time != "" || in.Recurrence.Interval != nil ||
			len(in.Recurrence.Weekdays) > 0 || in.Recurrence.DayOfMonth != 0) {
			return nil, time.Time{}, errors.New("a one-shot scheduled task must not carry schedule fields")
		}
		return nil, nextRun, nil
	}

	blob, err := json.Marshal(in.Recurrence)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("encode recurrence: %w", err)
	}
	if _, err := scheduledtasks.ParseRecurrence(blob); err != nil {
		return nil, time.Time{}, err
	}
	return blob, nextRun, nil
}

func (f *FrontendAPI) freezeScheduledTaskAttachments(in *ScheduledTaskInput, retained session.FrozenAttachments) (session.FrozenAttachments, []session.AttachmentFailure, error) {
	if in.OriginSessionID == "" && len(in.NewAttachmentPaths) == 0 &&
		len(retained.Docs) == 0 && len(retained.Images) == 0 {
		return session.FrozenAttachments{}, nil, nil
	}
	app := f.appCell()
	if app == nil || app.Manager() == nil {
		return session.FrozenAttachments{}, nil, errors.New("session manager not initialized")
	}
	frozen, failures := app.Manager().FreezeScheduledTaskAttachments(f.ctx(), retained, in.OriginSessionID, in.NewAttachmentPaths)
	return frozen, failures, nil
}

// retainedScheduledAttachments filters a task's existing frozen attachments
// down to the update's keep-list (docs and images by ID). An unreadable
// params blob degrades to an empty retained set with a warning — the update
// then rebuilds the params cleanly instead of failing on corrupt input.
func retainedScheduledAttachments(f *FrontendAPI, task session.ScheduledTask, keepIDs []string) session.FrozenAttachments {
	keep := make(map[string]bool, len(keepIDs))
	for _, id := range keepIDs {
		keep[id] = true
	}
	var retained session.FrozenAttachments
	if len(task.Params) == 0 {
		return retained
	}
	send, err := scheduledtasks.ParseFrozenSend(task.Params)
	if err != nil {
		f.log().Warn("scheduled task params blob unreadable; rebuilding the frozen set",
			"task_id", task.ID, "error", err)
		return retained
	}
	for _, doc := range send.Attachments {
		if keep[doc.ID] {
			retained.Docs = append(retained.Docs, doc)
		}
	}
	for _, img := range send.Images {
		if keep[img.ID] {
			retained.Images = append(retained.Images, img)
		}
	}
	return retained
}

// buildScheduledTaskParams encodes the frozen send bundle into the params
// blob; a fully empty bundle (a bare message) stores no blob at all.
func buildScheduledTaskParams(in *ScheduledTaskInput, frozen session.FrozenAttachments) (json.RawMessage, error) {
	send := scheduledtasks.FrozenSend{
		ActiveSkills:     in.ActiveSkills,
		ActiveAgents:     in.ActiveAgents,
		ActiveMCPServers: in.ActiveMCPServers,
		ModelOverride:    strings.TrimSpace(in.ModelOverride),
		ReasoningEffort:  strings.TrimSpace(in.ReasoningEffort),
		Attachments:      frozen.Docs,
		Images:           frozen.Images,
	}
	if in.Workspace != nil {
		send.Workspace = &scheduledtasks.FrozenWorkspace{
			Branch:       in.Workspace.Branch,
			CreateBranch: in.Workspace.CreateBranch,
			StartPoint:   in.Workspace.StartPoint,
		}
	}
	if len(in.WorkDirs) > 0 {
		send.WorkDirs = make([]scheduledtasks.FrozenWorkDir, 0, len(in.WorkDirs))
		for _, wd := range in.WorkDirs {
			send.WorkDirs = append(send.WorkDirs, scheduledtasks.FrozenWorkDir{
				Path:        wd.Path,
				Description: wd.Description,
			})
		}
	}

	if frozenSendEmpty(send) {
		return nil, nil
	}
	blob, err := json.Marshal(send)
	if err != nil {
		return nil, fmt.Errorf("encode frozen send params: %w", err)
	}
	return blob, nil
}

// frozenSendEmpty reports whether the bundle carries nothing worth a blob.
func frozenSendEmpty(send scheduledtasks.FrozenSend) bool {
	return send.Workspace == nil && len(send.WorkDirs) == 0 &&
		len(send.Attachments) == 0 && len(send.Images) == 0 &&
		len(send.ActiveSkills) == 0 && len(send.ActiveAgents) == 0 &&
		len(send.ActiveMCPServers) == 0 &&
		send.ModelOverride == "" && send.ReasoningEffort == ""
}

// trimScheduledMentions normalizes a mention list: trimmed entries, empty
// ones dropped, nil when nothing survives.
func trimScheduledMentions(list []string) []string {
	var out []string
	for _, item := range list {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// --- DTO assembly -----------------------------------------------------------

// scheduledTaskDTO maps one task row plus its run summary to the list-card
// view. Unreadable blobs (recurrence, params) degrade to their empty views
// with a warning — the row stays visible; an edit rebuilds the blobs.
func (f *FrontendAPI) scheduledTaskDTO(task session.ScheduledTask, summary session.ScheduledTaskRunSummary) ScheduledTaskDTO {
	dto := ScheduledTaskDTO{
		ID:            task.ID,
		ProjectID:     task.ProjectID,
		Name:          task.Name,
		MessageText:   task.MessageText,
		NextRunAt:     task.NextRunAt,
		SingleSession: task.SingleSession,
		Pinned:        task.Pinned,
		CreatedAt:     task.CreatedAt,
		LastRunAt:     task.LastRunAt,
		Runs:          scheduledTaskRunSummaryDTO(summary),
	}
	if rec, err := scheduledtasks.ParseRecurrence(task.Recurrence); err != nil {
		f.log().Warn("scheduled task recurrence blob unreadable", "task_id", task.ID, "error", err)
	} else {
		dto.Recurrence = scheduledTaskRecurrenceDTO(rec)
	}
	if send, err := scheduledtasks.ParseFrozenSend(task.Params); err != nil {
		f.log().Warn("scheduled task params blob unreadable", "task_id", task.ID, "error", err)
	} else {
		dto.Params = scheduledTaskParamsDTO(send)
	}
	return dto
}

// scheduledTaskRunSummary loads one task's ledger aggregation; a read
// failure degrades to the zero summary (the list stays usable).
func (f *FrontendAPI) scheduledTaskRunSummary(ctx context.Context, taskID string) session.ScheduledTaskRunSummary {
	summaries, err := f.store.ListScheduledTaskRunSummaries(ctx, []string{taskID})
	if err != nil {
		f.log().Warn("scheduled task run summary unavailable", "task_id", taskID, "error", err)
		return session.ScheduledTaskRunSummary{}
	}
	return summaries[taskID]
}

// scheduledTaskRecurrenceDTO mirrors the engine's recurrence into the wire
// form; a non-recurring schedule maps to nil (one-shot).
func scheduledTaskRecurrenceDTO(rec scheduledtasks.Recurrence) *ScheduledTaskRecurrenceDTO {
	if !rec.Recurring() {
		return nil
	}
	return &ScheduledTaskRecurrenceDTO{
		Kind:       string(rec.Kind),
		Interval:   &rec.Interval,
		Time:       rec.TimeOfDay,
		Weekdays:   rec.Weekdays,
		DayOfMonth: rec.DayOfMonth,
	}
}

// scheduledTaskParamsDTO builds the sanitized params view: mentions, model
// pins, the workspace choice, workdirs, and the frozen attachments as
// ID-carrying chips (documents first, then images, with thumbnails).
func scheduledTaskParamsDTO(send scheduledtasks.FrozenSend) ScheduledTaskParamsDTO {
	dto := ScheduledTaskParamsDTO{
		ActiveSkills:     nonNilStrings(send.ActiveSkills),
		ActiveAgents:     nonNilStrings(send.ActiveAgents),
		ActiveMCPServers: nonNilStrings(send.ActiveMCPServers),
		ModelOverride:    send.ModelOverride,
		ReasoningEffort:  send.ReasoningEffort,
		WorkDirs:         make([]ScheduledTaskWorkDirDTO, 0, len(send.WorkDirs)),
		Attachments:      make([]ScheduledTaskAttachmentDTO, 0, len(send.Attachments)+len(send.Images)),
	}
	if send.Workspace != nil {
		dto.Workspace = &ScheduledTaskWorkspaceDTO{
			Branch:       send.Workspace.Branch,
			CreateBranch: send.Workspace.CreateBranch,
			StartPoint:   send.Workspace.StartPoint,
		}
	}
	for _, wd := range send.WorkDirs {
		dto.WorkDirs = append(dto.WorkDirs, ScheduledTaskWorkDirDTO{
			Path:        wd.Path,
			Description: wd.Description,
		})
	}
	for _, doc := range send.Attachments {
		dto.Attachments = append(dto.Attachments, ScheduledTaskAttachmentDTO{
			ID:           doc.ID,
			OriginalName: doc.OriginalName,
			Format:       doc.Format,
			SizeBytes:    doc.SizeBytes,
		})
	}
	for _, img := range send.Images {
		dto.Attachments = append(dto.Attachments, ScheduledTaskAttachmentDTO{
			ID:           img.ID,
			OriginalName: img.OriginalName,
			Format:       strings.TrimPrefix(img.MediaType, "image/"),
			IsImage:      true,
			SizeBytes:    img.SizeBytes,
			Thumbnail:    img.ThumbnailB64,
		})
	}
	return dto
}

// scheduledTaskRunSummaryDTO maps the store's ledger aggregation.
func scheduledTaskRunSummaryDTO(summary session.ScheduledTaskRunSummary) ScheduledTaskRunSummaryDTO {
	dto := ScheduledTaskRunSummaryDTO{
		Total:      summary.Total,
		Dispatched: summary.Dispatched,
		Failed:     summary.Failed,
		Skipped:    summary.Skipped,
	}
	if summary.Last != nil {
		last := scheduledTaskRunDTO(*summary.Last)
		dto.Last = &last
	}
	return dto
}

// scheduledTaskRunDTO maps one ledger row.
func scheduledTaskRunDTO(run session.ScheduledTaskRun) ScheduledTaskRunDTO {
	return ScheduledTaskRunDTO{
		ID:        run.ID,
		TaskID:    run.TaskID,
		SessionID: run.SessionID,
		StartedAt: run.StartedAt,
		Status:    run.Status,
		Error:     run.Error,
	}
}
