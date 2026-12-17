import assert from "node:assert/strict"
import { test } from "node:test"
import type { WindowStatus } from "./api.ts"
import { decisionLabel, time, windowDeadlines } from "./format.ts"

const reset = "2026-12-14T10:00:00Z"
const release = "2026-12-14T09:45:00Z"
const legacy: WindowStatus = { id: "five-hour", remaining_percent: 5, reset_at: reset }

test("window presentation does not infer missing or null release fields on historical triggers", () => {
  const expected = { reset: time(reset), release: undefined, lead: undefined }
  assert.deepEqual(windowDeadlines(legacy), expected)
  assert.deepEqual(windowDeadlines({ ...legacy, release_before_reset_minutes: null }), expected)
})

test("window presentation distinguishes the provider reset, effective deadline and an explicit zero", () => {
  assert.deepEqual(windowDeadlines({ ...legacy, release_before_reset_minutes: 15, release_at: release }), {
    reset: time(reset), release: time(release), lead: "15 min before reset",
  })
  assert.deepEqual(windowDeadlines({ ...legacy, release_before_reset_minutes: 0, release_at: reset }), {
    reset: time(reset), release: time(reset), lead: "At reset (early release off)",
  })
  assert.deepEqual(windowDeadlines({ reset_at: reset, release_at: release }), {
    reset: time(reset), release: time(release), lead: undefined,
  })
})

test("an unavailable account decision has an operator-facing label", () => {
  assert.equal(decisionLabel("account_unavailable"), "Account unavailable")
})

test("an early release decision explains that quota is low but the cutoff was reached", () => {
  assert.equal(decisionLabel("early_release_window"), "Below threshold · early-release cutoff reached")
})
