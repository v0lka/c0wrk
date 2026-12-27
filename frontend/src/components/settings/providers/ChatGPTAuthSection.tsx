import { useChatGPTAuthFlow } from '@/hooks/useChatGPTAuthFlow'
import type { ChatGPTAuthMode } from '@/types/models'
import { ProviderAuthSection } from './ProviderAuthSection'

interface ChatGPTAuthSectionProps {
  /** The typed instance (config llm.chatgpt map key) this section drives:
   *  its status, sign-in/out RPCs and auth-state events. */
  instance: string
  authMode: ChatGPTAuthMode
  onAuthModeChange: (mode: ChatGPTAuthMode) => void
  /** flushPendingSave: awaited before the browser OAuth flow starts, so a
   *  drafted (not yet persisted) instance/mode change reaches the backend
   *  first — the auth registries refuse unknown instances. */
  beforeSignIn?: () => Promise<void>
}

export function ChatGPTAuthSection({ instance, authMode, onAuthModeChange, beforeSignIn }: ChatGPTAuthSectionProps) {
  const flow = useChatGPTAuthFlow(instance, beforeSignIn)
  return (
    <ProviderAuthSection
      displayName="ChatGPT"
      authMode={authMode}
      onAuthModeChange={onAuthModeChange}
      flow={flow}
    />
  )
}
