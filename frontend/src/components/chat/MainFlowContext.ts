import { createContext } from 'react'

/**
 * Propagates whether tool cards in the current render scope sit on the MAIN
 * chat flow down into the renderer registry (see ToolCard): only main-flow
 * wait-family cards offer the "Interrupt wait" header action. Nested
 * renderers (SubAgentBlock / PlanStepBlock children, bookmark previews) render
 * ChatMessageRenderer with mainFlow=false, so their tool cards never offer it.
 *
 * Default false — fail-closed: a ToolCard rendered outside any provider (no
 * ChatMessageRenderer above it) shows no button, exactly like the unpassed
 * prop it replaces.
 *
 * Kept in its own file (not alongside components in ChatMessageRenderer.tsx) so
 * the components file only exports components and fast-refresh keeps working.
 */
export const MainFlowContext = createContext(false)
