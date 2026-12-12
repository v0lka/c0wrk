# Keyboard Help (F1)

## Role

The F1 keyboard-shortcuts help modal: the app-level catalog of the chords worth telling users about — the non-guessable app behavior, never the everyday input conventions — plus the Shift+click mouse-modifier gestures, opened by the F1 hotkey and by two icon buttons — the status-bar keyboard icon and the sidebar-header circled question.

## Key Files

- `frontend/src/hooks/useKeyboardHelpHotkey.ts` — the F1 toggle (window-level keydown, mounted in AppLayout next to `useSearchHotkey`)
- `frontend/src/components/keyboardHelp/KeyboardHelpModal.tsx` — the modal view (mounted at the App root next to `SettingsModal`)
- `frontend/src/components/keyboardHelp/keyboardHelpRows.ts` — the row data; the single source of the rendered copy
- `frontend/src/stores/keyboardHelpStore.ts` — the `open` flag shared by the hotkey and both entry buttons
- `frontend/src/components/layout/StatusBar.tsx` — the icon-button entry (rightmost element of the status bar)
- `frontend/src/components/layout/SidebarHeader.tsx` — the icon-button entry (circled question, immediately left of the Settings gear)

## Behavior

### Curation policy (what earns a row)

The modal documents only shortcuts a user **cannot guess** from OS/browser/messenger conventions and that act at the **app level** (not inside a single field). Everything guessable is deliberately excluded: Enter-to-send and Shift+Enter, arrow/Tab navigation and activation, Escape-to-close, Ctrl/Cmd+Z undo, autocomplete arrows, terminal chords (the PTY owns them). Adding a row that documents a guessable convention is a defect of this spec; so is removing the rows below without replacing what taught the gesture.

### The F1 hotkey

- Plain F1 only: `key === 'F1'` with **no** modifiers — Ctrl/Cmd/Alt/Shift + F1 belong to the OS/app and are never consumed. F1 is a **named key**: it prints no character, so no keyboard layout can disguise it — there is no printed-character/physical-code pair to match (unlike the letter chords in `useSearchHotkey`/`cmChatKeymap`).
- The key **toggles**: open → close, close → open. Auto-repeat (key held) is ignored — one press is one toggle. `preventDefault` runs only after every guard passes, replacing the browser's own F1 help page.
- **Terminal yield**: while the embedded terminal holds focus (`isTerminalKeyEvent`, the `data-terminal-root` container), F1 is left untouched — F1 is the classic TUI help key (mc, htop), and the PTY owns the keystroke. No other surface yields: nothing in the file viewer binds F1, and help is app-level.
- Mounted in `AppLayout` (the hotkey hub, next to `useTabHotkeys`/`useSearchHotkey`); the modal itself mounts at the App root next to `SettingsModal` so app-phase remounts never dismiss it mid-read.

### The modal

- A Radix `Dialog` (standard close button, Escape, focus trap) with zoom-safe scroll: `max-h-[calc(var(--ui-vh)*0.85)]` (the `--ui-vh` primitive, never a raw viewport unit).
- Two platform columns — **macOS** / **Windows & Linux** — rendered for every user (documentation, not platform detection). Rows whose chords are named keys or mouse gestures identical everywhere (Enter/Esc in search, panel resize, Shift+click) carry `shared` and render one cell spanning both columns; every other row carries both `mac` and `win` chord lists.
- The **Workspace tabs** section renders only while the effective tabs flag (`selectEffectiveTabsEnabled`) is on: with the tab bar hidden the cycling chords are inert, and the modal never advertises dead keys. All other sections are unconditional.
- Footer: the F1 hint (both icon buttons open it too) and the layout-independence note (every listed shortcut works in Cyrillic/German/Dvorak layouts — the letter chords via their printed-character/physical-code matchers, the tab pair by physical `code`).

### The documented catalog

| Section | Row | Chords |
| ------- | --- | ------ |
| Chat | Search the conversation | Ctrl/Cmd+F (useSearchHotkey; yields to terminal + file viewer — stated in the row's note) |
| Chat | Search navigation | Enter / Shift+Enter / Esc inside the search panel (next / previous / return, query kept) |
| Chat | Add a line break without sending | Cmd/Ctrl+Enter in the message field (CodeMirror `insertBlankLine` — the messenger-muscle-memory warning) |
| Git | Commit from the message field | Cmd/Ctrl+Enter (the chat/Git asymmetry the modal exists to explain) |
| Workspace tabs | Switch workspace tab | Cmd+Shift+] / [ (+Ctrl+Tab) on macOS; Ctrl+Tab / Ctrl+Shift+Tab (+Ctrl+PageDown/PageUp) elsewhere |
| Interface | Zoom the interface | Cmd/Ctrl + / − (also mouse wheel; reset via the scale HUD) |
| Panels | Resize panels | Tab to a divider, then arrows (↑/↓ input panel, ←/→ sidebar/viewer), Shift = 50px step, Home/End extremes in the CHAT sidebar |
| Shift + click | Save a message as a file | Shift held turns a message's Copy button into Save (a .md download) |
| Shift + click | Run an action in a new session | Shift+click on Research/Specs/Papers action buttons |

### The Shift+click → new-session gesture (the row the modal documents)

Session-initiating action buttons in the Research, Specs, and Papers panels thread `event.shiftKey` into the send options as `{ newSession: true }` — the prompt dispatches to a **separate session** instead of the current one. Implementation sites: Research (`ResearchQuickActions`, `ResearchHypothesisPicker`, `ResearchNextStep`, `PriorArtRow`'s deep-read), Specs (`SpecsEmptyState`, `SpecsFindings`, `SpecsHeader`'s fix-findings, `SpecsQuickActions`, `SpecsSectionTree`, all funneling through `useSpecsDispatch`), Papers (`PapersView`'s Deepen / Compare / Propose / Compare-selected). Adding the gesture to a new surface belongs in that surface's own spec; this spec only promises the modal keeps documenting it.

## Invariants

- The hotkey matches plain F1 only; any modifier chord with F1 stays untouched, and the terminal yield leaves the keystroke unprevented.
- The modal's copy comes entirely from `keyboardHelpRows.ts` (data, not inline JSX text) — changing a hotkey's implementation without updating its row, or vice versa, is spec-code drift; the row ids are pinned by `keyboardHelpRows.test.ts` and the render assertions in `KeyboardHelpModal.test.tsx`.
- The Workspace-tabs section's visibility always equals the effective tabs flag at render time.
- Both entry buttons are icon-only with the native `title` "Keyboard shortcuts (F1)" (button-tooltips R1; neither ever renders disabled, so no Radix wrapper).
- The modal renders nothing while closed — no portal content, no focus effects.

## Related Specs

- [tabs.md](tabs.md) — the tab-cycling chords and the `tabsEnabled` flag scope the gated section documents
- [chat-search.md](chat-search.md) — the Ctrl/Cmd+F entry and the search-mode navigation the Chat rows document
- [ui-scale.md](ui-scale.md) — the zoom chords and the `--ui-vh` sizing the modal itself uses
- [button-tooltips.md](button-tooltips.md) — the entry buttons' title channel
- [stores.md](stores.md) — the `keyboardHelpStore` catalog entry
