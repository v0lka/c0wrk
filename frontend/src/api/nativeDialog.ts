// Shared across picker and save RPCs. See specs/contracts/desktop-frontend.md.
let dialogPending = false

export async function runNativeDialog(
  open: () => Promise<unknown>,
  cancelled: '' | [] | null = '',
): Promise<unknown> {
  if (dialogPending) return cancelled
  dialogPending = true
  try {
    return await open()
  } finally {
    dialogPending = false
  }
}
