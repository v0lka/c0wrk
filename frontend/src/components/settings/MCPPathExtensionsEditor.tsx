import { useState, type KeyboardEvent } from 'react'
import { FolderTree, Plus, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { sameStringList, validateMCPPathExtension } from '@/lib/mcpPathExtensions'
import { HighlightedText } from './search/HighlightedText'
import { CAPABILITIES_MCP_PATH_UNIT } from './search/settingsSearchUnits'
import { SettingHint } from './SettingHint'

interface MCPPathExtensionsEditorProps {
  /** The persisted list. Null until the first load resolves — or after a
   *  failed load: the editor then stays disabled, because saving from an
   *  unknown list would overwrite the stored one. */
  paths: string[] | null
  /** The working copy. The host owns it so a successful save or a reload
   *  resets it in one place; this component only edits it through
   *  onDraftChange. */
  draft: string[]
  onDraftChange: (next: string[]) => void
  /** Persists the WHOLE list (one call = one gateway reconfigure). Rejects
   *  with the backend's message; the draft is kept for a retry. */
  onSave: (next: string[]) => Promise<void>
  /** Disabled while any MCP save is in flight (the host's shared guard). */
  disabled: boolean
}

/**
 * The `mcp.path_extensions` editor of Settings → Capabilities → MCP Servers:
 * a chip list of directories prepended to the PATH of every stdio MCP server
 * process — the knob that lets a version-manager-managed runtime (an nvm
 * Node under a custom NVM_DIR) be found by `command: "npx"`.
 *
 * Edits are BATCHED, not committed per chip: saving reconnects every stdio
 * server, so the draft is applied through one explicit Save (Reset drops it
 * back to the persisted list). Adding a chip pre-flights the entry against
 * the backend's rule (one directory per entry: no path-list separator, no
 * whitespace, no duplicate) so a typo surfaces at the input; the backend gate
 * remains authoritative and a rejected save renders its message inline with
 * the draft intact. While the input starts with `${VAR}`, a note — not a
 * rejection — points at where that expansion comes from (the app's launch
 * environment, login-shell files only on macOS): nvm's installer exports
 * NVM_DIR in `.zshrc`, which the app never sources, so the common
 * `${NVM_DIR}/...` recipe silently points at a missing directory on a
 * default nvm install.
 */
export function MCPPathExtensionsEditor({ paths, draft, onDraftChange, onSave, disabled }: MCPPathExtensionsEditorProps) {
  const [input, setInput] = useState('')
  const [inputError, setInputError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState<string | null>(null)

  const loaded = paths !== null
  const dirty = loaded && !sameStringList(draft, paths)
  const lock = disabled || saving || !loaded

  const add = () => {
    // Trim first: a pasted directory often carries surrounding whitespace,
    // and the stored entry must satisfy the backend gate (which refuses it).
    const candidate = input.trim()
    const error = validateMCPPathExtension(candidate, draft)
    if (error) {
      setInputError(error)
      return
    }
    setInputError(null)
    setSaveError(null)
    onDraftChange([...draft, candidate])
    setInput('')
  }

  const remove = (entry: string) => {
    setSaveError(null)
    onDraftChange(draft.filter((p) => p !== entry))
  }

  const reset = () => {
    setInputError(null)
    setSaveError(null)
    onDraftChange(paths ?? [])
  }

  const save = async () => {
    if (!dirty || lock) return
    setSaving(true)
    setSaveError(null)
    try {
      await onSave(draft)
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  const handleKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault()
      add()
    }
  }

  return (
    <div className="flex flex-col gap-2 rounded-md border p-3" data-testid="mcp-path-extensions">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <FolderTree className="h-4 w-4 text-muted-foreground" />
          <span className="text-sm font-medium"><HighlightedText text={CAPABILITIES_MCP_PATH_UNIT.title} /></span>
        </div>
        <div className="flex gap-2">
          <Button variant="ghost" size="sm" onClick={reset} disabled={!dirty || lock} data-testid="mcp-path-extensions-reset">Reset</Button>
          <Button variant="default" size="sm" onClick={() => { void save() }} disabled={!dirty || lock} data-testid="mcp-path-extensions-save">
            {saving ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </div>
      <p className="text-xs text-muted-foreground">
        <HighlightedText text={CAPABILITIES_MCP_PATH_UNIT.description} />
        <SettingHint text={'Directories joined onto the FRONT of the PATH that stdio MCP servers inherit — and searched first when a bare `command` like "npx" is resolved (fl1nt resolves it against the composed child PATH at dial time, because Go looks a bare name up on the app\'s own PATH, never the child\'s) — so a runtime the app cannot find on its own (an nvm-managed Node under a custom NVM_DIR, a Homebrew prefix the login shell does not export) resolves for the spawn and the child alike. One directory per entry, in precedence order; a leading `~` and `${VAR}` references are expanded at launch from the app\'s environment — on macOS the login shell (`.zprofile` / `.zshenv`), never `.zshrc`. Saving reconnects every stdio server so the new PATH takes effect.'} />
      </p>

      {draft.length > 0 && (
        <div className="flex flex-col gap-1" data-testid="mcp-path-extensions-list">
          {draft.map((entry, i) => (
            <div key={entry} className="flex items-center gap-2 text-xs" data-testid="mcp-path-extension">
              <span className="w-5 text-right text-muted-foreground/70 tabular-nums">{i + 1}</span>
              <code className="flex-1 truncate rounded bg-muted px-2 py-1 font-mono">{entry}</code>
              <Button
                variant="ghost"
                size="sm"
                aria-label={`Remove PATH directory ${entry}`}
                title={`Remove PATH directory ${entry}`}
                className="h-5 w-5 p-0 hover:bg-destructive/20"
                onClick={() => remove(entry)}
                disabled={lock}
              >
                <X className="h-3 w-3" />
              </Button>
            </div>
          ))}
        </div>
      )}

      <div className="flex gap-2">
        <Input
          placeholder="e.g., ~/.nvm/versions/node/v20/bin"
          aria-label="New PATH directory"
          value={input}
          onChange={(e) => {
            setInput(e.target.value)
            setInputError(null)
          }}
          onKeyDown={handleKey}
          aria-invalid={inputError !== null}
          disabled={lock}
          className="h-8 text-xs font-mono"
        />
        <Button
          variant="outline"
          size="sm"
          className="h-8"
          onClick={add}
          disabled={lock || !input.trim()}
          aria-label="Add PATH directory"
          title="Add PATH directory"
        >
          <Plus className="h-3 w-3" />
        </Button>
      </div>
      {inputError && <p role="alert" className="text-xs text-destructive">{inputError}</p>}
      {input.trim().startsWith('${') && !inputError && (
        <p className="text-xs text-muted-foreground" data-testid="mcp-path-extensions-var-hint">
          {'${VAR}'} expands from the app&rsquo;s launch environment — on macOS that is the login shell
          (`.zprofile` / `.zshenv`), never `.zshrc`, where nvm&rsquo;s installer puts its NVM_DIR export: a
          default nvm install would leave this entry pointing at a missing directory. Prefer the literal
          ~/.nvm/versions/node/&lt;version&gt;/bin spelling unless the variable is exported from a
          login-shell file.
        </p>
      )}
      {saveError && <p role="alert" className="text-xs text-destructive" data-testid="mcp-path-extensions-error">{saveError}</p>}
      {!loaded && <p className="text-xs text-muted-foreground">Unavailable — the PATH extensions list could not be loaded.</p>}
    </div>
  )
}
