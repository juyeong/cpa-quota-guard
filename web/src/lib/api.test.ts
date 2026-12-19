import assert from "node:assert/strict"
import { test } from "node:test"
import { APIError, errorMessage, evaluate, isDenied, policy, save, status, type Rule } from "./api.ts"

const key = "synthetic-test-key"
const prefix = "/v0/management/plugins/quota-guard/"
const signal = new AbortController().signal

test("all operations use fixed same-origin management endpoints and never forward key via redirects", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async (_url: string, _init: RequestInit) => Response.json({}))
  const rules: Rule[] = [
    { provider: "claude", window_id: "five-hour", threshold_percent: 22 },
    { provider: "claude", account_id: "account", window_id: "five-hour", threshold_percent: 30, release_before_reset_minutes: 0 },
    { provider: "codex", window_id: "weekly", threshold_percent: 25, release_before_reset_minutes: 45 },
  ]
  await status(key, signal)
  await policy(key, signal)
  await save(key, signal, "rev", rules)
  await evaluate(key, signal, rules, "claude", "account")

  const expected: [string, string, object?][] = [
    ["status", "GET"],
    ["policy", "GET"],
    ["policy", "PUT", { revision: "rev", rules }],
    ["evaluate", "POST", { provider: "claude", account_id: "account", rules }],
  ]
  assert.equal(fetch.mock.calls.length, expected.length)
  expected.forEach(([endpoint, method, body], i) => {
    const [url, init] = fetch.mock.calls[i].arguments
    assert.ok(init)
    const headers = new Headers(init.headers)
    assert.equal(url, prefix + endpoint)
    assert.equal(headers.get("authorization"), `Bearer ${key}`)
    assert.equal(init.method, method)
    assert.deepEqual(typeof init.body === "string" ? JSON.parse(init.body) : init.body, body)
    assert.equal(init.mode, "same-origin")
    assert.equal(init.credentials, "same-origin")
    assert.equal(init.redirect, "error")
    assert.equal(init.cache, "no-store")
    assert.equal(init.referrerPolicy, "no-referrer")
    assert.equal(init.signal, signal)
  })
})

test("the shared client rejects invalid header values before sending a request", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({}))
  await assert.rejects(status("invalid\r\nkey", signal), TypeError)
  assert.equal(fetch.mock.calls.length, 0)
})

test("management errors retain status, suppress auth errors and do not echo the key", async (t) => {
  let code = 409
  let text = "The policy changed."
  t.mock.method(globalThis, "fetch", async () => Response.json({ error: text }, { status: code }))
  const fallback = "Could not save the policy."
  await assert.rejects(save(key, signal, "old", []), (error: unknown) =>
    error instanceof APIError && error.status === 409 && errorMessage(error, fallback) === text,
  )
  code = 400
  text = `Proxy echoed ${key}`
  await assert.rejects(save(key, signal, "old", []), (error: unknown) =>
    error instanceof APIError && error.status === 400 && error.message === "CPA returned HTTP 400." && errorMessage(error, fallback) === fallback,
  )
  text = "  "
  await assert.rejects(save(key, signal, "old", []), (error: unknown) => errorMessage(error, fallback) === fallback)
  assert.equal(errorMessage(new TypeError("Network error"), fallback), fallback)
  code = 403
  text = "Proxy denied account with raw details"
  await assert.rejects(status(key, signal), (error: unknown) => error instanceof APIError && isDenied(error) && error.message === "CPA returned HTTP 403.")
})
