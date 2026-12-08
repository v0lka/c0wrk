// Renders user message content with /-ref chips (issue #110) and clickable
// file links. Qualified refs (`/agent: name`, `/skill: name`, `/mcp: name`)
// render verbatim in their kind's color; a plain `/name` resolves its kind
// from the catalogs at display time (agent chip / skill chip / mcp chip /
// neutral when unresolvable). Historical `#foo` mentions are plain text —
// `#` is no longer a ref.

import { useMemo, useCallback, useEffect, useState } from 'react'
import { Markdown } from '@/lib/markdownConfig'
import { resolveChatWorkspaceRoot } from '@/lib/chatWorkspaceRoot'
import { resolveFileRefPath } from '@/lib/localFileLink'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { cachedRefCatalogs, loadRefCatalogs, type RefCatalogs } from '@/lib/refCatalogs'
import { SearchMarkText } from './SearchMarkText'
import { compileMatcher, countMatches, parseSearchHighlightToken } from '@/lib/rehypeSearchMark'
import { parseSegments, segmentMarkableText, type Segment } from '@/lib/userMessageSegments'

interface UserMessageContentProps {
    content: string
    /** Chat-search mark token for the message's 'content' corpus field —
     *  null renders plain markdown exactly as before. Marks both the plain
     *  markdown path and the mixed /-ref segments path: plain text segments,
     *  ref-chip labels and @file labels carry the exact corpus text, so a
     *  match counted on them can light up inline. The collapsed sticky
     *  preview stays unmarked (it truncates + whitespace-collapses the text —
     *  marks would not match the corpus text). */
    searchHighlight?: string | null
}

/** Shared chip box for every /-ref (explicit or catalog-resolved). */
const CHIP_CLASS = 'inline-flex items-center rounded px-1.5 py-0.5 text-xs font-mono mx-0.5'

/**
 * The one kind→color mapping shared by all three mention surfaces (the
 * autocomplete list rows, the editor decorations, and these chat chips):
 * subagents → highlight (yellow), MCP servers → info (blue), skills →
 * success (green).
 */
const REF_KIND_COLOR = {
    agent: 'var(--color-highlight)',
    skill: 'var(--color-success)',
    mcp: 'var(--color-info)',
} as const

export function UserMessageContent({ content, searchHighlight }: UserMessageContentProps) {
    const segments = useMemo(() => parseSegments(content), [content])
    const hasRefs = useMemo(() => segments.some((s) => s.type !== 'text'), [segments])
    // Only plain /name segments need the catalogs for display-time kind
    // resolution; qualified refs carry their kind in the text itself.
    const needsCatalogs = useMemo(() => segments.some((s) => s.type === 'ref'), [segments])
    const [catalogs, setCatalogs] = useState<RefCatalogs | null>(cachedRefCatalogs())

    // Load the shared catalog snapshot once for the whole app; a re-render
    // after it settles upgrades plain chips from neutral to their kind.
    useEffect(() => {
        if (!needsCatalogs || catalogs) return
        let cancelled = false
        loadRefCatalogs().then((loaded) => {
            if (!cancelled) setCatalogs(loaded)
        })
        return () => {
            cancelled = true
        }
    }, [needsCatalogs, catalogs])

    const resolvePlainRef = useCallback(
        (name: string): 'agent' | 'skill' | 'mcp' | null => {
            if (!catalogs) return null
            const isAgent = catalogs.agentNames.has(name)
            const isSkill = catalogs.skillNames.has(name)
            const isMCP = catalogs.mcpNames.has(name)
            if (Number(isAgent) + Number(isSkill) + Number(isMCP) > 1) return null
            if (isAgent) return 'agent'
            if (isMCP) return 'mcp'
            if (isSkill) return 'skill'
            // Unknown in every catalog (unresolvable prose) or colliding
            // (catalogs changed after the message was sent): neutral chip.
            return null
        },
        [catalogs],
    )

    const handleFileClick = useCallback(async (path: string, startLine?: number) => {
        const rootPath = await resolveChatWorkspaceRoot()
        // resolveFileRefPath recognizes absolute inputs itself (POSIX `/`,
        // Windows drive `C:\`, UNC `\\srv\share`) and normalizes them without
        // joining the root; relative paths resolve against it.
        const fullPath = resolveFileRefPath(rootPath, path)
        if (startLine !== undefined) {
            useFileViewerStore.getState().openFileAtLine(fullPath, startLine)
        } else {
            useFileViewerStore.getState().openFile(fullPath)
        }
    }, [])

    // Partitioned-node search offsets: the message's 'content' field is ONE
    // corpus document, but a mixed /-ref message renders it as SEVERAL
    // SearchMarkText nodes (text segments + chip labels), and the splitter
    // numbers query occurrences per call. Without per-node offsets every
    // partitioned node would see the field's global activeOccurrence rank in
    // its own local numbering — the first match of EVERY node lighting as
    // "active", or no active mark at all. The cumulative pre-node match
    // counts below translate the global rank into each node's local rank.
    // Chip labels may render a transformed slice of the corpus text
    // (quote/backslash-normalized @file labels) — the same documented
    // cosmetic bound SearchMarkText carries for transformed displays.
    const segmentOffsets = useMemo(() => {
        if (!searchHighlight) return null
        const options = parseSearchHighlightToken(searchHighlight)
        if (!options) return null
        const matcher = compileMatcher(options)
        if (!matcher) return null
        const offsets: number[] = []
        let acc = 0
        for (const seg of segments) {
            offsets.push(acc)
            acc += countMatches(segmentMarkableText(seg), matcher)
        }
        return offsets
    }, [segments, searchHighlight])

    // If no references, fall back to standard Markdown rendering.
    if (!hasRefs) {
        return <Markdown content={content} className="user-message-prose" searchHighlight={searchHighlight} />
    }

    const renderSlashRef = (seg: Segment, i: number, offset?: number) => {
        const label = seg.raw ?? `/${seg.content}`
        // Explicit-kind refs (qualified) and catalog-resolved plain refs share
        // the same chip box, tinted by kind — the SAME mapping the autocomplete
        // list and the editor decorations use: agent → highlight (yellow),
        // mcp → info (blue), skill → success (green).
        if (seg.type === 'agent' || seg.type === 'skill' || seg.type === 'mcp') {
            return (
                <span
                    key={`${seg.type}-${seg.content}-${i}`}
                    className={CHIP_CLASS}
                    style={{ color: REF_KIND_COLOR[seg.type] }}
                >
                    <SearchMarkText text={label} token={searchHighlight} activeOccurrenceOffset={offset} />
                </span>
            )
        }
        // Plain /name — kind resolved from the catalogs at display time.
        const kind = resolvePlainRef(seg.content)
        if (kind) {
            return (
                <span
                    key={`ref-${seg.content}-${i}`}
                    className={CHIP_CLASS}
                    style={{ color: REF_KIND_COLOR[kind] }}
                >
                    <SearchMarkText text={label} token={searchHighlight} activeOccurrenceOffset={offset} />
                </span>
            )
        }
        // Unknown in every catalog or colliding (catalogs changed after the
        // message was sent): a neutral chip.
        return (
            <span key={`ref-${seg.content}-${i}`} className={`${CHIP_CLASS} bg-background text-muted-foreground`}>
                <SearchMarkText text={label} token={searchHighlight} activeOccurrenceOffset={offset} />
            </span>
        )
    }

    return (
        <span className="whitespace-pre-wrap break-words text-sm">
            {segments.map((seg, i) => {
                const segKey = seg.type === 'text' ? `text-${i}-${seg.content}` : `${seg.type}-${seg.content}-${i}`
                const segOffset = segmentOffsets ? segmentOffsets[i] : undefined
                if (seg.type === 'skill' || seg.type === 'agent' || seg.type === 'mcp' || seg.type === 'ref') {
                    return renderSlashRef(seg, i, segOffset)
                }
                if (seg.type === 'file') {
                    const filePath = seg.path ?? ''
                    const display = filePath + (seg.startLine !== undefined ? `#L${seg.startLine}` : '')
                    return (
                        <span
                            key={segKey}
                            className="text-info hover:underline cursor-pointer font-mono text-xs mx-0.5"
                            onClick={() => handleFileClick(filePath, seg.startLine)}
                            role="link"
                            tabIndex={0}
                            onKeyDown={(e) => { if (e.key === 'Enter') handleFileClick(filePath, seg.startLine) }}
                        >
                            @<SearchMarkText text={display} token={searchHighlight} activeOccurrenceOffset={segOffset} />
                        </span>
                    )
                }
                // Plain text — render inline (no markdown for mixed content),
                // with search marks: the segment text IS the corpus text.
                return <SearchMarkText key={segKey} text={seg.content} token={searchHighlight} activeOccurrenceOffset={segOffset} />
            })}
        </span>
    )
}
