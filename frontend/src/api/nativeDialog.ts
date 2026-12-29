import { create } from 'zustand'
import { logger } from '@/lib/logger'

// Shared across picker and save RPCs. See specs/contracts/desktop-frontend.md.
let dialogPending = false
// Show the notice only after a blocked attempt, including during post-picker writes.
export const useNativeDialogBusy = create<boolean>(() => false)

export async function runNativeDialog<T>(
  open: () => Promise<T>,
  cancelled: NoInfer<T>,
): Promise<T> {
  if (dialogPending) {
    logger.debug('Native dialog request ignored while another operation is pending')
    useNativeDialogBusy.setState(true)
    return cancelled
  }
  dialogPending = true
  try {
    return await open()
  } finally {
    dialogPending = false
    useNativeDialogBusy.setState(false)
  }
}
