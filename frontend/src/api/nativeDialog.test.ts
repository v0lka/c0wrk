import { beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest'
import { logger } from '@/lib/logger'
import { useNativeDialogBusy } from './nativeDialog'
import { pickDirectory } from './projects'
import { pickStudyDocument } from './papers'
import { pickAttachmentFiles } from './attachments'
import { pickAndImportThemes } from './themes'
import { saveMessageAsMarkdown } from './files'
import { saveAnswerArtifactExport, saveAnswerArtifactHTML } from './answerPresent'
import { defaultExportOptions, exportSession, pickSessionArchive } from './sessionTransfer'

const app = vi.hoisted(() => ({
  PickDirectory: vi.fn(),
  PickStudyDocument: vi.fn(),
  PickAttachmentFiles: vi.fn(),
  PickAndImportThemes: vi.fn(),
  SaveMessageAsMarkdown: vi.fn(),
  SaveAnswerArtifactExport: vi.fn(),
  SaveAnswerArtifactHTML: vi.fn(),
  ExportSession: vi.fn(),
  PickSessionArchive: vi.fn(),
}))
vi.mock('./runtime', () => ({ getApp: () => app }))

describe('native dialog RPCs', () => {
  beforeEach(() => {
    for (const method of Object.values(app)) method.mockReset()
  })

  it('drops repeated and cross-kind requests without sharing the selection or queuing another dialog', async () => {
    let finish!: (path: string) => void
    const pending = new Promise<string>((resolve) => { finish = resolve })
    app.PickDirectory.mockReturnValueOnce(pending).mockResolvedValue('/unexpected')
    const first = pickDirectory()
    try {
      await expect(pickDirectory()).resolves.toBe('')
      await expect(pickStudyDocument()).resolves.toBeNull()
      await expect(pickAttachmentFiles()).resolves.toEqual([])
      await expect(pickAndImportThemes()).resolves.toBeNull()
      await expect(saveMessageAsMarkdown('message')).resolves.toBe('')
      await expect(saveAnswerArtifactExport('text', 'payload')).resolves.toBeNull()
      await expect(saveAnswerArtifactHTML('id', 'theme')).resolves.toBeNull()
      await expect(exportSession('id', defaultExportOptions)).resolves.toBeNull()
      await expect(pickSessionArchive()).resolves.toBeNull()
    } finally {
      finish('/work/project')
      await expect(first).resolves.toBe('/work/project')
    }
    expect(app.PickDirectory).toHaveBeenCalledTimes(1)
    for (const method of Object.values(app)) {
      if (method !== app.PickDirectory) expect(method).not.toHaveBeenCalled()
    }
    app.SaveMessageAsMarkdown.mockResolvedValueOnce('/work/message.md')
    await expect(saveMessageAsMarkdown('message')).resolves.toBe('/work/message.md')
  })

  it('explains a blocked picker until the active export settles, even on failure', async () => {
    const debug = vi.spyOn(logger, 'debug').mockImplementation(() => {})
    onTestFinished(() => debug.mockRestore())
    let fail!: (reason: Error) => void
    app.ExportSession.mockReturnValueOnce(new Promise((_, reject) => { fail = reject }))
    const exporting = exportSession('private-id', defaultExportOptions)
    try {
      expect(useNativeDialogBusy.getState()).toBe(false)
      await expect(pickAttachmentFiles()).resolves.toEqual([])
      expect(app.PickAttachmentFiles).not.toHaveBeenCalled()
      expect(useNativeDialogBusy.getState()).toBe(true)
      expect(debug.mock.calls).toEqual([['Native dialog request ignored while another operation is pending']])
    } finally {
      fail(new Error('export failed'))
      await expect(exporting).rejects.toThrow('export failed')
    }
    expect(useNativeDialogBusy.getState()).toBe(false)
    app.PickAttachmentFiles.mockResolvedValueOnce(['/work/file'])
    await expect(pickAttachmentFiles()).resolves.toEqual(['/work/file'])
  })

  it('releases the guard on rejection, synchronous throw and cancellation', async () => {
    const failure = new Error('picker failed')
    app.PickSessionArchive.mockRejectedValueOnce(failure)
      .mockImplementationOnce(() => { throw failure })
      .mockResolvedValueOnce('')
      .mockResolvedValueOnce('/work/session.zip')
    await expect(pickSessionArchive()).rejects.toBe(failure)
    await expect(pickSessionArchive()).rejects.toBe(failure)
    await expect(pickSessionArchive()).resolves.toBeNull()
    await expect(pickSessionArchive()).resolves.toBe('/work/session.zip')
  })
})
