// @vitest-environment jsdom
// FileViewerContent — the research viewer tab is always available.
//
// The research pseudo-path (c0wrk:research) renders the ResearchWorkspace
// unconditionally — RESEARCH is not gated on the experimental-features
// switch (which gates the E2S execution mode and the Session Statistics
// block), so the workspace must render even while that switch is off.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

vi.mock('@/hooks/useFileViewerData', () => ({ useFileViewerData: vi.fn() }))
vi.mock('@/components/research/ResearchWorkspace', () => ({
  ResearchWorkspace: () => <div data-testid="research-workspace" />,
}))
vi.mock('@/components/papers/PaperWorkspace', () => ({
  PaperWorkspace: ({ slug }: { slug: string }) => (
    <div data-testid="paper-workspace" data-slug={slug} />
  ),
}))
vi.mock('@/components/fileViewer/ImageFileViewer', () => ({
  ImageFileViewer: ({ dataUrl, path }: { dataUrl: string; path: string }) => (
    <div data-testid="image-viewer" data-src={dataUrl} data-path={path} />
  ),
}))
// The lazy PDF viewer chunk is intercepted at the module boundary; the lazy
// boundary itself still resolves through <Suspense> in the async renders.
vi.mock('@/components/fileViewer/PdfFileViewer', () => ({
  PdfFileViewer: ({ dataUrl, path }: { dataUrl: string; path: string }) => (
    <div data-testid="pdf-viewer" data-src={dataUrl} data-path={path} />
  ),
}))
// The office viewer (docx/xlsx/pptx + the OpenDocument trio via the add-on)
// is intercepted the same way; its own test file covers the real load /
// destroy / failure lifecycle against the mocked silurus API.
vi.mock('@/components/fileViewer/OfficeFileViewer', () => ({
  OfficeFileViewer: ({ kind, dataUrl, path }: { kind: string; dataUrl: string; path: string }) => (
    <div data-testid="office-viewer" data-kind={kind} data-src={dataUrl} data-path={path} />
  ),
  isOfficeDocumentKind: (kind: string) =>
    ['docx', 'xlsx', 'pptx', 'odt', 'ods', 'odp'].includes(kind),
}))
// The lazy iWork viewer chunk is intercepted the same way; its own test file
// covers the real extractPreviewPdf lifecycle against the mocked iwork-preview.
vi.mock('@/components/fileViewer/IWorkFileViewer', () => ({
  IWorkFileViewer: ({ dataUrl, path }: { dataUrl: string; path: string }) => (
    <div data-testid="iwork-viewer" data-src={dataUrl} data-path={path} />
  ),
}))
// The structured plan editor is intercepted so the routing assertions below
// never mount the real CodeMirror-backed editor.
vi.mock('@/components/fileViewer/PlanReviewViewer', () => ({
  PlanReviewViewer: ({ content, path }: { content: string; path: string }) => (
    <div data-testid="plan-editor" data-content={content} data-path={path} />
  ),
}))
vi.mock('@/components/gitGraph/GitGraphPage', () => ({
  GitGraphPage: () => <div data-testid="git-graph-page" />,
}))
// The regular-file-path routing test mounts the REAL CodeMirrorFileViewer,
// which renders FileViewerContextMenu → useIndexingSettings → a config RPC
// that cannot resolve under jsdom (no Wails bindings). Intercept the fetch
// at its source so the suite stays diagnostic-clean (the indexing state is
// irrelevant to the routing assertions).
vi.mock('@/hooks/useIndexingSettings', () => ({
  useIndexingSettings: () => true,
}))

import { FileViewerContent } from './FileViewerContent'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { RESEARCH_TAB_PATH } from '@/stores/researchStore'
import { PAPER_TAB_PREFIX } from '@/stores/paperStore'
import { GIT_GRAPH_TAB_PATH } from '@/stores/gitPanelStore'
import { useExperimentalStore } from '@/stores/experimentalStore'

let root: Root | null = null
let container: HTMLDivElement | null = null

function renderContent(): void {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(<FileViewerContent />)
  })
}

/**
 * Async render for the document branch: the PDF viewer is a React.lazy
 * component, so its chunk import resolves across the <Suspense> boundary —
 * the awaited act flushes the suspended thenable.
 */
async function renderContentAsync(): Promise<void> {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  await act(async () => {
    root!.render(<FileViewerContent />)
  })
}

describe('FileViewerContent — research tab always available', () => {
  beforeEach(() => {
    // The research pseudo-path active with no other tabs. The experimental
    // store is seeded explicitly by each test to pin the scenario.
    useFileViewerStore.setState({
      openTabs: [RESEARCH_TAB_PATH],
      activeFile: RESEARCH_TAB_PATH,
      files: {},
    })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  it('renders the research workspace while the experimental switch is on', () => {
    useExperimentalStore.setState({ enabled: true, loaded: true })
    renderContent()
    expect(document.querySelector('[data-testid="research-workspace"]')).not.toBeNull()
  })

  it('renders the research workspace even with the experimental switch off', () => {
    useExperimentalStore.setState({ enabled: false, loaded: true })
    renderContent()
    expect(document.querySelector('[data-testid="research-workspace"]')).not.toBeNull()
  })
})

describe('FileViewerContent — paper tab routing', () => {
  it('routes the c0wrk:paper:<slug> prefix to the paper workspace with the slug', () => {
    const path = `${PAPER_TAB_PREFIX}vaswani-2017-attention`
    act(() => {
      useFileViewerStore.setState({ openTabs: [path], activeFile: path, files: {} })
    })
    renderContent()
    const el = document.querySelector('[data-testid="paper-workspace"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-slug')).toBe('vaswani-2017-attention')
  })

  it('renders nothing for a bare paper prefix (empty slug)', () => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: [PAPER_TAB_PREFIX],
        activeFile: PAPER_TAB_PREFIX,
        files: {},
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="paper-workspace"]')).toBeNull()
  })
})

describe('FileViewerContent — image routing', () => {
  const imagePath = '/ws/assets/plot.png'

  it('routes an image path to the image viewer with the data URL', () => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: [imagePath],
        activeFile: imagePath,
        files: {
          [imagePath]: {
            content: '',
            loading: false,
            imageDataUrl: 'data:image/png;base64,AAA',
          },
        },
      })
    })
    renderContent()
    const el = document.querySelector('[data-testid="image-viewer"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-src')).toBe('data:image/png;base64,AAA')
    expect(el?.getAttribute('data-path')).toBe(imagePath)
  })

  it('shows the unsupported-format notice for an image path lacking a data URL', () => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: [imagePath],
        activeFile: imagePath,
        files: { [imagePath]: { content: '', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="image-viewer"]')).toBeNull()
    expect(document.body.textContent).toContain('Unsupported file format')
  })
})

describe('FileViewerContent — git graph tab routing', () => {
  it('routes the git-graph pseudo-path to GitGraphPage (no session required)', () => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: [GIT_GRAPH_TAB_PATH],
        activeFile: GIT_GRAPH_TAB_PATH,
        files: {},
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="git-graph-page"]')).not.toBeNull()
  })

  it('does not route a regular file path to the git graph page', () => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: ['/ws/src/a.go'],
        activeFile: '/ws/src/a.go',
        files: { '/ws/src/a.go': { content: 'package main', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="git-graph-page"]')).toBeNull()
  })
})

describe('FileViewerContent — plan file routing', () => {
  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  it('routes a real session plan file (~/.c0wrk/projects/<pid>/<sid>/plans/) to the plan editor', () => {
    const path = '/home/u/.c0wrk/projects/proj-1/sess-2/plans/plan_abc123.md'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '# Step 1 (s1): T', loading: false } },
      })
    })
    renderContent()
    const el = document.querySelector('[data-testid="plan-editor"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-path')).toBe(path)
    expect(el?.getAttribute('data-content')).toBe('# Step 1 (s1): T')
  })

  it('still routes the legacy ~/.c0wrk/plans/ layout', () => {
    const path = '/home/u/.c0wrk/plans/plan_old.md'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '# Step 1: T', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="plan-editor"]')).not.toBeNull()
  })

  it('does NOT route a workspace .c0wrk/<x>/plans/ directory (checkout-local metadata, not a session plan)', () => {
    // `.c0wrk` is also the per-checkout c0wrk metadata dir (ProjectMetaDirName)
    // — a loose `.../.c0wrk/<anything>/plans/` match would push a workspace
    // file into the plan editor, whose auto-save then writes it through a
    // session id the file does not belong to.
    const path = '/home/u/work/project/.c0wrk/specs/plans/notes.md'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '# Step 1: T', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="plan-editor"]')).toBeNull()
  })

  it('does NOT route a path component merely ENDING in .c0wrk (segment boundary before the dot)', () => {
    // A backup agent dir like `backup.c0wrk/projects/...` must not match:
    // the routing requires a `.c0wrk` path SEGMENT (a `/` or string start
    // before the dot), not a component suffix.
    const path = '/home/u/backup.c0wrk/projects/proj-1/sess-2/plans/plan_x.md'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '# Step 1: T', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="plan-editor"]')).toBeNull()
  })

  it('does not route a regular markdown file to the plan editor', () => {
    const path = '/ws/docs/notes.md'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '# Notes', loading: false } },
      })
    })
    renderContent()
    expect(document.querySelector('[data-testid="plan-editor"]')).toBeNull()
  })
})

describe('FileViewerContent — document routing', () => {
  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  it('routes a PDF path with its data URL to the lazy PDF viewer', async () => {
    const path = '/ws/docs/report.pdf'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: {
          [path]: {
            content: '',
            loading: false,
            documentDataUrl: 'data:application/pdf;base64,JVBERg==',
          },
        },
      })
    })
    await renderContentAsync()
    const el = document.querySelector('[data-testid="pdf-viewer"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-src')).toBe('data:application/pdf;base64,JVBERg==')
    expect(el?.getAttribute('data-path')).toBe(path)
  })

  it('shows the unsupported-format notice for a PDF path lacking a data URL', async () => {
    const path = '/ws/docs/report.pdf'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '', loading: false } },
      })
    })
    await renderContentAsync()
    expect(document.querySelector('[data-testid="pdf-viewer"]')).toBeNull()
    expect(document.body.textContent).toContain('Unsupported file format')
  })

  it('keeps a PDF out of the binary dead-end even with a stale isBinary flag', async () => {
    const path = '/ws/docs/report.pdf'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: {
          [path]: {
            content: '',
            loading: false,
            isBinary: true,
            documentDataUrl: 'data:application/pdf;base64,JVBERg==',
          },
        },
      })
    })
    await renderContentAsync()
    // The document branch sits before the binary branch: the PDF renders.
    expect(document.querySelector('[data-testid="pdf-viewer"]')).not.toBeNull()
  })

  it.each([
    ['/ws/docs/scan.pages', 'data:application/x-iwork-pages-sffpages;base64,UEs='],
    ['/ws/docs/budget.numbers', 'data:application/x-iwork-numbers-sffnumbers;base64,UEs='],
    ['/ws/docs/deck.key', 'data:application/x-iwork-keynote-sffkey;base64,UEs='],
  ])('routes the iWork path %s to the lazy iWork viewer with its data URL', async (path, dataUrl) => {
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '', loading: false, documentDataUrl: dataUrl } },
      })
    })
    await renderContentAsync()
    const el = document.querySelector('[data-testid="iwork-viewer"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-src')).toBe(dataUrl)
    expect(el?.getAttribute('data-path')).toBe(path)
  })

  it('shows the unsupported-format notice for an iWork path lacking a data URL', async () => {
    const path = '/ws/docs/scan.pages'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '', loading: false } },
      })
    })
    await renderContentAsync()
    expect(document.querySelector('[data-testid="iwork-viewer"]')).toBeNull()
    expect(document.body.textContent).toContain('Unsupported file format')
  })

  it.each([
    ['/ws/docs/report.docx', 'docx'],
    ['/ws/docs/book.xlsx', 'xlsx'],
    ['/ws/docs/deck.pptx', 'pptx'],
    ['/ws/docs/letter.odt', 'odt'],
    ['/ws/docs/sheet.ods', 'ods'],
    ['/ws/docs/slides.odp', 'odp'],
  ])('routes %s to the office viewer with its kind', async (path, kind) => {
    const dataUrl = 'data:application/vnd.openxmlformats-officedocument;base64,UEs='
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '', loading: false, documentDataUrl: dataUrl } },
      })
    })
    await renderContentAsync()
    const el = document.querySelector('[data-testid="office-viewer"]')
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-kind')).toBe(kind)
    expect(el?.getAttribute('data-src')).toBe(dataUrl)
    expect(el?.getAttribute('data-path')).toBe(path)
  })

  it('shows the unsupported-format notice for an office path lacking a data URL', async () => {
    const path = '/ws/docs/report.xlsx'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: { [path]: { content: '', loading: false } },
      })
    })
    await renderContentAsync()
    expect(document.querySelector('[data-testid="office-viewer"]')).toBeNull()
    expect(document.body.textContent).toContain('Unsupported file format')
  })
})

describe('FileViewerContent — virtual tabs bypass extension routing', () => {
  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  // A blackboard attachment opens as a virtual markdown tab whose pseudo-path
  // ends with the attachment's ORIGINAL name (c0wrk:attachment/<id>/<name>):
  // the content is supplied via setFileContent, never fetched as a data URL.
  // The extension-keyed document/image branches must not claim it — matching
  // `.pdf`/`.png` there left the tab with no data URL and dead-ended in the
  // "Unsupported file format" notice.
  it.each([
    'c0wrk:attachment/att-1/report.pdf',
    'c0wrk:attachment/att-2/report.docx',
    'c0wrk:attachment/att-3/book.xlsx',
    'c0wrk:attachment/att-4/deck.pptx',
    'c0wrk:attachment/att-5/photo.png',
  ])('renders the supplied text content for the virtual attachment %s', async (path) => {
    const content = '# Report\n\nconverted markdown'
    act(() => {
      useFileViewerStore.setState({
        openTabs: [path],
        activeFile: path,
        files: {
          [path]: { content, loading: false, language: 'markdown', virtual: true },
        },
      })
    })
    await renderContentAsync()
    expect(document.body.textContent).not.toContain('Unsupported file format')
    expect(document.querySelector('[data-testid="pdf-viewer"]')).toBeNull()
    expect(document.querySelector('[data-testid="office-viewer"]')).toBeNull()
    expect(document.body.textContent).toContain('converted markdown')
  })
})
