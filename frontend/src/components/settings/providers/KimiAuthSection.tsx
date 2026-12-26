import { useKimiAuthFlow } from '@/hooks/useKimiAuthFlow'
import type { KimiAuthMode, KimiAuthRegion } from '@/types/models'
import { ProviderAuthSection } from './ProviderAuthSection'

interface KimiAuthSectionProps {
  /** The typed instance (config llm.kimi map key) this section drives:
   *  its status, sign-in/out RPCs, auth-state events and region rebind. */
  instance: string
  authMode: KimiAuthMode
  onAuthModeChange: (mode: KimiAuthMode) => void
  authRegion?: KimiAuthRegion
  onAuthRegionChange?: (region: KimiAuthRegion) => void
  beforeSignIn?: () => Promise<void>
}

export function KimiAuthSection({ instance, authMode, onAuthModeChange, authRegion = 'global', onAuthRegionChange = () => {}, beforeSignIn }: KimiAuthSectionProps) {
  const flow = useKimiAuthFlow(instance, beforeSignIn)
  return (
    <ProviderAuthSection
      displayName="Kimi"
      authMode={authMode}
      onAuthModeChange={onAuthModeChange}
      authRegion={authRegion}
      onAuthRegionChange={onAuthRegionChange}
      flow={flow}
    />
  )
}
