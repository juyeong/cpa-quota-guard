import assert from "node:assert/strict"
import { test } from "node:test"
import { readWithTimeout } from "./read-timeout.ts"

function stalled(signal: AbortSignal): Promise<never> {
  return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }))
}

test("a stalled management read times out without canceling its parent or blocking another read", async () => {
  const operation = new AbortController()
  await assert.rejects(readWithTimeout(operation.signal, stalled, 1), { name: "TimeoutError" })
  assert.equal(operation.signal.aborted, false)
  assert.equal(await readWithTimeout(operation.signal, async () => "status"), "status")
})

test("canceling an operation aborts its current read and prevents further reads", async () => {
  const operation = new AbortController()
  const pending = readWithTimeout(operation.signal, stalled)
  operation.abort()
  await assert.rejects(pending, { name: "AbortError" })
  await assert.rejects(readWithTimeout(operation.signal, () => assert.fail("read after cancellation")), { name: "AbortError" })
})
