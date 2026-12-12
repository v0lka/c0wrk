import { Volume2, VolumeX } from 'lucide-react'
import { useSoundStore } from '@/stores/soundStore'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_SOUND_NOTIFICATIONS_UNIT } from './search/settingsSearchUnits'
import { playSound, type SoundKind } from '@/lib/sound'

/**
 * General-tab control for sound notifications. A single master toggle governs
 * ALL cues (the user explicitly asked for one switch covering every event).
 * Re-enabling plays a short preview so the user can confirm it works.
 */
export function SoundSettings() {
  const enabled = useSoundStore((s) => s.enabled)
  const setEnabled = useSoundStore((s) => s.setEnabled)

  const handleChange = (next: boolean): void => {
    setEnabled(next)
    // When turning sound on, give immediate audible feedback (also serves as
    // the user gesture that unlocks the AudioContext on gesture-locked
    // webviews). Preview with the neutral cue — least startling.
    if (next) playSound('attention' as SoundKind)
  }

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2">
        {enabled ? (
          <Volume2 className="h-4 w-4 text-muted-foreground" />
        ) : (
          <VolumeX className="h-4 w-4 text-muted-foreground" />
        )}
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_SOUND_NOTIFICATIONS_UNIT.title} />
        </span>
      </div>
      <Toggle
        checked={enabled}
        onChange={handleChange}
        label={enabled ? 'Enabled' : 'Disabled'}
        description={GENERAL_SOUND_NOTIFICATIONS_UNIT.description}
        hint="Play a notification tone when a task finishes, when your input is needed, or when a task fails. Sounds are synthesized locally and are identical on every OS."
      />
    </div>
  )
}
