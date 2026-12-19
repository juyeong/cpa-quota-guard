// Bound a management read without canceling the rest of the parent operation.
export async function readWithTimeout<T>(signal: AbortSignal, read: (signal: AbortSignal) => Promise<T>, timeoutMS = 8_000): Promise<T> {
  signal.throwIfAborted()
  const request = new AbortController()
  const cancel = () => request.abort(signal.reason)
  signal.addEventListener("abort", cancel, { once: true })
  const timer = setTimeout(() => request.abort(new DOMException("Management read timed out.", "TimeoutError")), timeoutMS)
  try {
    return await read(request.signal)
  } finally {
    clearTimeout(timer)
    signal.removeEventListener("abort", cancel)
  }
}
