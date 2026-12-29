// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MCPPathExtensionsEditor } from './MCPPathExtensionsEditor'

// The editor is CONTROLLED: the host (MCPSettings) owns the draft and resets
// it after a save or reload. The harness below mirrors that contract with a
// useState draft so the chips re-render from the host's state exactly as they
// do in the real section — the editor itself never mutates the draft.
type onSaveFn = (next: string[]) => Promise<void>

function Host({ paths, onSave, disabled }: { paths: string[] | null; onSave: onSaveFn; disabled?: boolean }) {
  const [draft, setDraft] = useState(paths ?? [])
  return (
    <MCPPathExtensionsEditor
      paths={paths}
      draft={draft}
      onDraftChange={setDraft}
      onSave={onSave}
      disabled={disabled ?? false}
    />
  )
}

let container: HTMLDivElement
let root: Root
const originalUserAgent = navigator.userAgent

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => { root.unmount() })
  container.remove()
  document.body.innerHTML = ''
  Object.defineProperty(navigator, 'userAgent', { configurable: true, value: originalUserAgent })
  vi.unstubAllGlobals()
})

function pinUserAgent(userAgent: string): void {
  Object.defineProperty(navigator, 'userAgent', { configurable: true, value: userAgent })
}

/** Mount with a fresh resolved onSave mock and return it for assertions. */
async function mount(props: { paths?: string[] | null; disabled?: boolean } = {}): Promise<ReturnType<typeof vi.fn<onSaveFn>>> {
  const onSave = vi.fn<onSaveFn>(async () => undefined)
  await act(async () => {
    root.render(<Host paths={props.paths === undefined ? ['/opt/nvm/bin'] : props.paths} onSave={onSave} disabled={props.disabled} />)
  })
  return onSave
}

function input(): HTMLInputElement {
  const el = container.querySelector<HTMLInputElement>('input[aria-label="New PATH directory"]')
  if (!el) throw new Error('PATH directory input not found')
  return el
}

/** A button by its aria-label (icon buttons) or visible text (text buttons). */
function button(label: string): HTMLButtonElement {
  const el = Array.from(container.querySelectorAll('button'))
    .find((b) => b.getAttribute('aria-label') === label || b.textContent?.trim() === label)
  if (!el) throw new Error(`button ${label} not found`)
  return el
}

// The Save button by its stable test id — its visible text flips to
// "Saving…" mid-flight, so a text match would miss it exactly then.
function saveButton(): HTMLButtonElement {
  const el = container.querySelector<HTMLButtonElement>('[data-testid="mcp-path-extensions-save"]')
  if (!el) throw new Error('Save button not found')
  return el
}

function resetButton(): HTMLButtonElement {
  const el = container.querySelector<HTMLButtonElement>('[data-testid="mcp-path-extensions-reset"]')
  if (!el) throw new Error('Reset button not found')
  return el
}

function chips(): string[] {
  return Array.from(container.querySelectorAll<HTMLElement>('[data-testid="mcp-path-extension"] code'))
    .map((el) => el.textContent ?? '')
}

function alerts(): string[] {
  return Array.from(container.querySelectorAll<HTMLElement>('[role="alert"]')).map((el) => el.textContent ?? '')
}

/** Type into a controlled input via the native setter (the repo idiom). */
function typeInto(value: string) {
  const el = input()
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
  if (!setter) throw new Error('native input setter not found')
  act(() => {
    setter.call(el, value)
    el.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

async function addViaButton(value: string) {
  typeInto(value)
  await act(async () => { button('Add PATH directory').click() })
}

async function addViaEnter(value: string) {
  typeInto(value)
  await act(async () => { input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })) })
}

async function removeChip(entry: string) {
  await act(async () => { button(`Remove PATH directory ${entry}`).click() })
}

async function clickSave() {
  await act(async () => { saveButton().click() })
}

describe('MCPPathExtensionsEditor', () => {
  it('renders one chip per draft entry, in order, with Save and Reset disabled while the draft matches the persisted list', async () => {
    const onSave = await mount({ paths: ['/opt/nvm/bin', '~/.local/bin'] })

    expect(chips()).toEqual(['/opt/nvm/bin', '~/.local/bin'])
    expect(container.textContent).toContain('Executable PATH')
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)
    expect(onSave).not.toHaveBeenCalled()
  })

  it('adds a directory through the + button TRIMMED, and Save sends the full list in exactly one call', async () => {
    const onSave = await mount()

    await addViaButton('  ~/.nvm/versions/node/v20/bin  ')
    expect(chips()).toEqual(['/opt/nvm/bin', '~/.nvm/versions/node/v20/bin'])
    expect(input().value).toBe('')
    // Adding alone is a draft edit, not a commit: nothing is persisted yet.
    expect(onSave).not.toHaveBeenCalled()
    expect(saveButton().disabled).toBe(false)
    expect(resetButton().disabled).toBe(false)

    await clickSave()
    expect(onSave).toHaveBeenCalledExactlyOnceWith(['/opt/nvm/bin', '~/.nvm/versions/node/v20/bin'])
  })

  it('adds a directory on Enter', async () => {
    await mount()
    await addViaEnter('/usr/local/bin')
    expect(chips()).toEqual(['/opt/nvm/bin', '/usr/local/bin'])
    expect(input().value).toBe('')
  })

  it('removes a chip and Save sends the list without it', async () => {
    const onSave = await mount({ paths: ['/opt/nvm/bin', '/usr/local/bin'] })

    await removeChip('/opt/nvm/bin')
    expect(chips()).toEqual(['/usr/local/bin'])
    expect(onSave).not.toHaveBeenCalled()

    await clickSave()
    expect(onSave).toHaveBeenCalledExactlyOnceWith(['/usr/local/bin'])
  })

  it('removing the last chip leaves an empty draft that Save persists as an empty list', async () => {
    const onSave = await mount({ paths: ['/opt/nvm/bin'] })

    await removeChip('/opt/nvm/bin')
    expect(chips()).toEqual([])
    expect(saveButton().disabled).toBe(false)

    await clickSave()
    expect(onSave).toHaveBeenCalledExactlyOnceWith([])
  })

  it('sends nothing when there are no edits: Save stays disabled and a forced click does not reach onSave', async () => {
    const onSave = await mount()

    expect(saveButton().disabled).toBe(true)
    await clickSave()
    expect(onSave).not.toHaveBeenCalled()
  })

  it('rejects an entry carrying the PATH separator inline — no chip, no save, the input flagged invalid', async () => {
    const onSave = await mount()

    await addViaButton('/opt/bin:/usr/bin')
    expect(chips()).toEqual(['/opt/nvm/bin'])
    expect(alerts().some((t) => t.includes('PATH separator'))).toBe(true)
    expect(input().getAttribute('aria-invalid')).toBe('true')
    // The rejected text stays in the input for correction.
    expect(input().value).toBe('/opt/bin:/usr/bin')
    expect(onSave).not.toHaveBeenCalled()

    // Typing again clears the inline error (onChange resets it).
    typeInto('/opt/other')
    expect(alerts()).toEqual([])
  })

  it('applies the Windows separator rule under a Windows user-agent: ";" is rejected and ":" is accepted', async () => {
    // The backend gate keys on os.PathListSeparator, so the client mirror
    // follows the host platform: the same entry is a violation on one and a
    // plain directory on the other.
    pinUserAgent('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36')
    await mount()

    await addViaButton('C:\\tools\\bin;D:\\tools\\bin')
    expect(chips()).toEqual(['/opt/nvm/bin'])
    expect(alerts().some((t) => t.includes('PATH separator'))).toBe(true)

    await addViaButton('C:\\tools\\bin')
    expect(chips()).toEqual(['/opt/nvm/bin', 'C:\\tools\\bin'])
    expect(alerts()).toEqual([])
  })

  it('rejects a duplicate of an existing entry inline', async () => {
    const onSave = await mount()

    await addViaButton('/opt/nvm/bin')
    expect(alerts().some((t) => t.includes('already in the list'))).toBe(true)
    expect(chips()).toEqual(['/opt/nvm/bin'])
    expect(onSave).not.toHaveBeenCalled()
  })

  it('keeps Add disabled for a blank entry — nothing to add, nothing to validate', async () => {
    await mount()
    typeInto('   ')
    expect(button('Add PATH directory').disabled).toBe(true)
    expect(alerts()).toEqual([])
  })

  it('renders a rejected save inline, keeps the chips editable and allows a retry', async () => {
    const onSave = await mount()
    onSave.mockRejectedValueOnce(new Error('mcp.path_extensions[1] duplicates mcp.path_extensions[0]'))
    await addViaButton('/usr/local/bin')

    await clickSave()
    expect(onSave).toHaveBeenCalledTimes(1)
    const inline = container.querySelector<HTMLElement>('[data-testid="mcp-path-extensions-error"]')
    expect(inline?.textContent).toContain('duplicates mcp.path_extensions[0]')
    expect(inline?.getAttribute('role')).toBe('alert')
    // The draft survives the rejection and the controls stay usable: Save
    // remains available for the retry, and typing re-enables Add (it is
    // disabled only while the input is empty).
    expect(chips()).toEqual(['/opt/nvm/bin', '/usr/local/bin'])
    expect(input().disabled).toBe(false)
    expect(saveButton().disabled).toBe(false)
    expect(saveButton().textContent).toBe('Save')
    typeInto('/another/bin')
    expect(button('Add PATH directory').disabled).toBe(false)

    await clickSave()
    expect(onSave).toHaveBeenCalledTimes(2)
    expect(container.querySelector('[data-testid="mcp-path-extensions-error"]')).toBeNull()
  })

  it('disables every control while its save is in flight and re-enables them once it settles', async () => {
    const onSave = await mount()
    let complete!: () => void
    onSave.mockImplementationOnce(() => new Promise<void>((resolve) => { complete = resolve }))
    await addViaButton('/usr/local/bin')

    await clickSave()
    expect(saveButton().textContent).toContain('Saving')
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)
    expect(input().disabled).toBe(true)
    expect(button('Add PATH directory').disabled).toBe(true)
    expect(button('Remove PATH directory /opt/nvm/bin').disabled).toBe(true)
    expect(onSave).toHaveBeenCalledTimes(1)

    await act(async () => { complete() })
    expect(saveButton().textContent).toBe('Save')
    expect(input().disabled).toBe(false)
    // Add is enabled again once there is text to add (it is disabled only
    // while the input is empty, which it is after the add above).
    typeInto('/another/bin')
    expect(button('Add PATH directory').disabled).toBe(false)
    expect(container.querySelector('[data-testid="mcp-path-extensions-error"]')).toBeNull()
  })

  it('resets a dirty draft back to the persisted list and clears a pending input error', async () => {
    const onSave = await mount()

    await addViaButton('/usr/local/bin')
    await removeChip('/opt/nvm/bin')
    await addViaButton('/bad:/entry')
    expect(alerts().length).toBe(1)
    expect(resetButton().disabled).toBe(false)

    await act(async () => { resetButton().click() })
    expect(chips()).toEqual(['/opt/nvm/bin'])
    expect(alerts()).toEqual([])
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)
    expect(onSave).not.toHaveBeenCalled()
  })

  it('is fully disabled, with the unavailable notice, while the list has not loaded (paths null)', async () => {
    const onSave = await mount({ paths: null })

    expect(container.textContent).toContain('Unavailable — the PATH extensions list could not be loaded.')
    expect(chips()).toEqual([])
    expect(input().disabled).toBe(true)
    expect(button('Add PATH directory').disabled).toBe(true)
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)
    // A disabled Save cannot fire even when clicked programmatically.
    await clickSave()
    expect(onSave).not.toHaveBeenCalled()
  })

  it("honours the host's shared save guard (disabled): no add, remove, reset or save goes through", async () => {
    const onSave = await mount({ paths: ['/opt/nvm/bin'], disabled: true })

    expect(input().disabled).toBe(true)
    expect(button('Add PATH directory').disabled).toBe(true)
    expect(button('Remove PATH directory /opt/nvm/bin').disabled).toBe(true)
    expect(saveButton().disabled).toBe(true)
    expect(resetButton().disabled).toBe(true)

    await act(async () => {
      button('Remove PATH directory /opt/nvm/bin').click()
      saveButton().click()
      resetButton().click()
    })
    expect(chips()).toEqual(['/opt/nvm/bin'])
    expect(onSave).not.toHaveBeenCalled()
  })

  // The `${VAR}` expansion source is the one recipe that silently breaks for
  // the feature's motivating user: nvm exports NVM_DIR in .zshrc, which the
  // app never sources, so a `${NVM_DIR}/...` entry resolves to a missing
  // directory with no error anywhere. The hint is a note, not a rejection —
  // the entry itself is valid.
  describe('${VAR} pre-flight hint', () => {
    function varHint(): HTMLElement | null {
      return container.querySelector<HTMLElement>('[data-testid="mcp-path-extensions-var-hint"]')
    }

    it('explains where a ${VAR}-prefixed entry expands from while it is typed', async () => {
      await mount()
      typeInto('${NVM_DIR}/versions/node/v22/bin')

      expect(varHint()).not.toBeNull()
      expect(varHint()?.textContent).toContain('login shell')
      expect(varHint()?.textContent).toContain('.zshrc')
      expect(varHint()?.textContent).toContain('NVM_DIR')
      // It is a note, not an alert: nothing is rejected.
      expect(alerts()).toEqual([])
    })

    it('appears only while the input starts with ${ — literal entries and a cleared input show nothing', async () => {
      await mount()
      typeInto('~/.nvm/versions/node/v22/bin')
      expect(varHint()).toBeNull()

      typeInto('${NVM_DIR}/bin')
      expect(varHint()).not.toBeNull()

      typeInto('')
      expect(varHint()).toBeNull()
    })

    it('yields to a validation error and never blocks adding the entry', async () => {
      await mount()
      // An error in the input slot wins over the note. Validation runs on
      // Add — the failed add leaves the input in place with its error.
      await addViaButton('${EXT_A}:${EXT_B}')
      expect(varHint()).toBeNull()
      expect(alerts()[0]).toContain('One directory per entry')

      // A well-formed ${VAR} entry is valid: it joins the list, and the
      // hint clears together with the input.
      await addViaButton('${NVM_DIR}/versions/node/v22/bin')
      expect(chips()).toEqual(['/opt/nvm/bin', '${NVM_DIR}/versions/node/v22/bin'])
      expect(varHint()).toBeNull()
    })
  })
})
