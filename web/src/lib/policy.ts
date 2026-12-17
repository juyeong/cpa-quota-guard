import type { Policy, Rule, Scope, Target, ThresholdSource } from "./api.ts"
import { quotaWindowLabel } from "./format.ts"

const sourceLabel: Record<ThresholdSource, string> = {
  global: "Plugin default",
  provider_window: "Provider + window rule",
  account_window: "Account + window rule",
}

type GroupScope = Pick<Scope, "provider" | "account_id">

export function scopeKey({ provider, account_id, window_id }: Scope) {
  return JSON.stringify([provider, account_id ?? "", window_id])
}

export function editGroupKey({ provider, account_id }: GroupScope) {
  return JSON.stringify([provider, account_id ?? ""])
}

export const accountKey = editGroupKey

export function thresholdSource(source: ThresholdSource = "global") {
  return sourceLabel[source]
}

// Resolve the rule once for both fields. An absent lead time on this rule
// means the window default, not a second lookup through lower-priority rules.
export function resolvePolicy(rules: Rule[], scope: Scope, fallback: number, inherit = false): {
  percent: number
  source: ThresholdSource
  releaseMinutes?: number
} {
  const { provider, account_id, window_id } = scope
  const matchesWindow = (rule: Rule) => rule.provider === provider && rule.window_id === window_id
  const direct = inherit ? undefined : rules.find((rule) => matchesWindow(rule) && (rule.account_id ?? "") === (account_id ?? ""))
  const rule = direct ?? (account_id ? rules.find((rule) => matchesWindow(rule) && !rule.account_id) : undefined)
  if (!rule) return { percent: fallback, source: "global" }
  const releaseMinutes = rule.release_before_reset_minutes
  return { percent: rule.threshold_percent, source: rule.account_id ? "account_window" : "provider_window", ...(releaseMinutes !== undefined && { releaseMinutes }) }
}

export interface Option {
  scope: Scope
  label: string
  hint: string
  groupLabel: string
  discoverable: boolean
}

export function scopeOptions(targets: Target[], saved: Rule[], draft: Rule[]) {
  const options = new Map<string, Option>()
  const accounts = new Map(targets.map((target) => [accountKey(target), target]))
  const add = ({ provider, account_id, window_id }: Scope, discoverable: boolean) => {
    const scope = { provider, ...(account_id && { account_id }), window_id }
    const key = scopeKey(scope)
    if (options.has(key)) return
    const name = accounts.get(editGroupKey(scope))?.name || account_id
    const groupLabel = name ? `${provider} / ${name}` : provider
    const hint = thresholdSource(account_id ? "account_window" : "provider_window")
    options.set(key, { scope, label: `${groupLabel} / ${quotaWindowLabel(window_id)}`, hint, groupLabel, discoverable })
  }
  // Supported windows are advertised in targets; a measured window is not necessarily a supported rule selector.
  for (const { provider, account_id, window_ids } of targets) {
    for (const window_id of window_ids) {
      add({ provider, window_id }, true)
      add({ provider, account_id, window_id }, true)
    }
  }
  for (const rule of [...saved, ...draft]) add(rule, false)
  return options
}

export function editGroups(options: Map<string, Option>) {
  const groups = new Map<string, { label: string; hint: string; keywords: string[]; discoverable: boolean; rows: Option[] }>()
  for (const option of options.values()) {
    const { provider, account_id } = option.scope
    const key = editGroupKey(option.scope)
    let group = groups.get(key)
    if (!group) {
      group = { label: option.groupLabel, hint: account_id ? "Account" : "Provider", keywords: [provider, account_id ?? ""], discoverable: false, rows: [] }
      groups.set(key, group)
    }
    group.discoverable ||= option.discoverable
    group.rows.push(option)
  }
  return groups
}

export function windowReleaseDefault(defaults: Policy["window_release_defaults"], { provider, window_id }: Scope) {
  if (!Object.hasOwn(defaults, provider)) return undefined
  const windows = defaults[provider]
  return Object.hasOwn(windows, window_id) ? windows[window_id] : undefined
}

export function releaseDefaultPlaceholder(windowMinutes?: number) {
  return windowMinutes === undefined ? undefined : String(windowMinutes)
}

// Scope is compared separately; omitted and explicit zero must never compare equal.
export function sameRuleValues(before?: Rule, after?: Rule) {
  return before?.threshold_percent === after?.threshold_percent &&
    before?.release_before_reset_minutes === after?.release_before_reset_minutes
}

export function ruleChanges(before: Rule[], after: Rule[]) {
  const saved = new Map(before.map((rule) => [scopeKey(rule), rule]))
  const draft = new Map(after.map((rule) => [scopeKey(rule), rule]))
  return Array.from(new Set([...saved.keys(), ...draft.keys()])).flatMap((key) => {
    const from = saved.get(key)
    const to = draft.get(key)
    return sameRuleValues(from, to) ? [] : [{ key, from, to }]
  })
}

export function upsertRule(rules: Rule[], rule: Rule) {
  const key = scopeKey(rule)
  return [...rules.filter((existing) => scopeKey(existing) !== key), rule]
}

export function validThreshold(value: string, policy: Policy) {
  const percent = Number(value)
  return /^\d+$/.test(value) && percent >= policy.min_threshold_percent && percent <= policy.max_threshold_percent
}

// The editor's blank input is the only representation that omits the field.
export function parseReleaseMinutes(value: string, policy: Policy): number | undefined | null {
  if (value === "") return undefined
  const minutes = Number(value)
  return /^\d+$/.test(value) && minutes >= policy.min_release_before_reset_minutes && minutes <= policy.max_release_before_reset_minutes ? minutes : null
}

export function hasUnavailableEdits(policy: Policy, targets: Target[], draft: Rule[]) {
  const options = scopeOptions(targets, policy.rules, draft)
  return ruleChanges(policy.rules, draft).some(({ key, to }) => to && !options.get(key)?.discoverable)
}

export interface Draft {
  policy: Policy
  targets: Target[]
  rules: Rule[]
  conflict: boolean
}

export function newDraft(policy: Policy): Draft {
  return { policy, targets: policy.targets, rules: policy.rules, conflict: false }
}

export function refreshDraft(previous: Draft | null, current: Policy): Draft {
  if (!previous || (!previous.conflict && !ruleChanges(previous.policy.rules, previous.rules).length)) return newDraft(current)
  // Never silently rebase a dirty draft onto another writer's revision.
  return {
    ...previous,
    policy: { ...current, revision: previous.policy.revision, rules: previous.policy.rules },
    targets: current.targets,
    conflict: previous.conflict || previous.policy.revision !== current.revision,
  }
}
