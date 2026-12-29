import { useState, useCallback, useRef, useMemo } from "react";
import { useProjectStore } from "@/stores/projectStore";
import { useSessionStore } from "@/stores/sessionStore";
import { useTerminalRegistryStore } from "@/stores/terminalRegistryStore";
import { useGitPanelStore } from "@/stores/gitPanelStore";
import { useUIStore } from "@/stores/uiStore";
import { useChatInputStore } from "@/stores/chatInputStore";
import { useAttachmentsStore } from "@/stores/attachmentsStore";
import { useChatStore } from "@/stores/chatStore";
import { useE2SStore } from "@/stores/e2sStore";
import { useSessionWorkspaceStore } from "@/stores/sessionWorkspaceStore";
import { renameProject, deleteProject } from "@/api/projects";
import { useProjectSwitchState } from "@/hooks/useProjectSwitchState";
import { pickMostRecentRealProject } from "@/hooks/useProjectLoader";
import { useProjectArchiveActions } from "@/hooks/useProjectArchiveActions";
import { useCollapsibleSections } from "@/hooks/useCollapsibleSections";
import { drop as dropProjectSnapshot } from "@/lib/projectSnapshotCache";
import { CreateProjectDialog } from "@/components/project/CreateProjectDialog";
import { logger } from "@/lib/logger";
import { cn } from "@/lib/utils";
import { formatRelativeTime } from "@/lib/formatters";
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
} from "@/components/ui/dropdown-menu";
import { CollapsibleSectionHeader } from "@/components/ui/CollapsibleSectionHeader";
import { MenuSearchInput } from "@/components/ui/MenuSearchInput";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import {
  Archive,
  ArchiveRestore,
  Check,
  ChevronDown,
  FileUp,
  FolderPlus,
  Pencil,
  Plus,
  Trash2,
} from "lucide-react";
import { useExperimentalStore } from "@/stores/experimentalStore";
import type { ProjectInfo } from "@/types/models";
import { SessionImportDialog } from "./SessionImportDialog";
import { ProjectArchiveConfirmDialog } from "./ProjectArchiveConfirmDialog";
import { ItemAction, ItemActions } from "./ItemAction";

/** Collapse key of the dropdown's ARCHIVED section — the session selector's
 *  pattern: starts collapsed, and an active search force-expands it so
 *  matches inside stay reachable. Scoped to this component's ephemeral
 *  collapse set; the value never leaves it. */
const ARCHIVED_PROJECTS_SECTION_KEY = "archived";

/** id of the ARCHIVED section's collapsible content region (`aria-controls`). */
const ARCHIVED_PROJECTS_REGION_ID = "project-section-archived";

/** A search input renders once the list holds this many real projects — the
 *  session selector's threshold (below it the dropdown stays compact). */
const SHOW_SEARCH_THRESHOLD = 5;

export function ProjectSelector() {
  const projects = useProjectStore((s) => s.projects);
  const activeProjectId = useProjectStore((s) => s.activeProjectId);
  const removeProject = useProjectStore((s) => s.removeProject);
  const updateProject = useProjectStore((s) => s.updateProject);
  const switchProjectWithState = useProjectSwitchState();

  const [createOpen, setCreateOpen] = useState(false);
  const [renamingId, setRenamingId] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [dropdownOpen, setDropdownOpen] = useState(false);
  const [importTarget, setImportTarget] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  /** A project archive held for confirmation (archiving is the destructive
   *  sweep, ADR-169 D1 — it always asks; unarchiving never does). */
  const [pendingArchive, setPendingArchive] = useState<{ id: string; name: string } | null>(null);
  const renameRef = useRef<HTMLInputElement>(null);

  const activeProject = projects?.find((p) => p.id === activeProjectId);
  const experimentalEnabled = useExperimentalStore((s) => s.enabled);
  const selectSession = useSessionStore((s) => s.selectSession);
  const [importOpen, setImportOpen] = useState(false);

  // Active/archived split (ADR-169 D1): live projects render as the plain
  // list, archived ones in their own collapsed ARCHIVED section. Memoized on
  // the store array — the split re-derives only when the list changes.
  const activeProjects = useMemo(
    () => (projects ?? []).filter((p) => !p.is_no_project && !p.archived),
    [projects],
  );
  const archivedProjects = useMemo(
    () => (projects ?? []).filter((p) => !p.is_no_project && p.archived),
    [projects],
  );
  const realProjectCount = activeProjects.length + archivedProjects.length;

  // Ephemeral collapse state for the ARCHIVED section (the session
  // selector's useCollapsibleSections pattern — starts collapsed, an active
  // search force-expands).
  const { toggleSection, isSectionExpanded } = useCollapsibleSections([ARCHIVED_PROJECTS_SECTION_KEY]);

  // The archive/unarchive gestures (shared with the read-only banner): the
  // RPC toggle + the store delta + visible failures. The confirmation for
  // the destructive direction lives HERE (pendingArchive), the dialog below.
  const { archive, unarchive } = useProjectArchiveActions();

  // Trimmed to match the session selector's rule: a whitespace-only search
  // is "no filter", so the active rows, the ARCHIVED rows and the header
  // count can never disagree.
  const searchActive = search.trim() !== "";
  const filterFn = useCallback((name: string) => {
    const q = search.trim().toLowerCase();
    if (!q) return true;
    return name.toLowerCase().includes(q);
  }, [search]);
  const visibleActive = activeProjects.filter((p) => filterFn(p.name));
  const visibleArchived = archivedProjects.filter((p) => filterFn(p.name));
  const showSearch = realProjectCount >= SHOW_SEARCH_THRESHOLD;

  const handleSwitch = useCallback(
    async (id: string) => {
      // Invariant: a click ALWAYS reaches the backend — even when the clicked
      // project is already active, and even when it is ARCHIVED (the backend
      // refuses the switch into an archived project with its own
      // runtime_error toast naming the reason, the same visible-refusal
      // pattern as the git-not-found block). Short-circuiting here would
      // hide that repair/refusal path behind a silent dead click.
      // SwitchProject is idempotent and re-emits `project:switched`, which
      // repairs a frontend↔backend desync (e.g. the frontend's
      // activeProjectId drifted from the backend's active project after a
      // failed or superseded switch) without an app restart.
      try {
        await switchProjectWithState(id);
        setDropdownOpen(false);
      } catch (error) {
        logger.error("Failed to switch project:", error);
      }
    },
    [switchProjectWithState],
  );

  const handleDelete = useCallback(
    async (id: string) => {
      try {
        await deleteProject(id);
        // The backend deleted the project's sessions (stopping their
        // terminal PTYs). Collect their ids BEFORE the session list is
        // re-scoped by the project switch below and drop the dead terminal
        // instances from the app-lifetime registry.
        const removedSessionIds = (useSessionStore.getState().sessions ?? [])
          .filter((s) => s.project_id === id)
          .map((s) => s.id);
        if (removedSessionIds.length > 0) {
          useTerminalRegistryStore.getState().removeInstances(removedSessionIds);
          // Drop the deleted sessions' chat-input slices (drafts, optimize
          // flags/errors) so the per-session map stays bounded.
          useChatInputStore.getState().dropSessions(removedSessionIds);
          // Drop their pending-attachment slices + transient image-error
          // banners too (namesById stays — committed names remain resolvable
          // for tool cards).
          useAttachmentsStore.getState().dropSessions(removedSessionIds);
          // Drop the deleted sessions' E2S execution-state snapshots
          // (live-only stream — a deleted session never re-emits e2s_state,
          // so the entries would go stale and keep the per-session map
          // unbounded).
          useE2SStore.getState().dropSessions(removedSessionIds);
          // Drop the deleted sessions' step context fill + per-step token
          // totals (live-only stream — a deleted session never re-emits
          // context_fill, so the entries would go stale and keep the
          // per-session maps unbounded).
          useChatStore.getState().dropSessions(removedSessionIds);
          // Drop the deleted fresh sessions' pending workspace choices
          // (live-only transient state — a deleted session can never send
          // the choice, so the entries would go stale and keep the
          // per-session map unbounded; same contract as the delete-session
          // path in useSessionActions).
          useSessionWorkspaceStore.getState().dropSessions(removedSessionIds);
        }
        removeProject(id);
        // Drop the deleted project's transient commit-box state (draft
        // message, generation flag, error/success banner) so the per-project
        // map stays bounded.
        useGitPanelStore.getState().dropProjectCommitState(id);
        // Drop the deleted project's transient last-git-operation record so
        // its per-project map stays bounded too.
        useGitPanelStore.getState().dropProjectOperation(id);
        // Drop the deleted project's persisted tab selections (git-panel active
        // tab + workspace panel tab) so both per-project maps stay bounded.
        useGitPanelStore.getState().dropProjectTabs(id);
        useUIStore.getState().dropProjectTabs(id);
        // Drop the deleted project's in-memory UI snapshot so a later switch
        // can never rehydrate a tree/session list for a project that no
        // longer exists.
        dropProjectSnapshot(id);
        if (id === activeProjectId) {
          const remaining = useProjectStore.getState().projects ?? [];
          // Fallback after deleting the ACTIVE project: the most recently
          // active LIVE real project (the startup picker's shared resolver),
          // then No Project (CHAT). Archived projects are never candidates —
          // the backend's SwitchProject refuses them (ADR-169 D5), and the
          // refused fallback would leave the UI on the deleted project's
          // view (its row is already gone) with the backend's active marker
          // empty. When nothing live remains, the switch is skipped and the
          // app stays on its empty state.
          const fallback =
            pickMostRecentRealProject(remaining) ??
            remaining.find((p) => p.is_no_project) ?? null;
          if (fallback) {
            await switchProjectWithState(fallback.id);
          }
        }
      } catch (error) {
        logger.error("Failed to delete project:", error);
      }
    },
    [removeProject, activeProjectId, switchProjectWithState],
  );

  const handleArchive = useCallback(
    async (id: string, name: string, isArchived: boolean) => {
      // Unarchiving is the non-destructive flag flip — never asks (the
      // session restore gesture's rule). Archiving sweeps disk artifacts
      // (ADR-169 D1) and always asks first.
      if (isArchived) {
        await unarchive(id);
        return;
      }
      setPendingArchive({ id, name });
    },
    [unarchive],
  );

  const confirmPendingArchive = useCallback(async () => {
    if (!pendingArchive) return;
    const { id, name } = pendingArchive;
    setPendingArchive(null);
    // Failures (e.g. the managed-worktree release gate) surface through the
    // runtime_error toast inside the action — the click never feels dead.
    await archive(id, name);
  }, [pendingArchive, archive]);

  const cancelPendingArchive = useCallback(() => setPendingArchive(null), []);

  const startRename = useCallback((id: string, currentName: string) => {
    setRenamingId(id);
    setRenameValue(currentName);
    setTimeout(() => renameRef.current?.focus(), 50);
  }, []);

  const commitRename = useCallback(async () => {
    if (!renamingId || !renameValue.trim()) {
      setRenamingId(null);
      return;
    }
    try {
      await renameProject(renamingId, renameValue.trim());
      updateProject(renamingId, { name: renameValue.trim() });
    } catch (error) {
      logger.error("Failed to rename project:", error);
    }
    setRenamingId(null);
  }, [renamingId, renameValue, updateProject]);

  if (renamingId) {
    return (
      <div className="px-2 py-1">
        <Input
          ref={renameRef}
          value={renameValue}
          onChange={(e) => setRenameValue(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") commitRename();
            if (e.key === "Escape") setRenamingId(null);
          }}
          onBlur={commitRename}
          className="h-7 text-sm"
        />
      </div>
    );
  }

  const renderProjectRow = (project: ProjectInfo) => (
    <DropdownMenuItem
      key={project.id}
      className="group/item gap-2"
      title={project.archived ? "Archived project — unarchive it to open" : undefined}
      onSelect={() => handleSwitch(project.id)}
    >
      <div className="flex min-w-0 flex-1 items-center gap-1.5">
        {project.id === activeProjectId && <Check className="size-3.5 shrink-0" />}
        <span
          className={cn(
            "min-w-0 flex-1 truncate",
            project.id === activeProjectId && "font-medium",
            project.archived && "text-muted-foreground",
          )}
        >
          {project.name}
        </span>
      </div>
      <span className="ml-auto text-xs text-muted-foreground">
        {formatRelativeTime(project.last_active_at)}
      </span>
      <ItemActions>
        {experimentalEnabled && (
          <ItemAction
            label="Import session archive"
            onClick={() => {
              setImportTarget(project.id);
              setImportOpen(true);
              setDropdownOpen(false);
            }}
          >
            <FileUp className="size-3 text-primary" />
          </ItemAction>
        )}
        <ItemAction
          label="Rename"
          onClick={() => {
            startRename(project.id, project.name);
            setDropdownOpen(false);
          }}
        >
          <Pencil className="size-3 text-info" />
        </ItemAction>
        <ItemAction
          label={project.archived ? "Unarchive" : "Archive"}
          onClick={() => handleArchive(project.id, project.name, project.archived)}
        >
          {project.archived ? (
            <ArchiveRestore className="size-3 text-warning" />
          ) : (
            <Archive className="size-3 text-warning" />
          )}
        </ItemAction>
        <ItemAction
          label="Delete"
          onClick={() => {
            handleDelete(project.id);
            setDropdownOpen(false);
          }}
        >
          <Trash2 className="size-3 text-destructive" />
        </ItemAction>
      </ItemActions>
    </DropdownMenuItem>
  );

  return (
    <>
      <div className="px-2 py-1">
        <div className="flex items-center gap-1">
          <DropdownMenu
            open={dropdownOpen}
            onOpenChange={(o) => {
              setDropdownOpen(o);
              if (!o) setSearch("");
            }}
          >
            <DropdownMenuTrigger asChild>
              <Button variant="ghost" title="Switch project" className="h-7 flex-1 min-w-0 justify-between gap-1 px-2 text-sm">
                <span className="truncate  text-muted-foreground">{activeProject?.name ?? "Select project"}</span>
                <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-96">
              {showSearch && (
                <>
                  <div className="flex items-center gap-1 px-2 py-1">
                    <MenuSearchInput
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                      placeholder="Search projects..."
                      className="h-7 min-w-0 flex-1 text-sm"
                      autoFocus
                    />
                  </div>
                  <DropdownMenuSeparator />
                </>
              )}
              {visibleActive.map(renderProjectRow)}
              {visibleArchived.length > 0 && (
                <>
                  {visibleActive.length > 0 && <DropdownMenuSeparator />}
                  <CollapsibleSectionHeader
                    label="Archived"
                    noun="projects"
                    count={visibleArchived.length}
                    expanded={isSectionExpanded(ARCHIVED_PROJECTS_SECTION_KEY, searchActive)}
                    onToggle={() => toggleSection(ARCHIVED_PROJECTS_SECTION_KEY)}
                    controlsId={ARCHIVED_PROJECTS_REGION_ID}
                  />
                  {isSectionExpanded(ARCHIVED_PROJECTS_SECTION_KEY, searchActive) && (
                    <div id={ARCHIVED_PROJECTS_REGION_ID} role="presentation">
                      {visibleArchived.map(renderProjectRow)}
                    </div>
                  )}
                </>
              )}
              {realProjectCount > 0 && <DropdownMenuSeparator />}
              <DropdownMenuItem onClick={() => setCreateOpen(true)}>
                <FolderPlus className="size-3.5" />
                New Project...
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
          <button
            type="button"
            title="New Project..."
            className="rounded p-0.5 hover:bg-muted/50 active:bg-muted/30"
            onClick={() => setCreateOpen(true)}
          >
            <Plus className="size-3.5" />
          </button>
        </div>
      </div>
      <CreateProjectDialog open={createOpen} onOpenChange={setCreateOpen} />
      <ProjectArchiveConfirmDialog
        pending={pendingArchive}
        onConfirm={confirmPendingArchive}
        onCancel={cancelPendingArchive}
      />
      <SessionImportDialog
        open={importOpen}
        prefillProjectId={importTarget}
        prefillAsNew={true}
        onOpenChange={setImportOpen}
        onImported={async (sessionId, projectId) => {
          // The import usually lands in a non-active project (name-matched
          // or inline-created), so switch to it — the selection pointer was
          // already persisted as that project's saved session, and the
          // switch's restore lands on it. Same project: the bare selection.
          try {
            if (projectId !== activeProjectId) {
              await switchProjectWithState(projectId);
            }
            selectSession(sessionId, projectId);
          } catch {
            // A failed switch surfaces its own toast globally; the import
            // itself already succeeded.
          }
        }}
      />
    </>
  );
}
