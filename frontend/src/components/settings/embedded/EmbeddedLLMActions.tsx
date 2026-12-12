// The action buttons of the Embedded LLM settings block, extracted from
// EmbeddedLLMSettings so that file stays at its baseline:
//
//   EmbeddedLLMActions        — the Load/Unload + Remove row of an INSTALLED
//                               model (Remove opens the parent's confirmation
//                               dialog with the chosen scope; nothing
//                               destructive runs here).
//   EmbeddedLLMInstallAction  — the single Install action of a machine that has
//                               no install yet, with the refusal-policy line
//                               under it.
//   EmbeddedLLMCleanupAction  — the Remove button of a NOT-installed machine
//                               with leftover bytes on disk (a scoped removal's
//                               cache), with the residue named.
//
// All are fully controlled leaves: the busy window, the RPCs, the error line
// and the dialog state all live in the parent. `busy` is passed through rather
// than a plain boolean so each button can label and spinner ONLY its own
// action.
//
// The Remove control is a SPLIT BUTTON: the main click means "remove
// everything" (the historical behaviour), and the attached dropdown offers the
// three scoped removals — runtime / weights / vision projector. A scope whose
// bytes are not on disk renders disabled. Every scope still clears the install
// record and the config (a partial removal leaves a cache, not an install),
// which the dialog copy states.
//
// Zoom-safety: no viewport units and no pointer-anchored placement — the
// dropdown is a Radix portal, compensated globally by lib/floatingUiZoom.

import { ChevronDown, Download, Loader2, Play, PowerOff, Trash2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import { SettingHint } from '../SettingHint'
import type { EmbeddedLLMBusyAction } from '@/stores/embeddedLLMStore'
import type { EmbeddedLLMRemoveScope } from '@/api/embedded'

/** The artifact groups a scoped removal can address, as the parents compute
 *  them from the status snapshot. A scope with `false` renders disabled.
 *  `projectionRefusal` is the exceptional disabled reason: when set, the
 *  projection entry is off for a reason that is NOT "nothing on disk" (the
 *  mtplx engine has no separately removable vision projector), and the text is
 *  rendered as the item's title and suffix instead of "(none on disk)". */
export interface EmbeddedLLMRemoveScopes {
  runtime: boolean
  weights: boolean
  projection: boolean
  projectionRefusal?: string
}

export interface EmbeddedLLMSplitRemoveButtonProps {
  busy: EmbeddedLLMBusyAction | null
  /** Which artifact groups are on disk right now. A scope with nothing to
   *  delete renders disabled. */
  leftovers: EmbeddedLLMRemoveScopes
  /** Opens the confirmation dialog for the chosen scope; the parent runs the
   *  RPC. */
  onRemove: (scope: EmbeddedLLMRemoveScope) => void
  /** The testid prefix: the main button is `${idPrefix}`, the dropdown trigger
   *  `${idPrefix}-menu-trigger`, the items `${idPrefix}-runtime|-weights|
   *  -projection`, the wrapper `${idPrefix}-group`. The installed row passes
   *  "embedded-llm-remove", the leftover row "embedded-llm-leftover-remove". */
  idPrefix: string
  /** Extra wrapper classes (the leftover row self-starts under its copy). */
  className?: string
}

/** The shared split button behind both Remove surfaces: the main click means
 *  "remove everything" (the historical behaviour), and the attached dropdown
 *  offers the three scoped removals — runtime / weights / vision projector —
 *  each disabled while its bytes are not on disk. Fully controlled: busy,
 *  leftovers and the dialog state all live in the parent. */
export function EmbeddedLLMSplitRemoveButton({
  busy,
  leftovers,
  onRemove,
  idPrefix,
  className,
}: EmbeddedLLMSplitRemoveButtonProps) {
  const busyNow = busy !== null
  return (
    <div className={cn('inline-flex', className)} data-testid={`${idPrefix}-group`}>
      <Button
        size="sm"
        variant="ghost"
        className="gap-2 rounded-r-none border border-border/50 text-destructive enabled:hover:bg-destructive/10 enabled:hover:text-destructive"
        onClick={() => onRemove('all')}
        disabled={busyNow}
        data-testid={idPrefix}
      >
        <Trash2 className="size-4" />
        Remove
      </Button>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            size="sm"
            variant="ghost"
            className="rounded-l-none border border-l-0 border-border/50 px-1 text-destructive enabled:hover:bg-destructive/10 enabled:hover:text-destructive"
            disabled={busyNow}
            aria-label="Remove options"
            title="Remove options"
            data-testid={`${idPrefix}-menu-trigger`}
          >
            <ChevronDown className="size-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem
            disabled={busyNow || !leftovers.runtime}
            onClick={() => onRemove('runtime')}
            data-testid={`${idPrefix}-runtime`}
          >
            Remove runtime only
            {!leftovers.runtime && ' (none on disk)'}
          </DropdownMenuItem>
          <DropdownMenuItem
            disabled={busyNow || !leftovers.weights}
            onClick={() => onRemove('weights')}
            data-testid={`${idPrefix}-weights`}
          >
            Remove weights only
            {!leftovers.weights && ' (none on disk)'}
          </DropdownMenuItem>
          <DropdownMenuItem
            disabled={busyNow || !leftovers.projection}
            title={leftovers.projection ? undefined : leftovers.projectionRefusal ?? 'Nothing on disk'}
            onClick={() => onRemove('projection')}
            data-testid={`${idPrefix}-projection`}
          >
            Remove vision projector only
            {!leftovers.projection && (leftovers.projectionRefusal ?? ' (none on disk)')}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

export interface EmbeddedLLMActionsProps {
  /** The model is resident, so the row offers Unload instead of Load. */
  loaded: boolean
  /** A weight load is in flight on the backend — including one this UI did not
   *  start (a request-path cold load), which is why it is not derived from
   *  `busy`. */
  loading: boolean
  busy: EmbeddedLLMBusyAction | null
  onLoad: () => void
  onUnload: () => void
  /** Opens the confirmation dialog for the chosen scope; the parent runs the
   *  RPC. */
  onRemove: (scope: EmbeddedLLMRemoveScope) => void
  /** Which artifact groups are on disk right now (an installed model has all
   *  three). A scope with nothing to delete renders disabled. */
  leftovers: EmbeddedLLMRemoveScopes
}

export function EmbeddedLLMActions({
  loaded,
  loading,
  busy,
  onLoad,
  onUnload,
  onRemove,
  leftovers,
}: EmbeddedLLMActionsProps) {
  // Every action button stays disabled for the whole busy window, which the
  // parent holds open until the post-action read-back has landed.
  const busyNow = busy !== null
  const anyLeft = leftovers.runtime || leftovers.weights || leftovers.projection
  return (
    <div className="flex flex-wrap items-center gap-2" data-testid="embedded-llm-actions">
      {loaded ? (
        <Button
          size="sm"
          variant="outline"
          className="gap-2"
          onClick={onUnload}
          disabled={busyNow}
          data-testid="embedded-llm-unload"
        >
          {busy === 'unload' ? (
            <Loader2 className="size-4 animate-spin" />
          ) : (
            <PowerOff className="size-4" />
          )}
          {busy === 'unload' ? 'Unloading…' : 'Unload'}
        </Button>
      ) : (
        <Button
          size="sm"
          variant="outline"
          className="gap-2"
          onClick={onLoad}
          disabled={busyNow || loading}
          data-testid="embedded-llm-load"
        >
          {busy === 'load' || loading ? (
            <Loader2 className="size-4 animate-spin" />
          ) : (
            <Play className="size-4" />
          )}
          {busy === 'load' || loading ? 'Loading weights…' : 'Load'}
        </Button>
      )}

      {anyLeft && (
        <EmbeddedLLMSplitRemoveButton
          busy={busy}
          leftovers={leftovers}
          onRemove={onRemove}
          idPrefix="embedded-llm-remove"
        />
      )}
    </div>
  )
}

export interface EmbeddedLLMInstallActionProps {
  busy: EmbeddedLLMBusyAction | null
  /** The subsystem could not be constructed yet (the backend is still
   *  starting), so an install cannot be gated or run. */
  unavailable: boolean
  /** The first status read is in flight. */
  statusLoading: boolean
  onInstall: () => void
}

export function EmbeddedLLMInstallAction({
  busy,
  unavailable,
  statusLoading,
  onInstall,
}: EmbeddedLLMInstallActionProps) {
  return (
    <div className="flex flex-col gap-2">
      <Button
        size="sm"
        variant="outline"
        className="self-start gap-2"
        onClick={onInstall}
        disabled={busy !== null || unavailable}
        data-testid="embedded-llm-install"
      >
        {busy === 'install' ? (
          <Loader2 className="size-4 animate-spin" />
        ) : (
          <Download className="size-4" />
        )}
        {busy === 'install' ? 'Checking hardware…' : 'Install'}
      </Button>
      <p className="text-xs text-muted-foreground" data-testid="embedded-llm-install-hint">
        {statusLoading
          ? 'Reading the installed state…'
          : 'Refused up front when memory cannot hold the smallest launch shape'}
        {!statusLoading && (
          <SettingHint text="A combined memory gate prices both of the machine's pools — accelerator memory and system RAM — against the smallest launch shape that fits, and refuses only when no modelled shape fits either. There is no flat RAM floor." />
        )}
      </p>
    </div>
  )
}

export interface EmbeddedLLMCleanupActionProps {
  busy: EmbeddedLLMBusyAction | null
  /** Which artifact groups survived a scoped removal. */
  leftovers: EmbeddedLLMRemoveScopes
  /** Opens the confirmation dialog for the chosen scope; the parent runs the
   *  RPC. */
  onRemove: (scope: EmbeddedLLMRemoveScope) => void
}

/** The "data is still on disk" row of a NOT-installed machine: one line naming
 *  the residue plus the same split-button Remove the installed row carries.
 *  Rendered only when at least one group is present — the parent decides. */
export function EmbeddedLLMCleanupAction({
  busy,
  leftovers,
  onRemove,
}: EmbeddedLLMCleanupActionProps) {
  const parts: string[] = []
  if (leftovers.runtime) parts.push('runtime')
  if (leftovers.weights) parts.push('weights')
  if (leftovers.projection) parts.push('vision projector')
  const anyLeft = parts.length > 0
  return (
    <div className="flex flex-col gap-2" data-testid="embedded-llm-leftovers">
      {anyLeft && (
        <p className="text-xs text-muted-foreground">
          Data still on disk: {parts.join(', ')}
          <SettingHint text="An install re-verifies the bytes instead of re-downloading them; removing clears them for good." />
        </p>
      )}
      <EmbeddedLLMSplitRemoveButton
        busy={busy}
        leftovers={leftovers}
        onRemove={onRemove}
        idPrefix="embedded-llm-leftover-remove"
        className="self-start"
      />
    </div>
  )
}
