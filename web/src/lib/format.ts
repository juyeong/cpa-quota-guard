import type { AccountStatus } from "./api.ts"

const dateFormat = new Intl.DateTimeFormat("en-GB", {
  timeZone: "Asia/Seoul",
  year: "numeric", month: "short", day: "numeric",
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
})

export function timestamp(value?: string) {
  if (!value || value.startsWith("0001-01-01")) return undefined
  const at = Date.parse(value)
  return Number.isNaN(at) ? undefined : at
}

export function time(value?: string) {
  const at = timestamp(value)
  return at === undefined ? "—" : dateFormat.format(at)
}

export function hasTime(value?: string) {
  return timestamp(value) !== undefined
}

// Preserve near-threshold precision (e.g. 19.999% vs. 20%) when displaying decisions.
export function percent(value: number) {
  return `${value}%`
}

export function releaseLeadLabel(minutes: number) {
  return minutes === 0 ? "At reset (early release off)" : `${minutes} min before reset`
}

export function windowDeadlines(window: { reset_at?: string; release_at?: string; release_before_reset_minutes?: number | null }) {
  const { reset_at, release_at, release_before_reset_minutes: minutes } = window
  return {
    reset: time(reset_at),
    // Do not infer a window deadline or lead time for historical trigger records.
    release: hasTime(release_at) || typeof minutes === "number" ? time(release_at) : undefined,
    lead: typeof minutes === "number" ? releaseLeadLabel(minutes) : undefined,
  }
}

export function accountStatusLabel({ status, quota_check_issue }: AccountStatus) {
  if (status === "error" && quota_check_issue === "lookup_failed") return "Lookup failed"
  if ((status === "error" || status === "unmeasured") && quota_check_issue === "no_quota_reading") return "No quota reading"
  return ({
    active: "Not excluded",
    excluded: "Excluded",
    manual_disabled: "Disabled in CPA",
    unmeasured: "Unmeasured",
    unsupported: "Unsupported",
    error: "Quota error",
  } as Record<string, string>)[status] ?? status
}

export function quotaWindowLabel(id: string) {
  if (id === "five-hour") return "5-hour"
  if (id === "weekly" || id === "seven-day") return "Weekly"
  return id
}

export function measurementSource(value?: string) {
  if (value === "response_headers") return "Response headers"
  if (value === "poll") return "Poll"
  return value || "—"
}

export function decisionLabel(value: string) {
  return ({
    no_new_measurement: "No valid measurement",
    above_threshold: "Above threshold",
    at_threshold: "Equal to threshold",
    below_threshold: "Below threshold",
    missing_future_reset: "Missing a future reset",
    reset_elapsed: "Reset already passed",
    early_release_window: "Below threshold · early-release cutoff reached",
    already_released: "Already released for this provider reset",
    before_policy_change: "Measured before the policy change",
    disabled_in_cpa: "Disabled in CPA",
    guard_disabled: "Quota Guard disabled",
    account_unavailable: "Account unavailable",
    stale_observation: "Stale observation",
  } as Record<string, string>)[value] ?? value.replaceAll("_", " ")
}
