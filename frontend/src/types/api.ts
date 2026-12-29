// RPC method type signatures — grouped by domain

import type {
  ProjectInfo, SessionInfo, ChatMessage, TokenInfo,
  FileEntry, GitStatusEntry, ConfigResponse, SecuritySettingsResponse,
  LLMFullConfigRequest, SearchSettingsRequest,
  GetProviderTLSCertificateRequest, TLSCertificateResponse,
  MCPServerStatus, MCPServerConfig, ToolInfo,
  AttachmentInfoUI, PasteResultUI,
} from './models'

export interface ProjectAPI {
  createProject(name: string, externalPath?: string): Promise<ProjectInfo>
  deleteProject(id: string): Promise<void>
  renameProject(id: string, name: string): Promise<void>
  listProjects(): Promise<ProjectInfo[]>
  switchProject(id: string): Promise<void>
  pickDirectory(): Promise<string>
  /** Archive/unarchive a project (ADR-169 D1) — a backend-side toggle: the
   *  flag's new value is read from a fresh row, so a retry after a failure
   * re-applies the same idempotent flip. */
  archiveProject(id: string): Promise<void>
}

/** Flat, camelCase deletion decisions the UI collects from the user. The API
 *  wrapper maps them onto the backend's snake_case SessionDeleteOptions —
 *  neither decision is ever taken implicitly. When a required decision is
 *  missing the backend refuses with a `session deletion blocked: <reason>
 *  (confirm via <option>)` error (see `parseSessionDeleteBlock`) and the
 *  session stays fully intact and retryable. */
export interface SessionDeleteOptionsUI {
  /** Confirm discarding uncommitted changes in the session's managed worktree. */
  confirmUncommittedLoss?: boolean
  /** Authorize unlocking and removing a locked worktree. */
  unlockLockedTree?: boolean
}

export interface SessionAPI {
  createSession(): Promise<SessionInfo>
  deleteSession(id: string): Promise<void>
  deleteSessionWithOptions(id: string, options?: SessionDeleteOptionsUI): Promise<void>
  listSessions(): Promise<SessionInfo[]>
  renameSession(id: string, name: string): Promise<void>
  archiveSession(id: string): Promise<void>
  /** Archive a session carrying the user's explicit worktree decisions —
   *  the typed counterpart of `ArchiveSessionWithOptions` (ADR-169 D2). Like
   *  `deleteSessionWithOptions`, a missing decision refuses with a
   *  `session deletion blocked: <reason> (confirm via <option>)` error that
   *  must reach the caller intact. */
  archiveSessionWithOptions(id: string, options?: SessionDeleteOptionsUI): Promise<void>
}

export interface ChatAPI {
  sendMessage(sessionId: string, text: string, mode: string, activeSkills?: string[], activeAgents?: string[], modelOverride?: string, reasoningOverride?: string): Promise<void>
  cancelTask(sessionId: string): Promise<void>
  cancelUnfinishedTask(sessionId: string): Promise<void>
  getSessionHistory(sessionId: string): Promise<ChatMessage[]>
  getSessionTokens(sessionId: string): Promise<TokenInfo>
  resumeTask(sessionId: string, modelOverride?: string, reasoningOverride?: string): Promise<void>
}

export interface WorkspaceAPI {
  getSessionWorkspace(sessionId: string): Promise<string>
  listDirectory(path: string, recursive?: boolean): Promise<FileEntry[]>
  getGitStatus(path: string): Promise<Record<string, GitStatusEntry>>
  getGitStatusLite(path: string): Promise<Record<string, GitStatusEntry>>
  watchDirectory(path: string): Promise<void>
  unwatchDirectory(path: string): Promise<void>
  readFile(filePath: string): Promise<string>
  getFileDiff(filePath: string): Promise<string>
  getFileIcon(filePath: string): Promise<{ icon: string; icon_color: string }>
}

export interface ConfigAPI {
  getConfig(): Promise<ConfigResponse>
  getSecuritySettings(): Promise<SecuritySettingsResponse>
  updateSecuritySettings(settings: SecuritySettingsResponse): Promise<void>
  updateLLMConfig(req: LLMFullConfigRequest): Promise<void>
  getProviderTLSCertificate(req: GetProviderTLSCertificateRequest): Promise<TLSCertificateResponse>
  updateSearchSettings(settings: SearchSettingsRequest): Promise<void>
  getLogLevel(): Promise<string>
  setLogLevel(level: string): Promise<void>
  getNotificationBannerTimeout(): Promise<number>
  setNotificationBannerTimeout(seconds: number): Promise<void>
  updateExperimentalFeatures(enabled: boolean): Promise<void>
}

export interface McpAPI {
  getMCPStatus(): Promise<MCPServerStatus[]>
  getMCPServers(): Promise<Record<string, MCPServerConfig>>
  updateMCPServers(servers: Record<string, MCPServerConfig>): Promise<void>
  getToolList(): Promise<ToolInfo[]>
  listProviderModels(req: import('./models').ListProviderModelsRequest): Promise<string[]>
}

export interface AttachmentAPI {
  pickAttachmentFiles(): Promise<string[]>
  attachFiles(sessionId: string, paths: string[]): Promise<AttachmentInfoUI[]>
  /** Stage an in-memory file (the web-transport upload path: a browser file
   *  pick or HTML5 drag-drop has no absolute path) as a pending attachment.
   *  `data` travels base64-encoded over both bridges (Go []byte). The backend
   *  runs the full AttachFiles pipeline, so the returned AttachmentInfo list
   *  is identical to attachFiles' for the same content. */
  attachFileContent(sessionId: string, fileName: string, mimeType: string, data: string): Promise<AttachmentInfoUI[]>
  removeAttachment(sessionId: string, attachmentId: string): Promise<void>
  getAttachments(sessionId: string): Promise<AttachmentInfoUI[]>
  /** Probe the system clipboard (image → files → text) and stage the
   *  highest-priority content as a pending attachment. The discriminant `kind`
   *  determines what happened (image staged/rejected, files staged, or text
   *  returned for the chat input). supportsVision gates image staging. */
  pasteFromClipboard(sessionId: string, supportsVision: boolean): Promise<PasteResultUI>
}
