// The rehype pipeline for markdown rendering, as a pure (no-component)
// module. markdownConfig.tsx exports the `Markdown` component and must not
// also export non-components (React Fast Refresh), so the plugin list and the
// sanitize schema live here — and the search-highlight pipeline builder can
// be imported by tests to pin plugin ordering.

import rehypeSlug from 'rehype-slug'
import rehypeHighlight from 'rehype-highlight'
import { common as lowlightCommon } from 'lowlight'
import powershell from 'highlight.js/lib/languages/powershell'
import rehypeExternalLinks from 'rehype-external-links'
import rehypeSanitize, { defaultSchema } from 'rehype-sanitize'
import remarkGfm from 'remark-gfm'
import remarkEmoji from 'remark-emoji'
import remarkBreaks from 'remark-breaks'
import { rehypeSearchMark, type SearchMarkOptions } from '@/lib/rehypeSearchMark'
import type { PluggableList } from 'unified'

/**
 * The remark plugin list react-markdown renders with. Single source shared
 * by the renderer (markdownConfig.tsx) and the chat-search plain-text
 * projection (lib/markdownPlainText.ts) — the projection must parse through
 * the SAME extensions so its text can never drift from what the DOM (and
 * the search-mark plugin) actually shows.
 */
export const remarkPlugins: PluggableList = [remarkGfm, remarkEmoji, remarkBreaks]

// Custom sanitize schema — extends default to allow highlight.js classes,
// heading IDs, task list inputs, and the search highlight marks.
export const customSanitizeSchema = {
  ...defaultSchema,
  // `mark` is not in the default tag-name allow-list: the search-highlight
  // plugin (below) inserts `<mark data-search-mark>` wrappers around every
  // query occurrence, and sanitize must keep them.
  tagNames: [...(defaultSchema.tagNames ?? []), 'mark'],
  attributes: {
    ...defaultSchema.attributes,
    code: ['className'],
    pre: ['className'],
    span: ['className'],
    // No `style`: an inline-style channel past the sanitizer is a latent
    // CSS-injection vector (nothing in the pipeline emits inline styles —
    // styling goes through classes).
    div: ['className'],
    h1: ['id'],
    h2: ['id'],
    h3: ['id'],
    h4: ['id'],
    h5: ['id'],
    h6: ['id'],
    a: ['href', 'target', 'rel', 'className'],
    input: ['type', 'checked', 'disabled'],
    // The hast PROPERTY name (camelCase); it serializes to the
    // `data-search-mark` HTML attribute the UI styles hit/active by.
    mark: ['dataSearchMark'],
  },
  // `id` is NOT clobber-prefixed: rehype-slug generates heading ids that
  // explicit `[text](#anchor)` links must resolve against, and the default
  // `user-content-` prefix would break that pairing. Mirrors the paper-HTML
  // schema (paperHtmlSanitize.ts): DOM-clobbering exposure stays limited to
  // `name`/ARIA references, which keep the default prefix.
  clobber: ['ariaDescribedBy', 'ariaLabelledBy', 'name'],
}

/**
 * Build the rehype plugin list. Without `search` this is the production
 * list used for every non-highlighted parse. With `search`, the
 * search-marking plugin is inserted BEFORE rehype-sanitize: the marks it
 * inserts are unknown to the default schema and would be stripped if the
 * order were reversed (sanitize runs last and cannot create marks, so a
 * surviving `data-search-mark` in rendered output IS the order proof).
 */
export function buildRehypePlugins(search?: SearchMarkOptions | null): PluggableList {
  const plugins: PluggableList = [
    // rehype-slug keeps heading ids so explicit `[text](#heading)` links
    // inside a document still scroll to their target. No autolink plugin:
    // wrapping every heading in an <a href="#self"> showed a pointer cursor
    // and a hover underline, but clicking did nothing (the anchor target is
    // the heading itself) — a dead affordance with no URL bar to copy from.
    rehypeSlug,
    // The lowlight `common` register plus `powershell`: the chat's shell-card
    // tooltips (bash_exec / posh_exec) fence the command in its own dialect,
    // and rehype-highlight REPLACES the whole register map when the `languages`
    // option is given — so common must be spread in or every other language
    // silently stops highlighting.
    [rehypeHighlight, { languages: { ...lowlightCommon, powershell } }],
    [rehypeExternalLinks, { target: '_blank', rel: ['noopener', 'noreferrer'] }],
  ]
  if (search && search.query.length > 0) {
    plugins.push([rehypeSearchMark, search])
  }
  plugins.push([rehypeSanitize, customSanitizeSchema])
  return plugins
}
