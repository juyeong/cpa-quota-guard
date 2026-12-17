import type { AccountStatus, Status } from "./api.ts"
import { quotaWindowLabel, timestamp } from "./format.ts"

export function exclusionReasons(account: AccountStatus) {
  if (timestamp(account.release_at) === undefined) return []
  const triggers = new Map(account.trigger_windows?.map((window) => [window.id, window]))
  const ids = account.reasons?.length ? account.reasons : triggers.keys()
  return Array.from(new Set(ids), (id) => ({ id, label: quotaWindowLabel(id), window: triggers.get(id) }))
}

// Compare the deadlines in one snapshot without reinterpreting them using the
// browser's clock. CPA returns RFC 3339 timestamps, sometimes with nanoseconds.
function releaseTime(value?: string) {
  const millis = timestamp(value)
  if (!value || millis === undefined) return undefined
  const fraction = /\.(\d+)(?:Z|[+-]\d{2}:\d{2})$/.exec(value)?.[1] ?? ""
  return BigInt(millis) * 1_000_000n + BigInt(fraction.padEnd(9, "0").slice(3, 9))
}

export function candidateKey(account: Pick<AccountStatus, "provider" | "id">) {
  return JSON.stringify([account.provider.toLowerCase(), account.id])
}

export function sameTargetAccount(account: Pick<AccountStatus, "provider" | "id">, target: { provider: string; account_id: string }) {
  return candidateKey(account) === candidateKey({ provider: target.provider, id: target.account_id })
}

export function retainedReadingsLabel(issue?: AccountStatus["quota_check_issue"]) {
  if (issue === "lookup_failed") return "Previous readings — latest check failed"
  if (issue === "no_quota_reading") return "Previous readings — latest check returned no quota"
  return undefined
}

export function latestExclusion(accounts: AccountStatus[] | undefined, account: Pick<AccountStatus, "provider" | "id">) {
  const key = candidateKey(account)
  let selected: AccountStatus | undefined
  let deadline: bigint | undefined
  for (const candidate of accounts ?? []) {
    if (candidateKey(candidate) !== key) continue
    const release = releaseTime(candidate.release_at)
    if (release === undefined || (deadline !== undefined && release <= deadline)) continue
    selected = candidate
    deadline = release
  }
  return selected
}

export function overviewSummary(status: Status) {
  const exclusions = new Map<string, { account: AccountStatus; deadline: bigint }>()
  const failed = new Set<string>()
  const unmeasured = new Set<string>()
  for (const account of status.accounts ?? []) {
    const key = candidateKey(account)
    const deadline = releaseTime(account.release_at)
    if (status.enabled && deadline !== undefined) {
      const current = exclusions.get(key)
      // Match the scheduler: one candidate can have more than one saved record.
      if (!current || current.deadline < deadline) exclusions.set(key, { account, deadline })
    }
    if (account.disabled || account.discovered === false || account.status === "unsupported") continue
    if (account.quota_check_issue === "lookup_failed") failed.add(key)
    if (account.quota_check_issue === "no_quota_reading") unmeasured.add(key)
  }
  let next: bigint | undefined
  let releasing: { account: AccountStatus; deadline: bigint }[] = []
  for (const entry of exclusions.values()) {
    if (next === undefined || entry.deadline < next) {
      next = entry.deadline
      releasing = [entry]
    } else if (entry.deadline === next) {
      releasing.push(entry)
    }
  }
  return {
    excluded: exclusions.size,
    releasing,
    lookupFailed: failed.size,
    noReading: unmeasured.size,
    worker: !status.enabled ? "Disabled" : status.running ? "Running" : "Stopped",
  }
}
