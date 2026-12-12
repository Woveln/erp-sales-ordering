export function attachDialogBackdropFallback(dialog, canClose = () => true) {
  if ('closedBy' in dialog) return () => {}
  let downOutside = false
  const outside = event => {
    const rect = dialog.getBoundingClientRect()
    return event.clientX < rect.left || event.clientX > rect.right
      || event.clientY < rect.top || event.clientY > rect.bottom
  }
  const handlePointerDown = event => { downOutside = outside(event) }
  const handlePointerUp = event => {
    const pressedOutside = downOutside
    downOutside = false
    if (pressedOutside && outside(event) && canClose()) dialog.close()
  }
  const handlePointerCancel = () => { downOutside = false }
  dialog.addEventListener('pointerdown', handlePointerDown)
  dialog.addEventListener('pointerup', handlePointerUp)
  dialog.addEventListener('pointercancel', handlePointerCancel)
  return () => {
    dialog.removeEventListener('pointerdown', handlePointerDown)
    dialog.removeEventListener('pointerup', handlePointerUp)
    dialog.removeEventListener('pointercancel', handlePointerCancel)
  }
}
