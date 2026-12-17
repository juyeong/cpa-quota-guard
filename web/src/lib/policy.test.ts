import assert from "node:assert/strict"
import { test } from "node:test"
import type { Policy, Rule, Target } from "./api.ts"
import { editGroupKey, editGroups, hasUnavailableEdits, newDraft, parseReleaseMinutes, refreshDraft, releaseDefaultPlaceholder, resolvePolicy, ruleChanges, scopeKey, scopeOptions, thresholdSource, upsertRule, validThreshold, windowReleaseDefault } from "./policy.ts"

const target: Target = { provider: "claude", account_id: "account-a.json", name: "Team A", window_ids: ["five-hour"] }
const other: Target = { provider: "claude", account_id: "account-b.json", name: "Team B", window_ids: ["weekly"] }
const disconnected: Rule = { provider: "codex", account_id: "disconnected.json", window_id: "weekly", threshold_percent: 30 }
const readPolicy = (revision = "0", rules: Rule[] = [], targets = [target, other]): Policy => ({
  revision, threshold_percent: 20, min_threshold_percent: 1, max_threshold_percent: 100, rules, targets,
  min_release_before_reset_minutes: 0, max_release_before_reset_minutes: 10080,
  release_defaults: { five_hour: 15, weekly: 120, other: 0 },
  window_release_defaults: { claude: { "five-hour": 15, weekly: 120, "cloud-session-credits": 0 } },
})

const scope = { provider: "claude", account_id: target.account_id, window_id: "five-hour" }

test("threshold resolution prefers account + window, then provider + window, then the plugin default", () => {
  const providerScope = { provider: scope.provider, window_id: scope.window_id }
  const rules: Rule[] = [
    { ...providerScope, threshold_percent: 45 },
    { ...scope, threshold_percent: 65 },
  ]
  const expected = [
    { percent: 20, source: "global" },
    { percent: 45, source: "provider_window" },
    { percent: 65, source: "account_window" },
  ]
  expected.forEach((result, length) => assert.deepEqual(resolvePolicy(rules.slice(0, length), scope, 20), result))
  assert.deepEqual(resolvePolicy(rules, scope, 20, true), expected[1])
  assert.deepEqual(resolvePolicy(rules, providerScope, 20), expected[1])
  assert.deepEqual(resolvePolicy(rules, providerScope, 20, true), expected[0])
  assert.deepEqual(resolvePolicy(rules, { ...scope, account_id: other.account_id }, 20), expected[1])
  assert.deepEqual(resolvePolicy(rules, { ...scope, window_id: "weekly" }, 20), expected[0])
  assert.deepEqual(resolvePolicy(rules, { ...scope, provider: "codex" }, 27), { percent: 27, source: "global" })
})

test("status and evaluation label the wire-level global source as the plugin default", () => {
  assert.equal(thresholdSource(), "Plugin default")
  assert.equal(thresholdSource("global"), "Plugin default")
  assert.equal(thresholdSource("provider_window"), "Provider + window rule")
  assert.equal(thresholdSource("account_window"), "Account + window rule")
})

test("the winning threshold rule supplies the release lead time or selects the window default", () => {
  const providerWindow = { provider: scope.provider, window_id: scope.window_id, threshold_percent: 45, release_before_reset_minutes: 50 }
  const accountWindow = { ...scope, threshold_percent: 65 }
  const rules = [providerWindow, accountWindow]

  assert.deepEqual(resolvePolicy(rules, scope, 20), { percent: 65, source: "account_window" })
  assert.deepEqual(resolvePolicy(rules, scope, 20, true), { percent: 45, source: "provider_window", releaseMinutes: 50 })
  assert.deepEqual(resolvePolicy([providerWindow, { ...accountWindow, release_before_reset_minutes: 0 }], scope, 20), { percent: 65, source: "account_window", releaseMinutes: 0 })
})

test("selector catalog uses supported windows and keeps disconnected saved scopes visible", () => {
  const options = scopeOptions([target, other], [disconnected], [])
  assert.equal(options.get(scopeKey(scope))?.label, "claude / Team A / 5-hour")
  assert.equal(options.get(scopeKey({ provider: "claude", window_id: "weekly" }))?.discoverable, true)
  assert.equal(options.has(scopeKey({ provider: "claude", account_id: target.account_id, window_id: "weekly" })), false)
  assert.equal(options.get(scopeKey(disconnected))?.discoverable, false)
  assert.equal(options.size, 5)
  assert.ok([...options.values()].every(({ scope }) => scope.provider && scope.window_id))
})

test("the picker lists accounts and providers once and their windows stay inside each editor", () => {
  const both = { ...target, window_ids: ["five-hour", "weekly"] }
  const empty = { ...target, account_id: "no-windows.json", window_ids: [] }
  const unavailable = { ...scope, window_id: "cloud-session-credits", threshold_percent: 60 }
  const options = scopeOptions([both, other, empty], [disconnected, unavailable], [])
  const groups = editGroups(options)
  const windows = (key: string) => groups.get(key)?.rows.map(({ scope }) => scope.window_id)
  assert.deepEqual([...groups.values()].map(({ label }) => label), ["claude", "claude / Team A", "claude / Team B", "codex / disconnected.json"])
  assert.deepEqual(windows(editGroupKey({ provider: "claude" })), ["five-hour", "weekly"])
  assert.deepEqual(windows(editGroupKey(both)), ["five-hour", "weekly", "cloud-session-credits"])
  assert.deepEqual(windows(editGroupKey(other)), ["weekly"])
  assert.deepEqual(windows(editGroupKey(disconnected)), ["weekly"])
  assert.equal(groups.get(editGroupKey(both))?.discoverable, true)
  assert.equal(groups.get(editGroupKey(both))?.rows[2].discoverable, false)
  assert.ok(groups.get(editGroupKey(both))?.keywords.includes(target.account_id))
  assert.equal(groups.get(editGroupKey(disconnected))?.discoverable, false)
  assert.equal(groups.has(scopeKey(scope)), false)
})

test("window defaults display exact values without replacing explicit zero or inherited settings", () => {
  const policy = readPolicy()
  const defaults = policy.window_release_defaults
  const weekly = { ...scope, window_id: "weekly" }
  const forWindow = (rules: Rule[], window = scope) => {
    const effective = resolvePolicy(rules, window, policy.threshold_percent)
    return [effective.percent, effective.releaseMinutes ?? windowReleaseDefault(defaults, window)]
  }
  assert.deepEqual(forWindow([]), [20, 15])
  assert.deepEqual(forWindow([], weekly), [20, 120])
  assert.deepEqual(forWindow([], { ...scope, window_id: "cloud-session-credits" }), [20, 0])
  const provider = { provider: "claude", window_id: "weekly", threshold_percent: 40, release_before_reset_minutes: 25 }
  assert.deepEqual(forWindow([provider], weekly), [40, 25])
  assert.deepEqual(forWindow([provider, { ...weekly, threshold_percent: 60 }], weekly), [60, 120])
  assert.deepEqual(forWindow([provider, { ...weekly, threshold_percent: 60, release_before_reset_minutes: 0 }], weekly), [60, 0])
  assert.equal(windowReleaseDefault(defaults, disconnected), undefined)
})

test("blank release inputs show exact window defaults including zero", () => {
  const policy = readPolicy()
  assert.equal(releaseDefaultPlaceholder(), undefined)
  for (const [window_id, expected] of [["five-hour", "15"], ["weekly", "120"], ["cloud-session-credits", "0"]]) {
    const minutes = windowReleaseDefault(policy.window_release_defaults, { ...scope, window_id })
    assert.equal(releaseDefaultPlaceholder(minutes), expected)
  }
  assert.equal(parseReleaseMinutes("", policy), undefined)
  assert.equal(parseReleaseMinutes("0", policy), 0)
})

test("unchanged disconnected rules are retained; changes can only remove them", () => {
  const policy = readPolicy("a", [disconnected])
  const next = upsertRule(policy.rules, { ...scope, threshold_percent: 70 })
  assert.equal(hasUnavailableEdits(policy, policy.targets, next), false)
  assert.deepEqual(next[0], disconnected)
  assert.equal(hasUnavailableEdits(policy, [], next), true)
  assert.equal(hasUnavailableEdits(policy, [], []), false)
  assert.equal(hasUnavailableEdits(policy, policy.targets, [{ ...disconnected, threshold_percent: 45 }]), true)
})

test("change review is independent of rule order and shows resets and adds", () => {
  const provider: Rule = { provider: scope.provider, window_id: scope.window_id, threshold_percent: 25 }
  const local = { ...scope, threshold_percent: 30 }
  assert.deepEqual(ruleChanges([provider, local], [local, { ...provider, account_id: "" }]), [])
  assert.deepEqual(ruleChanges([provider], [local]), [
    { key: scopeKey(provider), from: provider, to: undefined },
    { key: scopeKey(local), from: undefined, to: local },
  ])
})

test("release-only changes are shown in review and checked for unavailable scopes", () => {
  const disabled = { ...disconnected, release_before_reset_minutes: 0 }
  const custom = { ...disconnected, release_before_reset_minutes: 120 }
  const key = scopeKey(disconnected)
  assert.deepEqual(ruleChanges([disconnected], [disabled]), [{ key, from: disconnected, to: disabled }])
  assert.deepEqual(ruleChanges([disabled], [custom]), [{ key, from: disabled, to: custom }])
  assert.deepEqual(ruleChanges([custom], [disconnected]), [{ key, from: custom, to: disconnected }])
  assert.deepEqual(ruleChanges([disabled], [{ ...disabled }]), [])
  assert.equal(hasUnavailableEdits(readPolicy("a", [disconnected]), [], [disabled]), true)
  assert.equal(hasUnavailableEdits(readPolicy("a", [disabled]), [], [disabled]), false)
})

test("refresh keeps draft edits and their base revision even when another editor saves", () => {
  const saved = [{ ...scope, threshold_percent: 47 }]
  const base = readPolicy("old", saved)
  const rules = [{ ...saved[0], release_before_reset_minutes: 0 }]
  const state = { ...newDraft(base), rules }
  const current = { ...readPolicy("old", saved, [other]), window_release_defaults: { claude: { weekly: 120 } } }
  const busy = refreshDraft(state, current)
  assert.equal(busy.rules, rules)
  assert.equal(busy.conflict, false)
  assert.deepEqual(busy.targets, [other])
  assert.equal(busy.policy.window_release_defaults, current.window_release_defaults)
  const latest = readPolicy("new", [disconnected], [other])
  const conflict = refreshDraft(busy, latest)
  assert.equal(conflict.policy.revision, "old")
  assert.equal(conflict.rules, rules)
  assert.equal(conflict.conflict, true)
  assert.equal(refreshDraft({ ...conflict, rules: [] }, latest).conflict, true)
  assert.equal(refreshDraft(newDraft(base), latest).policy.revision, "new")
  assert.deepEqual(newDraft(latest).rules, [disconnected])
})

test("input validation enforces advertised integer bounds", () => {
  const policy = { ...readPolicy(), min_threshold_percent: 10, max_threshold_percent: 90 }
  for (const valid of ["10", "90", "20"]) assert.equal(validThreshold(valid, policy), true)
  for (const invalid of ["9", "91", "", "20.5", "2e1", " 20", "0x14"]) assert.equal(validThreshold(invalid, policy), false)
})

test("release input distinguishes the window default, explicit zero and invalid values", () => {
  const policy = readPolicy()
  assert.equal(parseReleaseMinutes("", policy), undefined)
  assert.equal(parseReleaseMinutes("0", policy), 0)
  assert.equal(parseReleaseMinutes("15", policy), 15)
  assert.equal(parseReleaseMinutes("10080", policy), 10080)
  for (const invalid of ["-1", "10081", "1.5", "1e2", " ", "0x10", " 15"]) assert.equal(parseReleaseMinutes(invalid, policy), null)
  assert.equal(parseReleaseMinutes("120", { ...policy, max_release_before_reset_minutes: 60 }), null)
})
