import { useState, useMemo, useCallback } from "react";
import { cn } from "@/lib/utils";
import { useSessionStore } from "@/stores/sessionStore";
import { useProjectStore } from "@/stores/projectStore";
import { useExperimentalStore } from "@/stores/experimentalStore";
import {
  useActiveScheduledTaskId,
  useScheduledStore,
  useScheduledTasks,
} from "@/stores/scheduledStore";
import { Input } from "@/components/ui/input";
import { ChevronDown, ChevronRight, FileUp, Plus, Search } from "lucide-react";
import { useSessionActions } from "@/hooks/useSessionActions";
import { useScheduledTaskActions } from "@/hooks/useScheduledTaskActions";
import { SessionItem, type SessionItemSummary } from "./SessionListItem";
import { ScheduledTaskRow } from "./ScheduledTaskRow";
import { ScheduledTasksStatus } from "./ScheduledTasksStatus";
import type { ScheduledTaskInfo } from "@/types/models";
import { SessionActionConfirmDialog } from "./SessionActionConfirmDialog";
import { SessionDeleteBlockedDialog } from "./SessionDeleteBlockedDialog";
import { SessionExportDialog } from "./SessionExportDialog";
import { SessionImportDialog } from "./SessionImportDialog";
import { PromoteSessionDialog } from "./PromoteSessionDialog";

/**
 * Flat, scrollable session list — used in CHAT (No Project) mode.
 *
 * Layout (top → bottom):
 *   1. Header row: title + "New Session" button.
 *   2. Inline create error (when present).
 *   3. Search box (appears once total sessions ≥ 5).
 *   4. Scrollable region: active sessions, then the collapsible SCHEDULED
 *      section (the project's scheduled tasks — expanded by default, above
 *      the archive), then the collapsible Archived group.
 *
 * While `sessions === null` (the store's "not yet loaded" sentinel — initial
 * value and `resetForProjectSwitch`) the region renders skeleton rows instead
 * of the empty-state text, so the list never flashes "No sessions yet" before
 * the real list arrives.
 *
 * Rename is rendered inline: the row swaps to an input for the session being
 * renamed. The outer scroll region keeps the list within the half-height slot
 * allocated by the sidebar's vertical split.
 */
export function SessionList() {
  const sessions = useSessionStore((s) => s.sessions);
  const activeSessionId = useSessionStore((s) => s.activeSessionId);
  const selectSession = useSessionStore((s) => s.selectSession);

  const {
    createError,
    renamingId,
    renameValue,
    setRenameValue,
    renameRef,
    startRename,
    commitRename,
    cancelRename,
    handleNewSession,
    handleDelete,
    handleArchive,
    handlePin,
    handleFork,
    pendingAction,
    confirmPendingAction,
    cancelPendingAction,
    blockedAction,
    blockedActionError,
    confirmBlockedAction,
    cancelBlockedAction,
  } = useSessionActions();

  const [search, setSearch] = useState("");
  // Archived sessions are collapsed by default; the header shows the count and
  // expands on click.
  const [archivedCollapsed, setArchivedCollapsed] = useState(true);
  // The SCHEDULED section starts EXPANDED (unlike the archive): the tasks
  // are the actionable half of the list — a collapsed-by-default section
  // would hide every next firing behind a click.
  const [scheduledCollapsed, setScheduledCollapsed] = useState(false);
  // "Promote to project" target: the CHAT session being turned into a CODE
  // project. Keyed by session id in the dialog so the pre-filled name state
  // resets per target.
  const [promoteTarget, setPromoteTarget] = useState<SessionItemSummary | null>(null);

  // Experimental export/import surfaces (ADR-143): the per-row Export action,
  // the header's Import entry and both dialogs render only while the gate is
  // on — the CHAT counterpart of the SessionSelector wiring. Import is fixed
  // to the No Project target: this list only exists in CHAT mode, and the
  // archive lands there instead of offering choose-or-create.
  const experimentalEnabled = useExperimentalStore((s) => s.enabled);
  const projects = useProjectStore((s) => s.projects);
  const noProjectId = useMemo(() => projects?.find((p) => p.is_no_project)?.id ?? null, [projects]);
  const [exportTarget, setExportTarget] = useState<SessionItemSummary | null>(null);
  const [importOpen, setImportOpen] = useState(false);

  const activeSessionsList = useMemo(() => (sessions ?? []).filter((s) => !s.archived), [sessions]);
  const archivedList = useMemo(() => (sessions ?? []).filter((s) => s.archived), [sessions]);

  // --- Scheduled tasks (the SCHEDULED section above the archive) ---
  // The loaded list of the ACTIVE project — No Project included (CHAT tasks
  // are authored like any other). Selecting a task opens its detail view and
  // deselects the active session (the store's mutual exclusion); Pin/Rename/
  // Delete go through the RPC wrappers and refresh through the backend's
  // scheduled:changed event — never a local echo.
  const scheduledTasks = useScheduledTasks();
  const activeScheduledTaskId = useActiveScheduledTaskId();
  const selectScheduledTask = useScheduledStore((s) => s.selectScheduledTask);
  const scheduledActions = useScheduledTaskActions();

  const totalCount = activeSessionsList.length + archivedList.length;
  const showSearch = totalCount >= 5;

  const filterFn = useCallback(
    (name: string) => {
      if (!search) return true;
      return name.toLowerCase().includes(search.toLowerCase());
    },
    [search],
  );

  const visibleActive = activeSessionsList.filter((s) => filterFn(s.name));
  const visibleArchived = archivedList.filter((s) => filterFn(s.name));
  const visibleScheduled = scheduledTasks.filter((t) => filterFn(t.name));

  const renderScheduledItem = (task: ScheduledTaskInfo) => (
    <ScheduledTaskRow
      key={task.id}
      variant="flat"
      task={task}
      isActive={task.id === activeScheduledTaskId}
      onSelect={() => selectScheduledTask(task.id)}
      onPin={() => void scheduledActions.handlePin(task.id, task.pinned)}
      onRename={() => scheduledActions.startRename(task.id, task.name)}
      onDelete={() => void scheduledActions.handleDelete(task.id)}
      rename={{
        isRenaming: scheduledActions.renamingTaskId === task.id,
        renameValue: scheduledActions.renameValue,
        onRenameChange: scheduledActions.setRenameValue,
        onRenameCommit: scheduledActions.commitRename,
        onRenameCancel: scheduledActions.cancelRename,
        renameRef: scheduledActions.renameRef,
      }}
    />
  );

  const renderItem = (session: SessionItemSummary) => {
    // Inline rename: the row is replaced by an input for the targeted session.
    if (renamingId === session.id) {
      return (
        <div key={session.id} className="px-1 py-0.5">
          <Input
            ref={renameRef}
            value={renameValue}
            onChange={(e) => setRenameValue(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") commitRename();
              if (e.key === "Escape") cancelRename();
            }}
            onBlur={commitRename}
            className="h-7 text-sm"
          />
        </div>
      );
    }
    return (
      <SessionItem
        key={session.id}
        variant="flat"
        session={session}
        isActive={session.id === activeSessionId}
        onSelect={() => selectSession(session.id, session.project_id)}
        onRename={() => startRename(session.id, session.name)}
        onArchive={() => handleArchive(session.id, session.archived)}
        onPin={() => handlePin(session.id, session.pinned)}
        onFork={() => handleFork(session.id)}
        onPromote={() => setPromoteTarget(session)}
        onExport={
          experimentalEnabled
            ? () => {
                setExportTarget(session);
              }
            : undefined
        }
        onDelete={() => handleDelete(session.id)}
      />
    );
  };

  return (
    <div className="flex h-full flex-col overflow-hidden">
      {/* Header */}
      <div className="flex shrink-0 items-center justify-between gap-1 border-b border-border px-2 py-1">
        <span className="text-xs font-medium uppercase tracking-wide text-muted-foreground">
          Sessions
        </span>
        <div className="flex items-center gap-0.5">
          {experimentalEnabled && noProjectId && (
            <button
              type="button"
              className="flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium text-foreground/70 hover:bg-muted/50 hover:text-foreground"
              onClick={() => setImportOpen(true)}
              title="Import a session archive"
            >
              <FileUp className="size-3" />
              Import
            </button>
          )}
          <button
            type="button"
            className="flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium text-foreground/70 hover:bg-muted/50 hover:text-foreground"
            onClick={handleNewSession}
            title="New session"
          >
            <Plus className="size-3" />
            New
          </button>
        </div>
      </div>

      {createError && (
        <div className="shrink-0 mx-2 mt-1 rounded px-2 py-1 text-xs text-destructive bg-destructive/10">
          {createError}
        </div>
      )}

      {showSearch && (
        <div className="shrink-0 px-2 py-1">
          <div className="relative">
            <Search className="pointer-events-none absolute left-2 top-1/2 size-3 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Search sessions..."
              className="h-7 pl-6 text-sm"
            />
          </div>
        </div>
      )}

      {/* Scrollable list */}
      <div className="custom-scrollbar min-h-0 flex-1 overflow-y-auto px-1 py-1">
        {sessions === null ? (
          // Loading transient (initial load / project switch): the store's
          // null sentinel — `sessions === null` is the canonical "not yet
          // loaded" signal (initial value + resetForProjectSwitch). Skeleton
          // rows instead of the empty-state text, so a cold start or a
          // project switch never flashes "No sessions yet" before the list
          // arrives; a genuinely empty list (`[]`) keeps the old text below.
          <div role="status" aria-label="Loading sessions" className="space-y-1 px-1 py-1">
            <div className="h-7 w-[85%] animate-pulse rounded-sm bg-muted/60" />
            <div className="h-7 w-[70%] animate-pulse rounded-sm bg-muted/60" />
            <div className="h-7 w-[55%] animate-pulse rounded-sm bg-muted/60" />
          </div>
        ) : visibleActive.length > 0 ? (
          visibleActive.map(renderItem)
        ) : (
          <p className="px-2 py-4 text-center text-xs text-muted-foreground/70">
            {search ? "No matching sessions" : "No sessions yet"}
          </p>
        )}

        <ScheduledTasksStatus />
        {visibleScheduled.length > 0 && (
          <div className="mt-1">
            <button
              type="button"
              title={scheduledCollapsed ? 'Show scheduled tasks' : 'Hide scheduled tasks'}
              className={cn(
                "flex w-full items-center gap-1 rounded-sm px-2 py-1 text-xs text-muted-foreground hover:bg-muted/50",
              )}
              onClick={() => setScheduledCollapsed((c) => !c)}
            >
              {scheduledCollapsed ? <ChevronRight className="size-3" /> : <ChevronDown className="size-3" />}
              Scheduled ({visibleScheduled.length})
            </button>
            {!scheduledCollapsed && visibleScheduled.map(renderScheduledItem)}
          </div>
        )}

        {visibleArchived.length > 0 && (
          <div className="mt-1">
            <button
              type="button"
              title={archivedCollapsed ? 'Show archived' : 'Hide archived'}
              className={cn(
                "flex w-full items-center gap-1 rounded-sm px-2 py-1 text-xs text-muted-foreground hover:bg-muted/50",
              )}
              onClick={() => setArchivedCollapsed((c) => !c)}
            >
              {archivedCollapsed ? <ChevronRight className="size-3" /> : <ChevronDown className="size-3" />}
              Archived ({visibleArchived.length})
            </button>
            {!archivedCollapsed && visibleArchived.map(renderItem)}
          </div>
        )}
      </div>
      <SessionActionConfirmDialog pending={pendingAction} onConfirm={confirmPendingAction} onCancel={cancelPendingAction} />
      <SessionDeleteBlockedDialog
        blocked={blockedAction}
        error={blockedActionError}
        onConfirm={confirmBlockedAction}
        onCancel={cancelBlockedAction}
      />      {promoteTarget && (
        <PromoteSessionDialog
          key={promoteTarget.id}
          sessionId={promoteTarget.id}
          sessionName={promoteTarget.name}
          onOpenChange={(open) => {
            if (!open) setPromoteTarget(null)
          }}
        />
      )}
      <SessionExportDialog
        sessionId={exportTarget?.id ?? null}
        sessionName={exportTarget?.name ?? ""}
        chatSurface
        onOpenChange={(o) => {
          if (!o) setExportTarget(null);
        }}
      />
      {/* Mounted unconditionally (like the export dialog above): the
          experimental gate and the No Project id gate the TRIGGER only — the
          importOpen flag can only become true from those gated buttons, and
          a live gate flip (experimentalStore updates mid-session) must not
          unmount an open dialog mid-import. */}
      <SessionImportDialog
        open={importOpen}
        fixedProjectId={noProjectId}
        onOpenChange={setImportOpen}
        onImported={(sessionId, projectId) => {
          // The backend emitted sessions:changed — the loader re-reads the
          // list; the selection pointer lands on the imported session.
          // Fire-and-forget by contract: selectSession is synchronous and
          // catches/logs its persist failures inside the store, so no
          // unhandled rejection is possible — unlike the awaited project
          // switch the selectors wrap in try/catch.
          void selectSession(sessionId, projectId);
        }}
      />
    </div>
  );
}
