/** Request-scoped composition: dispose after the whole operation (including its body reader). */
export function composeAbortSignals(signals) {
  if (signals.length === 1) return { signal: signals[0], dispose() {} }
  if (typeof AbortSignal.any === 'function') {
    // Do not mask errors from an available native implementation.
    return { signal: AbortSignal.any(signals), dispose() {} }
  }

  const controller = new AbortController()
  const listeners = new Map()
  const dispose = () => {
    listeners.forEach((listener, signal) => signal.removeEventListener('abort', listener))
    listeners.clear()
  }
  const abortFrom = signal => {
    if (controller.signal.aborted) return
    dispose()
    controller.abort(signal.reason)
  }
  // Already-aborted inputs win in array order, even if a later input aborted earlier in time.
  const aborted = signals.find(signal => signal.aborted)
  if (aborted) abortFrom(aborted)
  else for (const signal of new Set(signals)) {
    const listener = () => abortFrom(signal)
    listeners.set(signal, listener)
    signal.addEventListener('abort', listener, { once: true })
  }
  return { signal: controller.signal, dispose }
}
