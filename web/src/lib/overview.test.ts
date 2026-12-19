import assert from "node:assert/strict"
import { test } from "node:test"
import type { AccountStatus, Status } from "./api.ts"
import { accountStatusLabel, quotaWindowLabel, timestamp } from "./format.ts"
import { accountProviders, deadlineDistance, exclusionReasons, overviewSummary, providerLabel, quotaMeter, retainedReadingsLabel, sameTargetAccount } from "./overview.ts"

const deadline = (value: string) => {
  const fraction = /\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/.exec(value)?.[1] ?? ""
  return BigInt(timestamp(value) ?? 0) * 1_000_000n + BigInt(fraction.padEnd(9, "0").slice(3, 9))
}

const account = (id: string, values: Partial<AccountStatus> = {}): AccountStatus => ({
  id, name: id, provider: "codex", discovered: true, status: "active", disabled: false, ...values,
})
const snapshot = (accounts: AccountStatus[], values: Partial<Status> = {}): Status => ({
  accounts, enabled: true, running: true, threshold_percent: 20, ...values,
})

test("exclusions count real schedules, including restored records and CPA-disabled accounts with a Guard deadline", () => {
  const at = "2026-12-19T05:28:06Z"
  const disabled = account("disabled", { disabled: true, status: "manual_disabled", release_at: at })
  const restored = account("restored", { discovered: false, status: "excluded", release_at: "2026-12-19T14:28:06+09:00" })
  const summary = overviewSummary(snapshot([account("manual", { disabled: true }), disabled, restored, account("zero", { release_at: "0001-01-01T00:00:00Z" })]))
  assert.equal(summary.excluded, 2)
  assert.deepEqual(summary.releasing, [
    { account: disabled, deadline: deadline(at) },
    { account: restored, deadline: deadline("2026-12-19T14:28:06+09:00") },
  ])
})

test("next release uses the last deadline per CPA candidate and keeps distinct nanosecond deadlines separate", () => {
  const first = account("a", { release_at: "2026-12-19T05:28:06Z" })
  const later = account("a", { provider: "CODEX", release_at: "2026-12-19T05:28:06.000000002Z" })
  const next = account("b", { release_at: "2026-12-19T05:28:06.000000001Z" })
  const summary = overviewSummary(snapshot([first, later, next]))
  assert.equal(summary.excluded, 2)
  assert.deepEqual(summary.releasing, [{ account: next, deadline: deadline(next.release_at!) }])
  assert.equal(summary.releasing[0].account.release_at, next.release_at)
})

test("quota check issues distinguish lookup failure, missing measurements, and skipped accounts", () => {
  const issue = { quota_check_issue: "lookup_failed" } as const
  const failed = account("failed", { status: "error", ...issue, windows: [{ id: "weekly", remaining_percent: 50 }] })
  const summary = overviewSummary(snapshot([
    failed, failed,
    account("empty", { status: "unmeasured", quota_check_issue: "no_quota_reading" }),
    account("no-reset", { status: "error", windows: [{ id: "weekly", remaining_percent: 0 }] }),
    account("api-key", { status: "unsupported" }),
    account("disabled", { disabled: true, ...issue }),
    account("undiscovered", { discovered: false, ...issue }),
    account("pending"),
  ]))
  assert.equal(summary.lookupFailed, 1)
  assert.equal(summary.noReading, 1)
})

test("exclusion summaries use trigger readings, not latest measurements or current thresholds", () => {
  const row = account("protected", {
    release_at: "2026-12-19T05:28:06Z",
    reasons: ["weekly", "legacy-window", "weekly"],
    windows: [{ id: "weekly", remaining_percent: 80, threshold_percent: 40 }],
    trigger_windows: [{ id: "weekly", remaining_percent: 0 }],
  })
  assert.deepEqual(exclusionReasons(row), [
    { id: "weekly", label: "Weekly", window: { id: "weekly", remaining_percent: 0 } },
    { id: "legacy-window", label: "legacy-window", window: undefined },
  ])
  assert.deepEqual(exclusionReasons({ ...row, release_at: undefined }), [])
  assert.equal(quotaWindowLabel("five-hour"), "5-hour")
  assert.equal(quotaWindowLabel("seven-day"), "Weekly")
  assert.equal(quotaWindowLabel("seven-day-opus"), "seven-day-opus")
})

test("overview labels distinguish Guard eligibility, check failures, and CPA disables", () => {
  assert.equal(accountStatusLabel(account("active")), "Not excluded")
  assert.equal(accountStatusLabel(account("failed", { status: "error", quota_check_issue: "lookup_failed" })), "Lookup failed")
  assert.equal(accountStatusLabel(account("past-reset", { status: "error" })), "Quota error")
  assert.equal(accountStatusLabel(account("empty", { status: "unmeasured", quota_check_issue: "no_quota_reading" })), "No quota reading")
  assert.equal(accountStatusLabel(account("disabled", { status: "manual_disabled", disabled: true, quota_check_issue: "lookup_failed" })), "Disabled in CPA")
})

test("worker state does not imply completed checks, and disabled Guard has no scheduled release", () => {
  assert.equal(overviewSummary(snapshot([])).worker, "Running")
  assert.equal(overviewSummary(snapshot([], { running: false })).worker, "Stopped")
  const summary = overviewSummary(snapshot([account("saved", { release_at: "2026-12-19T05:28:06Z" })], { enabled: false }))
  assert.equal(summary.worker, "Disabled")
  assert.equal(summary.excluded, 0)
  assert.deepEqual(summary.releasing, [])
})

test("diagnostics account matching follows canonical provider casing", () => {
  const row = account("a", { provider: "Codex" })
  assert.equal(sameTargetAccount(row, { provider: "codex", account_id: "a" }), true)
  assert.equal(sameTargetAccount(row, { provider: "claude", account_id: "a" }), false)
  assert.equal(sameTargetAccount(row, { provider: "codex", account_id: "other" }), false)
})

test("retained readings are labeled for both lookup failures and empty readings", () => {
  assert.equal(retainedReadingsLabel("lookup_failed"), "Previous readings — latest check failed")
  assert.equal(retainedReadingsLabel("no_quota_reading"), "Previous readings — latest check returned no quota")
  assert.equal(retainedReadingsLabel(undefined), undefined)
})

test("quota meters show measured zero and mark only strictly below threshold", () => {
  const meter = (remaining_percent: number, threshold_percent?: number) => quotaMeter({ id: "weekly", remaining_percent, threshold_percent })
  assert.deepEqual(meter(0, 20), { remaining: 0, threshold: 20, low: true })
  assert.equal(meter(19.999, 20).low, true)
  assert.equal(meter(20, 20).low, false)
  assert.equal(quotaMeter({ id: "weekly", remaining_percent: 20 - 1e-10, threshold_percent: 20, decision: "at_threshold" }).low, false)
  assert.deepEqual(meter(40), { remaining: 40, threshold: undefined, low: false })
})

test("deadline presentation distinguishes missing, elapsed, and upcoming times", () => {
  const now = Date.parse("2026-12-19T00:00:00Z")
  assert.equal(deadlineDistance(undefined, now), undefined)
  assert.equal(deadlineDistance("0001-01-01T00:00:00Z", now), undefined)
  assert.equal(deadlineDistance("2026-12-19T00:00:00Z", now), "passed")
  assert.equal(deadlineDistance("2026-12-19T00:00:01Z", now), "in <1m")
  assert.equal(deadlineDistance("2026-12-19T01:03:00Z", now), "in 1h 3m")
  assert.equal(deadlineDistance("2026-12-21T04:30:00Z", now), "in 2d 4h")
})

test("provider filters group mixed casing without changing account identifiers", () => {
  assert.deepEqual(accountProviders([account("a"), account("b", { provider: "Codex" }), account("c", { provider: "claude" })]), [["claude", 1], ["codex", 2]])
})

test("provider labels preserve unrecognized provider IDs as text", () => {
  assert.equal(providerLabel("google_ultra"), "Google Ultra")
  assert.equal(providerLabel("constructor"), "constructor")
  assert.equal(providerLabel("__proto__"), "__proto__")
})
