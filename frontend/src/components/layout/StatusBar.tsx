import { useChatStore } from "@/stores/chatStore";
import { useSessionStore } from "@/stores/sessionStore";
import { useProjectStore } from "@/stores/projectStore";
import { useUIStore } from "@/stores/uiStore";
import { useFileViewerStore } from "@/stores/fileViewerStore";
import { useKeyboardHelpStore } from "@/stores/keyboardHelpStore";
import { formatTokenCount } from "@/lib/formatters";
import { cn } from "@/lib/utils";
import { Keyboard } from "lucide-react";
import { Separator } from "@/components/ui/separator";
import { ModelBadge } from "@/components/ModelBadge";
import { IndexingStatus } from "./IndexingStatus";
import { ContextFillStatus } from "./ContextFillStatus";
import { CompactContextButton } from "./CompactContextButton";
import { GoalStatusIndicator } from "./GoalStatusIndicator";
import { ProcessMemoryStatus } from "./ProcessMemoryStatus";
import { EmbeddedModelStatus } from "./EmbeddedModelStatus";
import { useIndexingSettings } from "@/hooks/useIndexingSettings";

function Sep() {
  return <Separator orientation="vertical" className="mx-1 h-4" />;
}

export function StatusBar() {
  const activeSessionId = useSessionStore((s) => s.activeSessionId);
  const tokens = useChatStore((s) => activeSessionId ? s.sessionTokens[activeSessionId] : undefined);
  const isNoProject = useProjectStore((s) => {
    const active = s.projects?.find((p) => p.id === s.activeProjectId);
    return active?.is_no_project === true;
  });
  const sidebarCollapsed = useUIStore((s) => s.sidebarCollapsed);
  const viewerCollapsed = useFileViewerStore((s) => s.collapsed);
  // Indexing master switch: with indexing off there is no index to report
  // on, so the whole block — separator included — hides (the status-bar
  // pill is one of the index surfaces gated on the switch).
  const indexingEnabled = useIndexingSettings();
  const openHelp = useKeyboardHelpStore((s) => s.openHelp);

  return (
    <div
      className={cn(
        "flex h-8 shrink-0 select-none items-center gap-0.5 overflow-hidden border-t border-border bg-background px-3 text-xs text-muted-foreground",
        sidebarCollapsed && "ml-1",
        viewerCollapsed && "mr-1",
      )}
    >
      {/* Context badge: model, family, input/output token counts */}
      {tokens && (
        <>
          <span className="flex min-w-0 items-center gap-1">
            {tokens.model && (
              // The shared model pill: bare name as text, full value as the
              // tooltip. `session_tokens.model` arrives bare or composite
              // (the builder composes the session's provider into it), so
              // this strips to the bare name — the pill is also the delegate
              // headers' badge.
              <ModelBadge model={tokens.model} className="max-w-full" />
            )}
            {tokens.family && (
              <span className="min-w-0 truncate text-xs text-muted-foreground/70" title={tokens.family}>
                {tokens.family}
              </span>
            )}
            <span className="shrink-0 tabular-nums">
              {formatTokenCount(tokens.total_input_tokens)}↑ {formatTokenCount(tokens.total_output_tokens)}↓
            </span>
          </span>
          <Sep />
        </>
      )}

      {/* Goal status badge with Pause/Resume/Clear (only when goal active/paused) */}
      <GoalStatusIndicator />

      {/* Spacer */}
      <div className="flex-1" />

      {/* Context fill (conductor's context window) with the manual compaction
          control immediately to its left */}
      {tokens && (
        <>
          <CompactContextButton />
          <ContextFillStatus percent={tokens.fill_percent} usedTokens={tokens.used_tokens} maxTokens={tokens.max_tokens} />
        </>
      )}

      {/* Vector index status (hidden for No Project and while indexing is
          disabled — the separator hides with the indicator so a hidden
          block never leaves a stray separator at the right edge) */}
      {!isNoProject && indexingEnabled && (
        <>
          <Sep />
          <IndexingStatus />
        </>
      )}

      {/* Embedded local model (download progress / weight load / residency).
          Process-wide like the memory indicator, so it is NOT gated on
          isNoProject. The component owns its leading separator and renders
          nothing at all — separator included — unless it has something to say. */}
      <EmbeddedModelStatus />

      {/* Live process memory (RSS) — always visible including
          No Project mode (memory usage is process-wide, not per-project).
          The component owns its leading separator and returns null (separator
          included) until the first sample arrives, so a hidden indicator never
          leaves a stray separator at the right edge. */}
      <ProcessMemoryStatus />

      {/* Keyboard-shortcuts help (F1): app-level, so always present with no
          separator and no project gating. Icon-only — the native title is
          the hover name (button-tooltips R1; the F1 hotkey lives in
          useKeyboardHelpHotkey). */}
      <button
        type="button"
        data-testid="status-bar-help"
        title="Keyboard shortcuts (F1)"
        aria-label="Keyboard shortcuts (F1)"
        onClick={openHelp}
        className="flex size-5 shrink-0 items-center justify-center rounded-sm text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus:outline-none focus-visible:ring-1 focus-visible:ring-ring"
      >
        <Keyboard className="size-3" aria-hidden="true" />
      </button>
    </div>
  );
}
