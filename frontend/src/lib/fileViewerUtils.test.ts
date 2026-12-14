import { describe, it, expect } from 'vitest'
import {
  documentKind,
  fileNameFromPath,
  isBinaryContent,
  isDocumentFilePath,
  isImageFilePath,
  restoreScrollTop,
} from './fileViewerUtils'

describe('fileNameFromPath', () => {
  it('extracts the basename from a regular path', () => {
    expect(fileNameFromPath('src/components/Button.tsx')).toBe('Button.tsx')
  })

  it('returns the path itself when it has no slashes', () => {
    expect(fileNameFromPath('README.md')).toBe('README.md')
  })

  it('title-cases the label for a c0wrk: synthetic path', () => {
    expect(fileNameFromPath('c0wrk:review')).toBe('Review')
  })

  it('renders "Commit <short-sha>" for a c0wrk:commit:<sha> path', () => {
    expect(fileNameFromPath('c0wrk:commit:abcdef1234567890')).toBe('Commit abcdef1')
  })

  it('handles a full 40-char SHA in the commit path', () => {
    const sha = '0123456789abcdef0123456789abcdef01234567'
    expect(fileNameFromPath(`c0wrk:commit:${sha}`)).toBe('Commit 0123456')
  })

  it('appends the basename for the commit-file variant', () => {
    expect(fileNameFromPath('c0wrk:commit:abcdef1234567890/src/deep/Button.tsx')).toBe(
      'Commit abcdef1 · Button.tsx',
    )
    expect(fileNameFromPath('c0wrk:commit:abcdef1234567890/README.md')).toBe(
      'Commit abcdef1 · README.md',
    )
  })

  it('renders "Git History" for the c0wrk:graph viewer tab', () => {
    expect(fileNameFromPath('c0wrk:graph')).toBe('Git History')
  })

  it('renders the slug for a c0wrk:paper:<slug> path', () => {
    expect(fileNameFromPath('c0wrk:paper:vaswani-2017-attention')).toBe('vaswani-2017-attention')
  })

  it('falls back to "Paper" for a bare paper prefix', () => {
    expect(fileNameFromPath('c0wrk:paper:')).toBe('Paper')
  })

  it('renders "Answer" for a c0wrk:answer:<answer_id> presentation tab', () => {
    // The answer id is a correlation key, not display text (the ANSWER_TAB_PREFIX
    // virtual tab — the c0wrk:graph pattern).
    expect(fileNameFromPath('c0wrk:answer:ans-42')).toBe('Answer')
    expect(fileNameFromPath('c0wrk:answer:an-answer-with-a-long-slug')).toBe('Answer')
  })

  it('falls back to "Answer" for a bare answer prefix', () => {
    expect(fileNameFromPath('c0wrk:answer:')).toBe('Answer')
  })
})

describe('isBinaryContent', () => {
  it('returns false for plain text', () => {
    expect(isBinaryContent('hello world')).toBe(false)
  })

  it('returns true for content with null bytes', () => {
    expect(isBinaryContent('hello\0world')).toBe(true)
  })
})

describe('isImageFilePath', () => {
  it('returns true for the supported image extensions', () => {
    for (const ext of ['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'svg', 'avif']) {
      expect(isImageFilePath(`/ws/assets/pic.${ext}`)).toBe(true)
    }
  })

  it('is case-insensitive', () => {
    expect(isImageFilePath('/ws/PHOTO.PNG')).toBe(true)
    expect(isImageFilePath('/ws/Photo.Jpg')).toBe(true)
  })

  it('returns false for non-image extensions', () => {
    expect(isImageFilePath('/ws/src/main.ts')).toBe(false)
    expect(isImageFilePath('/ws/README.md')).toBe(false)
    expect(isImageFilePath('/ws/data.csv')).toBe(false)
  })

  it('returns false for files without an extension', () => {
    expect(isImageFilePath('/ws/README')).toBe(false)
    expect(isImageFilePath('/ws/Makefile')).toBe(false)
  })

  it('returns false for synthetic pseudo-paths', () => {
    expect(isImageFilePath('c0wrk:review')).toBe(false)
    expect(isImageFilePath('c0wrk:commit:abcdef1234567890')).toBe(false)
    expect(isImageFilePath('c0wrk:paper:vaswani-2017-attention')).toBe(false)
  })

  it('judges by the final extension only (dotted directory names)', () => {
    expect(isImageFilePath('/ws/a.b/c')).toBe(false)
    expect(isImageFilePath('/ws/a.b/photo.png')).toBe(true)
  })
})

describe('isDocumentFilePath', () => {
  it('returns true for every supported document extension (synced with backend documentMimeByExt)', () => {
    for (const ext of ['pdf', 'docx', 'xlsx', 'pptx', 'odt', 'ods', 'odp', 'pages', 'numbers', 'key']) {
      expect(isDocumentFilePath(`/ws/docs/report.${ext}`)).toBe(true)
    }
  })

  it('is case-insensitive', () => {
    expect(isDocumentFilePath('/ws/docs/Report.PDF')).toBe(true)
    expect(isDocumentFilePath('/ws/docs/Pitch.KEY')).toBe(true)
    expect(isDocumentFilePath('/ws/docs/Budget.Xlsx')).toBe(true)
  })

  it('returns false for non-document extensions', () => {
    expect(isDocumentFilePath('/ws/src/main.ts')).toBe(false)
    expect(isDocumentFilePath('/ws/README.md')).toBe(false)
    expect(isDocumentFilePath('/ws/assets/plot.png')).toBe(false)
    expect(isDocumentFilePath('/ws/archive.zip')).toBe(false)
    expect(isDocumentFilePath('/ws/notes.txt')).toBe(false)
  })

  it('returns false for files without an extension', () => {
    expect(isDocumentFilePath('/ws/README')).toBe(false)
    expect(isDocumentFilePath('/ws/Makefile')).toBe(false)
  })

  it('returns false for synthetic pseudo-paths', () => {
    expect(isDocumentFilePath('c0wrk:review')).toBe(false)
    expect(isDocumentFilePath('c0wrk:commit:abcdef1234567890')).toBe(false)
    expect(isDocumentFilePath('c0wrk:paper:vaswani-2017-attention')).toBe(false)
  })

  it('judges by the final extension only (dotted directory names)', () => {
    expect(isDocumentFilePath('/ws/a.b/c')).toBe(false)
    expect(isDocumentFilePath('/ws/a.b/report.pdf')).toBe(true)
  })
})

describe('documentKind', () => {
  it('maps each non-iWork extension to its own kind', () => {
    const cases: Record<string, ReturnType<typeof documentKind>> = {
      pdf: 'pdf',
      docx: 'docx',
      xlsx: 'xlsx',
      pptx: 'pptx',
      odt: 'odt',
      ods: 'ods',
      odp: 'odp',
    }
    for (const [ext, want] of Object.entries(cases)) {
      expect(documentKind(`/ws/docs/report.${ext}`)).toBe(want)
    }
  })

  it('collapses the iWork family (pages/numbers/key) into the shared "iwork" kind', () => {
    expect(documentKind('/ws/docs/essay.pages')).toBe('iwork')
    expect(documentKind('/ws/docs/budget.numbers')).toBe('iwork')
    expect(documentKind('/ws/docs/pitch.key')).toBe('iwork')
  })

  it('is case-insensitive (the kind is the lowercased extension)', () => {
    expect(documentKind('/ws/docs/Report.PDF')).toBe('pdf')
    expect(documentKind('/ws/docs/Pitch.KEY')).toBe('iwork')
  })

  it('returns null for non-document paths, not a throw', () => {
    // The routing predicate is isDocumentFilePath; documentKind is the
    // renderer-selection lookup, so a non-document path is a null answer.
    expect(documentKind('/ws/src/main.ts')).toBeNull()
    expect(documentKind('/ws/assets/plot.png')).toBeNull()
    expect(documentKind('/ws/README')).toBeNull()
    expect(documentKind('c0wrk:review')).toBeNull()
  })
})

describe('restoreScrollTop', () => {
  it('returns the saved offset verbatim for unchanged geometry', () => {
    expect(restoreScrollTop({ scrollTop: 4200, scrollHeight: 10000 }, 10000)).toBe(4200)
  })

  it('scales the offset proportionally when the content height changed', () => {
    // Half-way through a document that has since doubled → still half-way.
    expect(restoreScrollTop({ scrollTop: 500, scrollHeight: 1000 }, 2000)).toBe(1000)
    // A file that shrank scales down; rounding stays deterministic.
    expect(restoreScrollTop({ scrollTop: 333, scrollHeight: 1000 }, 600)).toBe(200)
  })

  it('restores to the top for degenerate geometries', () => {
    expect(restoreScrollTop({ scrollTop: 500, scrollHeight: 1000 }, 0)).toBe(0)
    expect(restoreScrollTop({ scrollTop: 500, scrollHeight: 0 }, 1000)).toBe(0)
  })

  it('keeps a top position at the top when the height changed', () => {
    expect(restoreScrollTop({ scrollTop: 0, scrollHeight: 1000 }, 3000)).toBe(0)
  })
})
