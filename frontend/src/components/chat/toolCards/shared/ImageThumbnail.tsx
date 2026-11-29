import { useCallback, useState } from 'react'
import type { ToolResultImage } from '@/types/events'
import { useFileViewerStore } from '@/stores/fileViewerStore'

interface ImageThumbnailProps {
  /** One sanitized payload entry from the paired tool_result (`images`): a
   *  64px JPEG data-URI thumbnail the backend already extracted — never the
   *  full image bytes. */
  image: ToolResultImage
  /**
   * The tool call's file path argument. When present the chip is clickable
   * and opens the file in the viewer (the title link's sibling affordance);
   * without a path — MCP image content, hash-only legacy cached args — the
   * chip renders static: a thumbnail without a destination never pretends to
   * be a button.
   */
  path?: string
  /**
   * The SAME resolution contract as FileLink (the tool card's per-tool base —
   * the skill catalog RPC for `read_skill_resource`, the chat workspace root
   * for the other file tools), resolved at click time before the viewer
   * opens. A null/rejected answer marks the path unresolvable and the chip
   * downgrades — sticky for the lifetime of the card — but unlike FileLink it
   * keeps RENDERING the thumbnail (the visual IS the content here); it only
   * loses the click affordance.
   */
  resolve?: (path: string) => Promise<string | null>
}

/**
 * One image-thumbnail chip on a tool card header. Pure presentation over the
 * payload: the `img` always renders from the data-URI; the interactive
 * wrapper appears only while a path remains resolvable.
 */
export function ImageThumbnail({ image, path, resolve }: ImageThumbnailProps) {
  // `failed` freezes the chip into its static form — same sticky downgrade as
  // FileLink (no retry on every click), minus the disappearance: a failed
  // resolution never hides an image the payload actually carried.
  const [failed, setFailed] = useState(false)

  const handleClick = useCallback(async (e: React.MouseEvent) => {
    // The chip sits inside the CollapsibleBlock trigger — a click must open
    // the file, not toggle the card.
    e.stopPropagation()
    if (!path) return
    if (!resolve) {
      useFileViewerStore.getState().openFile(path)
      return
    }
    // A rejecting resolver is exactly as unresolvable as a null answer —
    // sticky downgrade, and the void'd click never turns into an unhandled
    // rejection.
    const resolved = await resolve(path).catch(() => null)
    if (resolved === null) {
      setFailed(true)
      return
    }
    useFileViewerStore.getState().openFile(resolved)
  }, [path, resolve])

  const dims = image.width !== undefined && image.height !== undefined
    ? `${image.width}×${image.height} `
    : ''
  const hint = path ?? `${dims}${image.media_type}`

  const img = image.thumbnail ? (
    <img
      src={image.thumbnail}
      alt=""
      draggable={false}
      className="block h-7 w-7 rounded border border-border bg-muted object-cover"
    />
  ) : (
    // A payload without a decodable thumbnail (corrupt bytes, or beyond the
    // backend's pre-decode pixel bound) renders the same chip as an empty
    // muted square — dimensions and media type stay on the tooltip — instead
    // of a broken-image glyph from an empty src.
    <span
      aria-hidden
      className="block h-7 w-7 rounded border border-border bg-muted"
    />
  )

  if (!path || failed) {
    return (
      <span title={hint} className="inline-flex shrink-0">
        {img}
      </span>
    )
  }

  return (
    <span
      role="button"
      tabIndex={0}
      title={hint}
      aria-label={`Open image in viewer: ${path}`}
      className="inline-flex shrink-0 cursor-pointer"
      onClick={(e) => { void handleClick(e) }}
      onKeyDown={(e) => { if (e.key === 'Enter') void handleClick(e as unknown as React.MouseEvent) }}
    >
      {img}
    </span>
  )
}
