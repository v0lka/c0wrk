import { useEffect, useState } from 'react'
import { Plus, X, AlertTriangle, Info } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Combobox } from '@/components/ui/combobox'
import { getShellExecSettings, updateShellExecSettings } from '@/api/config'
import type { ShellExecSettingsResponse, ShellExecToolSettings, ShellExecShellKind } from '@/types/models'
import { logger } from '@/lib/logger'
import { SettingHint } from './SettingHint'
import { HighlightedText } from './search/HighlightedText'

/** The closed shell set the backend accepts (mirrors config.ShellExecToolConfig). */
const SHELL_KINDS: { value: ShellExecShellKind; label: string }[] = [
  { value: 'bash', label: 'bash' },
  { value: 'sh', label: 'sh' },
  { value: 'zsh', label: 'zsh' },
  { value: 'ksh', label: 'ksh' },
  { value: 'dash', label: 'dash' },
  { value: 'powershell', label: 'powershell' },
  { value: 'pwsh', label: 'pwsh' },
]

/** The argv element replaced by the agent's command (mirrors backend). */
const COMMAND_PLACEHOLDER = '{command}'

interface ToolOverride {
  binary: string
  args: string[]
  shell: ShellExecShellKind | ''
}

const EMPTY_TOOL: ToolOverride = { binary: '', args: [], shell: '' }

interface ShellExecutionCardProps {
  /** Called after a successful save so the parent can react (currently unused). */
  onSaved?: () => void
}

/**
 * Shell-execution launch-shape override (the shell_exec config section): how
 * the platform shell tool (bash_exec on Linux/macOS, posh_exec on Windows)
 * launches the agent's command, plus the declared shell the command text is
 * written in. The deterministic command-safety analysis runs with the
 * declared shell's dialect, so the shell list is closed — shells the analysis
 * cannot parse are rejected by the backend at load and at save.
 */
export function ShellExecutionCard({ onSaved }: ShellExecutionCardProps) {
  const [bash, setBash] = useState<ToolOverride>(EMPTY_TOOL)
  const [posh, setPosh] = useState<ToolOverride>(EMPTY_TOOL)
  const [loaded, setLoaded] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [savedTick, setSavedTick] = useState(0)

  useEffect(() => {
    let cancelled = false
    getShellExecSettings()
      .then((settings: ShellExecSettingsResponse) => {
        if (cancelled) return
        setBash(toToolState(settings.bash_exec))
        setPosh(toToolState(settings.posh_exec))
        setLoaded(true)
      })
      .catch((err) => {
        if (cancelled) return
        logger.error('Failed to load shell exec settings:', err)
        setError('Failed to load the current shell command settings.')
      })
    return () => {
      cancelled = true
    }
  }, [])

  const bashValid = validateTool(bash)
  const poshValid = validateTool(posh)
  const canSave = loaded && !saving && bashValid === null && poshValid === null

  const save = async () => {
    if (!canSave) return
    setSaving(true)
    setError(null)
    try {
      await updateShellExecSettings({
        bash_exec: toPayload(bash),
        posh_exec: toPayload(posh),
      })
      setSavedTick((t) => t + 1)
      onSaved?.()
    } catch (err) {
      logger.error('Failed to save shell exec settings:', err)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="flex flex-col gap-3 p-4 rounded-lg border border-border bg-card/50" data-testid="shell-exec-card">
      <div className="flex flex-col gap-0.5">
        <span className="text-sm font-medium"><HighlightedText text="Shell execution" /></span>
        <span className="text-xs text-muted-foreground">
          <HighlightedText text="Override the shell tool’s launch shape and declared shell" />
          <SettingHint text="Overrides how the platform shell tool (bash_exec on Linux/macOS, posh_exec on Windows) launches the agent’s command and declares which shell the command text is written in — the safety analysis and the agent prompts follow the declared shell, from a closed set the analysis can parse. Leave the shell menu at Default to keep the built-in launch shape (bash -c / powershell -Command); picking a shell arms the override. The saved override applies to new and running sessions." />
        </span>
      </div>

      <ToolEditor
        testIdPrefix="shell-exec-bash"
        toolName="bash_exec"
        appliesTo="Linux / macOS"
        state={bash}
        onChange={setBash}
      />
      <ToolEditor
        testIdPrefix="shell-exec-posh"
        toolName="posh_exec"
        appliesTo="Windows"
        state={posh}
        onChange={setPosh}
      />

      {error && (
        <div role="alert" data-testid="shell-exec-error" className="flex items-start gap-2 text-xs text-destructive">
          <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
          <span>{error}</span>
        </div>
      )}

      <div className="flex items-center gap-3">
        <Button
          variant="outline"
          size="sm"
          onClick={save}
          disabled={!canSave}
          data-testid="shell-exec-save"
        >
          {saving ? 'Saving…' : 'Save shell command'}
        </Button>
        {savedTick > 0 && !error && (
          <span data-testid="shell-exec-saved" className="text-xs text-muted-foreground">
            Saved — applies to new and running sessions.
          </span>
        )}
      </div>

      <div className="flex items-start gap-2 text-xs text-muted-foreground">
        <Info className="h-3.5 w-3.5 shrink-0 mt-0.5" />
        <p>
          The <code className="font-mono">{COMMAND_PLACEHOLDER}</code> argument is replaced by the
          agent&rsquo;s command as a single argument
          <SettingHint text="The {command} element is replaced by the agent’s command as one argv element — no string splicing, no extra quoting — and the template must carry exactly one {command}. Security gates (policy, blocklist, command analysis) are unaffected by the override; verify-on-edit commands also run under this shell." />
        </p>
      </div>
    </div>
  )
}

interface ToolEditorProps {
  testIdPrefix: string
  toolName: string
  appliesTo: string
  state: ToolOverride
  onChange: (next: ToolOverride) => void
}

/** One tool's override editor: binary, one-argument-per-row template, shell select. */
function ToolEditor({ testIdPrefix, toolName, appliesTo, state, onChange }: ToolEditorProps) {
  const [newArg, setNewArg] = useState('')
  // The shell select doubles as the override switch: its "Default" entry
  // (value '') means no launch-shape override at all — the tool keeps its
  // built-in shape and the command template controls below stay inert.
  // Picking a shell kind arms the override.
  const overrideOn = state.shell !== ''
  const problem = validateTool(state)

  const addArg = () => {
    const arg = newArg
    if (!arg) return
    onChange({ ...state, args: [...state.args, arg] })
    setNewArg('')
  }

  // The status line under the editor: the built-in shape while no override is
  // armed, a validation problem, the effective launch command, or a hint that
  // the armed override has no template yet.
  let status: string
  if (!overrideOn) {
    status = `built-in: ${builtinLaunch(toolName)}`
  } else if (problem) {
    status = `⚠ ${problem}`
  } else if (!state.binary && state.args.length === 0) {
    status = `no override — add a binary and a ${COMMAND_PLACEHOLDER} argument`
  } else {
    status = previewCommand(state)
  }

  return (
    <div className="flex flex-col gap-2 p-3 rounded-md border border-border/60" data-testid={`${testIdPrefix}-editor`}>
      <div className="flex items-baseline gap-2">
        <span className="text-xs font-medium font-mono">{toolName}</span>
        <span className="text-xs text-muted-foreground">{appliesTo}</span>
      </div>

      <div className="flex items-center gap-2">
        <label className="text-xs text-muted-foreground w-14 shrink-0" htmlFor={`${testIdPrefix}-binary`}>
          Binary
        </label>
        <Input
          id={`${testIdPrefix}-binary`}
          value={state.binary}
          disabled={!overrideOn}
          onChange={(e) => onChange({ ...state, binary: e.target.value })}
          placeholder="e.g. /opt/homebrew/bin/zsh"
          className="h-9 text-sm font-mono flex-1"
          data-testid={`${testIdPrefix}-binary`}
        />
        <div className="w-[130px] shrink-0" data-testid={`${testIdPrefix}-shell`}>
          <Combobox
            ariaLabel={`${toolName} declared shell`}
            value={state.shell}
            onChange={(v) => onChange(v === '' ? { ...EMPTY_TOOL } : { ...state, shell: v as ShellExecShellKind })}
            className="h-9 text-sm"
            options={[
              { value: '', label: 'Default' },
              ...SHELL_KINDS.map((k) => ({ value: k.value, label: k.label })),
            ]}
          />
        </div>
      </div>

      <div className="flex flex-col gap-1.5">
        <label className="text-xs text-muted-foreground">Arguments — one per row</label>
        {state.args.map((arg, i) => (
          <div key={`${arg}-${i}`} className="flex items-center gap-1.5">
            <span
              className={
                'text-xs font-mono truncate flex-1 px-2 py-1 rounded bg-muted/50 ' +
                (arg === COMMAND_PLACEHOLDER ? 'text-primary' : '')
              }
              data-testid={`${testIdPrefix}-arg-${i}`}
            >
              {arg}
            </span>
            <Button
              variant="ghost"
              size="icon"
              className="h-6 w-6"
              aria-label={`Remove argument ${arg}`}
              title={`Remove argument ${arg}`}
              disabled={!overrideOn}
              onClick={() => onChange({ ...state, args: state.args.filter((_, j) => j !== i) })}
              data-testid={`${testIdPrefix}-arg-remove-${i}`}
            >
              <X className="h-3 w-3" />
            </Button>
          </div>
        ))}
        <div className="flex items-center gap-1.5">
          <Input
            value={newArg}
            disabled={!overrideOn}
            onChange={(e) => setNewArg(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault()
                addArg()
              }
            }}
            placeholder={`add argument (use ${COMMAND_PLACEHOLDER} for the command)`}
            className="h-9 text-sm font-mono flex-1"
            data-testid={`${testIdPrefix}-new-arg`}
          />
          <Button variant="ghost" size="icon" className="h-6 w-6" aria-label="Add argument" title="Add argument" disabled={!overrideOn} onClick={addArg} data-testid={`${testIdPrefix}-arg-add`}>
            <Plus className="h-3 w-3" />
          </Button>
        </div>
      </div>

      <p
        data-testid={`${testIdPrefix}-preview`}
        className={'text-xs font-mono break-all ' + (overrideOn && problem ? 'text-destructive' : 'text-muted-foreground')}
      >
        {status}
      </p>
    </div>
  )
}

function toToolState(settings: ShellExecToolSettings): ToolOverride {
  if (settings.command.length === 0) return EMPTY_TOOL
  return {
    binary: settings.command[0] ?? '',
    args: settings.command.slice(1),
    shell: (settings.shell || '') as ToolOverride['shell'],
  }
}

function toPayload(state: ToolOverride): ShellExecToolSettings {
  // The shell menu's "Default" entry (empty shell) — or an empty template —
  // both mean "no override": the backend ignores a declared shell when the
  // command is empty (responseToShellExecTool).
  if (!state.shell || (!state.binary && state.args.length === 0)) {
    return { command: [], shell: '' }
  }
  return { command: [state.binary, ...state.args], shell: state.shell }
}

/** Client-side mirror of the backend validation (the backend stays authoritative). */
function validateTool(state: ToolOverride): string | null {
  // The shell menu's "Default" entry (empty shell) means the override is off
  // entirely, so nothing is validated.
  if (!state.shell) return null // "Default" — no override
  // A declared shell arms the override, but an empty template is still "no
  // override": the backend ignores a stray shell when the command is empty
  // (responseToShellExecTool), so emptying the binary and deleting every
  // argument row reverts to the built-in launch shape.
  if (!state.binary && state.args.length === 0) return null // no override
  if (!state.binary.trim()) return 'Binary is required when an override is set.'
  if (state.binary === COMMAND_PLACEHOLDER) return 'The binary must not be the {command} placeholder.'
  if (state.args.length === 0) return `Add at least one ${COMMAND_PLACEHOLDER} argument.`
  const placeholders = state.args.filter((a) => a === COMMAND_PLACEHOLDER).length
  if (placeholders === 0) return `Add exactly one ${COMMAND_PLACEHOLDER} argument.`
  if (placeholders > 1) return `Only one ${COMMAND_PLACEHOLDER} argument is allowed.`
  if (state.args.some((a) => a !== COMMAND_PLACEHOLDER && a.includes(COMMAND_PLACEHOLDER))) {
    return `${COMMAND_PLACEHOLDER} must be a standalone argument, not embedded in another.`
  }
  return null
}

/** Renders the effective launch command with the placeholder shown as &lt;command&gt;. */
function previewCommand(state: ToolOverride): string {
  const rendered = state.args.map((a) => (a === COMMAND_PLACEHOLDER ? '<command>' : a))
  const quote = (s: string) => (s.includes(' ') ? `"${s}"` : s)
  return [quote(state.binary), ...rendered].join(' ')
}

/** The built-in launch shape a tool keeps while no override is armed (mirrors the backend defaults). */
function builtinLaunch(toolName: string): string {
  return toolName === 'posh_exec'
    ? 'powershell.exe -NoProfile -NonInteractive -Command <command>'
    : 'bash -c <command>'
}
