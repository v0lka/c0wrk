import { useState, useEffect, useCallback, useRef } from 'react'
import { Input } from '@/components/ui/input'
import { getConfig, updateProxySettings } from '@/api/config'
import { proxyURLHasMaskedCredentials } from '@/lib/llm-providers'
import { logger } from '@/lib/logger'
import { useProxyDraftStore, isProxyEffective } from '@/stores/proxyDraftStore'
import { SettingHint } from './SettingHint'
import { useSettingsSearch } from './search/SettingsSearchContext'
import { HighlightedText } from './search/HighlightedText'
import {
  GENERAL_PROXY_BYPASS_LIST_UNIT,
  GENERAL_PROXY_TLS_CERT_DIR_UNIT,
  GENERAL_PROXY_URL_UNIT,
  GENERAL_USE_PROXY_UNIT,
} from './search/settingsSearchUnits'

interface ProxyConfig {
  enabled: boolean
  url: string
  bypass_list: string[]
  tls_cert_dir: string
}

const DEFAULT_CONFIG: ProxyConfig = {
  enabled: false,
  url: '',
  bypass_list: ['localhost', '127.0.0.1'],
  tls_cert_dir: '',
}

export function ProxySettings() {
  // Settings search: every row gates on its corpus unit, intersecting with —
  // never replacing — its functional visibility (the three detail rows stay
  // under config.enabled). Outside the modal's search provider the predicate
  // is a constant true, so bare renders keep the full form.
  const { matchesUnit } = useSettingsSearch()
  // The LLM tab disables its per-provider TLS pin controls while the proxy
  // dials for a provider's host (proxy wins unless bypassed, ADR-054). It
  // reads that from this store rather than from the backend, because saves
  // here are debounced by 800 ms — a re-read right after a toggle would
  // return the stale persisted value. Publishing happens synchronously in
  // every handler below, before the debounce, so switching to the LLM tab
  // always reflects what the user just did.
  const setProxyActive = useProxyDraftStore((s) => s.setActive)
  const setBypassList = useProxyDraftStore((s) => s.setBypassList)

  const [config, setConfig] = useState<ProxyConfig>(DEFAULT_CONFIG)
  const [isLoading, setIsLoading] = useState(true)
  const [saveError, setSaveError] = useState<string | null>(null)
  const [bypassText, setBypassText] = useState('')
  const saveTimeoutRef = useRef<NodeJS.Timeout | null>(null)
  const pendingConfigRef = useRef<ProxyConfig | null>(null)

  useEffect(() => {
    const load = async () => {
      try {
        const result = await getConfig()
        if (result?.proxy) {
          setConfig(result.proxy)
          setBypassText(result.proxy.bypass_list.join(', '))
          setProxyActive(isProxyEffective(result.proxy))
          setBypassList(result.proxy.bypass_list)
        }
      } catch (err) {
        logger.error('Failed to load proxy config:', err)
      } finally {
        setIsLoading(false)
      }
    }
    load()
  }, [setProxyActive, setBypassList])

  const saveSettings = useCallback(async (newConfig: ProxyConfig) => {
    try {
      await updateProxySettings({
        enabled: newConfig.enabled,
        url: newConfig.url,
        bypass_list: newConfig.bypass_list,
        tls_cert_dir: newConfig.tls_cert_dir,
      })
      setSaveError(null)
    } catch (err) {
      logger.error('Failed to save proxy settings:', err)
      setSaveError('Failed to save proxy settings')
    }
  }, [])

  const debouncedSave = useCallback((newConfig: ProxyConfig) => {
    pendingConfigRef.current = newConfig
    if (saveTimeoutRef.current) clearTimeout(saveTimeoutRef.current)
    saveTimeoutRef.current = setTimeout(() => {
      saveTimeoutRef.current = null
      pendingConfigRef.current = null
      void saveSettings(newConfig)
    }, 800)
  }, [saveSettings])

  // Flush a pending debounced save on unmount so a user who edits the proxy
  // URL/bypass list and closes the modal within the debounce window does not
  // lose the change.
  useEffect(() => () => {
    if (saveTimeoutRef.current) {
      clearTimeout(saveTimeoutRef.current)
      saveTimeoutRef.current = null
    }
    const pending = pendingConfigRef.current
    pendingConfigRef.current = null
    if (pending) void saveSettings(pending)
  }, [saveSettings])

  const handleEnabledChange = (checked: boolean) => {
    const newConfig = { ...config, enabled: checked }
    setConfig(newConfig)
    // Synchronous, ahead of the debounced save: the LLM tab must see this
    // even if the user switches tabs within the debounce window.
    setProxyActive(isProxyEffective(newConfig))
    debouncedSave(newConfig)
  }

  const handleUrlChange = (value: string) => {
    const newConfig = { ...config, url: value }
    setConfig(newConfig)
    // Clearing the URL makes an enabled proxy ineffective (it dials
    // directly), which re-arms the pin — so this edit publishes too.
    setProxyActive(isProxyEffective(newConfig))
    debouncedSave(newConfig)
  }

  const handleBypassChange = (value: string) => {
    setBypassText(value)
    const list = value.split(',').map(s => s.trim()).filter(Boolean)
    const newConfig = { ...config, bypass_list: list }
    setConfig(newConfig)
    // The gate is per host (a bypassed host keeps its pin), so the list is
    // published synchronously too — an edit here must reach the LLM tab
    // ahead of the debounce, exactly like the enabled/URL toggles.
    setBypassList(list)
    debouncedSave(newConfig)
  }

  const handleCertDirChange = (value: string) => {
    const newConfig = { ...config, tls_cert_dir: value }
    setConfig(newConfig)
    debouncedSave(newConfig)
  }

  if (isLoading) {
    return (
      <div className="flex items-center justify-center py-8">
        <span className="text-sm text-muted-foreground">Loading proxy settings...</span>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      {matchesUnit(GENERAL_USE_PROXY_UNIT.id) && (
        <div className="flex items-center gap-3">
          <label className="relative inline-flex items-center cursor-pointer">
            <input
              type="checkbox"
              checked={config.enabled}
              onChange={(e) => handleEnabledChange(e.target.checked)}
              className="sr-only peer"
            />
            <div className="w-9 h-5 bg-muted rounded-full peer peer-checked:bg-primary transition-colors after:content-[''] after:absolute after:top-0.5 after:start-[2px] after:bg-background after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:after:translate-x-full" />
          </label>
          <span className="text-sm font-medium">
            <HighlightedText text={GENERAL_USE_PROXY_UNIT.title} />
          </span>
        </div>
      )}

      {config.enabled && (
        <>
          {matchesUnit(GENERAL_PROXY_URL_UNIT.id) && (
            <div className="flex flex-col gap-2">
              <label className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_URL_UNIT.title} />
              </label>
              <Input
                placeholder="http://user:password@proxy.example.com:8080"
                value={config.url}
                onChange={(e) => handleUrlChange(e.target.value)}
                className="h-9 text-sm"
              />
              {proxyURLHasMaskedCredentials(config.url) && (
                <p className="text-xs text-warning" data-testid="proxy-mask-warning">
                  This URL hides stored credentials (***). If you edit anything, re-type the whole URL
                  including the real password — a partially edited URL saves the asterisks literally.
                </p>
              )}
              <p className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_URL_UNIT.description} />
              </p>
            </div>
          )}

          {matchesUnit(GENERAL_PROXY_BYPASS_LIST_UNIT.id) && (
            <div className="flex flex-col gap-2">
              <label className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_BYPASS_LIST_UNIT.title} />
              </label>
              <Input
                placeholder="localhost, 127.0.0.1, *.internal.corp"
                value={bypassText}
                onChange={(e) => handleBypassChange(e.target.value)}
                className="h-9 text-sm"
              />
              <p className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_BYPASS_LIST_UNIT.description} />
                <SettingHint text="Bypassed hosts connect directly instead of through the proxy, which also re-arms their per-provider TLS certificate pin. Entries match case-insensitively; a wildcard entry such as *.internal.corp covers every subdomain. Defaults to localhost, 127.0.0.1." />
              </p>
            </div>
          )}

          {matchesUnit(GENERAL_PROXY_TLS_CERT_DIR_UNIT.id) && (
            <div className="flex flex-col gap-2">
              <label className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_TLS_CERT_DIR_UNIT.title} />
              </label>
              <Input
                placeholder="/path/to/certs"
                value={config.tls_cert_dir}
                onChange={(e) => handleCertDirChange(e.target.value)}
                className="h-9 text-sm"
              />
              <p className="text-xs text-muted-foreground">
                <HighlightedText text={GENERAL_PROXY_TLS_CERT_DIR_UNIT.description} />
              </p>
            </div>
          )}
        </>
      )}

      {saveError && <p className="text-sm text-destructive mt-2">{saveError}</p>}
    </div>
  )
}
