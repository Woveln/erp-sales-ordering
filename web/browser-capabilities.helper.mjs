const capabilities = {
  'Object.hasOwn': [Object, 'hasOwn'],
  'AbortSignal.timeout': [AbortSignal, 'timeout'],
  'AbortSignal.prototype.throwIfAborted': [AbortSignal.prototype, 'throwIfAborted'],
  'structuredClone': [globalThis, 'structuredClone'],
  'Array.prototype.toSorted': [Array.prototype, 'toSorted'],
  'AbortSignal.any': [AbortSignal, 'any'],
}

export const browserModes = ['native', ...Object.keys(capabilities), 'all six']

export async function withMissingBrowserApis(mode, run) {
  const disabled = mode === 'native' ? [] : mode === 'all six' ? Object.values(capabilities) : [capabilities[mode]]
  const restore = disabled.map(([owner, key]) => {
    const descriptor = Object.getOwnPropertyDescriptor(owner, key)
    delete owner[key]
    return () => Object.defineProperty(owner, key, descriptor)
  })
  try { return await run() }
  finally { restore.forEach(restoreProperty => restoreProperty()) }
}
