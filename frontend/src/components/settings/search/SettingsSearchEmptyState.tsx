import { useSettingsSearch } from './SettingsSearchContext'

/**
 * The no-results message that replaces the tab content column while the
 * query reaches no settings unit. Sits directly in the Tabs row, so it
 * carries the content column's own width classes (`flex-1 min-w-0` —
 * `TabsContent` gets the same pair from the ui primitive) to occupy the
 * space the filtered-out contents left.
 */
export function SettingsSearchEmptyState() {
  const { query } = useSettingsSearch()
  return (
    <p className="flex-1 min-w-0 pr-2 text-sm text-muted-foreground">
      No settings match “{query.trim()}”.
    </p>
  )
}
