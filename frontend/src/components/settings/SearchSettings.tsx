import { IndexingSettings } from './IndexingSettings'
import { WebSearchProviderSettings } from './WebSearchProviderSettings'
import { useSettingsSearch } from './search/SettingsSearchContext'

/** Corpus units behind the Indexing block: it shows while ANY of them
 *  matched, so a query hitting an inner control ("submodules", "vector")
 *  still reveals the whole block it configures. */
const INDEXING_BLOCK_UNITS = [
  'search:indexing',
  'search:index-git-submodules',
  'search:respect-gitignore',
  'search:respect-aiignore',
  'search:vector-index',
] as const

/** Corpus units behind the Web Search Provider block (same any-match rule). */
const WEB_SEARCH_BLOCK_UNITS = [
  'search:web-search-provider',
  'search:web-search-api-key',
  'search:web-search-instance-url',
] as const

/**
 * The Search settings tab, in fixed block order:
 *
 * 1. Indexing — the vector-index master switch plus (while enabled) the
 *    exclude-glob editor, the submodule / .gitignore / .aiignore toggles,
 *    and the embedder half (execution provider, device, diagnostics). With
 *    indexing off only the master switch remains — everything
 *    indexing-related hides with it.
 * 2. Web Search Provider — the provider picker, API key, and SearXNG
 *    instance URL. Independent of the indexing switch: web search stays
 *    configurable while the workspace index is off.
 *
 * Each block gates on the union of its corpus units (the same any-match
 * rule the modal applies to the General tab's multi-unit blocks); the rows
 * INSIDE each block then filter to their own units. Outside the modal's
 * search provider every predicate is a constant true, so a bare render
 * keeps the full tab.
 */
export function SearchSettings() {
  const { matchesUnit } = useSettingsSearch()
  return (
    <div className="space-y-6">
      {INDEXING_BLOCK_UNITS.some((id) => matchesUnit(id)) && <IndexingSettings />}
      {WEB_SEARCH_BLOCK_UNITS.some((id) => matchesUnit(id)) && <WebSearchProviderSettings />}
    </div>
  )
}
