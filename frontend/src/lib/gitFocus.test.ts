// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import { useSessionStore } from '@/stores/sessionStore'
import type { GitPanelFocus, GitWorktree, SessionInfo } from '@/types/models'

vi.mock('@/api/git', () => ({
  getGitPanelFocus: vi.fn(),
  listProjectWorktrees: vi.fn(),
  setGitPanelFocus: vi.fn(),
}))
vi.mock('@/api/workspace', () => ({
  getSessionWorkspace: vi.fn(),
}))
vi.mock('@/lib/logger', () => ({
  logger: { warn: vi.fn(), info: vi.fn(), debug: vi.fn(), error: vi.fn() },
}))

import { getGitPanelFocus, listProjectWorktrees, setGitPanelFocus } from '@/api/git'
import { getSessionWorkspace } from '@/api/workspace'
import { logger } from '@/lib/logger'
import { focusSessionWorkspace } from './gitFocus'

const mainFocus: GitPanelFocus = {
  path: '/ws/p1',
  name: 'p1',
  kind: 'main',
  managed: false,
  pinned: false,
}

function makeSession(workspacePath: string): SessionInfo {
  return {
    id: 's1',
    project_id: 'p1',
    name: 'Session',
    created_at: '2026-01-01T00:00:00Z',
    last_active_at: '2026-01-01T00:00:00Z',
    archived: false,
    pinned: false,
    active: true,
    total_input_tokens: 0,
    total_output_tokens: 0,
    model: '',
    family: '',
    has_unfinished_task: false,
    unfinished_task_status: '',
    workspace_binding: {
      kind: 'managed_worktree',
      workspace_path: workspacePath,
      worktree_name: 's-abcdef01',
      branch: 'feature',
    },
  } as SessionInfo
}

const worktrees: GitWorktree[] = [
  {
    path: '/ws/p1',
    name: 'p1',
    kind: 'main',
    head: 'sha',
    managed: false,
    pinned: false,
    is_focus: true,
  },
]

describe('focusSessionWorkspace', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useGitPanelStore.setState({ focus: null, worktrees: [] })
    useSessionStore.setState({ sessions: null, activeSessionId: null })
    vi.mocked(getGitPanelFocus).mockResolvedValue(mainFocus)
    vi.mocked(listProjectWorktrees).mockResolvedValue(worktrees)
  })

  it("applies the active session's workspace as the Git-panel focus", async () => {
    const tree = '/ws/p1/.worktrees/s-abcdef01'
    useSessionStore.setState({ sessions: [makeSession(tree)], activeSessionId: 's1' })
    vi.mocked(getSessionWorkspace).mockResolvedValue(tree)
    vi.mocked(setGitPanelFocus).mockResolvedValue(undefined)

    await focusSessionWorkspace()

    expect(setGitPanelFocus).toHaveBeenCalledTimes(1)
    expect(setGitPanelFocus).toHaveBeenCalledWith(tree)
    expect(useGitPanelStore.getState().focus).toEqual(mainFocus)
  })

  it('resets to the project checkout when the session target is refused', async () => {
    // The backend rejects a target that is not a worktree of the active
    // project and KEEPS its previous focus — without the reset the panel
    // would stay on another session's tree while this session is active.
    const staleTree = '/ws/p1/.worktrees/s-stale999'
    useSessionStore.setState({ sessions: [makeSession(staleTree)], activeSessionId: 's1' })
    vi.mocked(getSessionWorkspace).mockResolvedValue(staleTree)
    vi.mocked(setGitPanelFocus).mockRejectedValueOnce(new Error('not a worktree of the active project'))
    vi.mocked(setGitPanelFocus).mockResolvedValueOnce(undefined)

    await expect(focusSessionWorkspace()).resolves.toBe(true)

    expect(setGitPanelFocus).toHaveBeenCalledTimes(2)
    expect(setGitPanelFocus).toHaveBeenNthCalledWith(1, staleTree)
    expect(setGitPanelFocus).toHaveBeenNthCalledWith(2, '')
    expect(logger.warn).toHaveBeenCalledWith(
      'focusing the git panel on the session worktree failed; resetting to the project checkout',
      expect.any(Error),
    )
    // The mirrored state follows the backend's resolved focus either way.
    expect(useGitPanelStore.getState().focus).toEqual(mainFocus)
  })

  it('still refreshes the mirror when the reset itself is refused', async () => {
    const staleTree = '/ws/p1/.worktrees/s-stale999'
    useSessionStore.setState({ sessions: [makeSession(staleTree)], activeSessionId: 's1' })
    vi.mocked(getSessionWorkspace).mockResolvedValue(staleTree)
    vi.mocked(setGitPanelFocus).mockRejectedValue(new Error('listing worktrees failed'))

    await expect(focusSessionWorkspace()).resolves.toBe(true)

    expect(setGitPanelFocus).toHaveBeenCalledTimes(2)
    expect(logger.warn).toHaveBeenCalledWith(
      'resetting the git panel focus to the project checkout failed',
      expect.any(Error),
    )
    expect(useGitPanelStore.getState().focus).toEqual(mainFocus)
  })
})
