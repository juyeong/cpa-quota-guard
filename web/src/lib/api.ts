export type ThresholdSource = "global" | "provider_window" | "account_window"

export interface WindowStatus {
  id: string
  remaining_percent: number
  observed_at?: string
  reset_at?: string
  release_at?: string
  release_before_reset_minutes?: number | null
  source?: string
  threshold_percent?: number
  threshold_source?: ThresholdSource
  decision?: string
}

export interface AccountStatus {
  id: string
  name: string
  provider: string
  status: string
  disabled: boolean
  discovered?: boolean
  windows?: WindowStatus[]
  trigger_windows?: WindowStatus[]
  reasons?: string[]
  excluded_at?: string
  release_at?: string
  last_checked?: string
  retry_at?: string
  quota_check_issue?: "lookup_failed" | "no_quota_reading"
  error?: string
}

export interface Status {
  enabled: boolean
  running: boolean
  threshold_percent: number
  last_poll?: string
  next_release?: string
  error?: string
  accounts: AccountStatus[]
  settings?: { poll_interval_seconds: number; request_timeout_seconds: number }
}

export interface Scope {
  provider: string
  account_id?: string
  window_id: string
}

export interface Rule extends Scope {
  threshold_percent: number
  release_before_reset_minutes?: number
}

export interface Target {
  provider: string
  account_id: string
  name: string
  window_ids: string[]
}

export interface Policy {
  revision: string
  threshold_percent: number
  min_threshold_percent: number
  max_threshold_percent: number
  min_release_before_reset_minutes: number
  max_release_before_reset_minutes: number
  release_defaults: { five_hour: number; weekly: number; other: number }
  window_release_defaults: Record<string, Record<string, number>>
  rules: Rule[]
  targets: Target[]
}

export interface Evaluation {
  account: AccountStatus
  windows: (WindowStatus & { threshold_percent: number; decision: string })[]
  would_exclude_until?: string
}

export class APIError extends Error {
  readonly status: number
  readonly detail?: string
  constructor(status: number, detail?: string) {
    super(detail ?? `CPA returned HTTP ${status}.`)
    this.status = status
    this.detail = detail
  }
}

export function isDenied(error: unknown) {
  return error instanceof APIError && (error.status === 401 || error.status === 403)
}

const base = "/v0/management/plugins/quota-guard/"
type Request =
  | { endpoint: "status" | "policy"; method: "GET" }
  | { endpoint: "policy"; method: "PUT"; body: { revision: string; rules: Rule[] } }
  | { endpoint: "evaluate"; method: "POST"; body: { rules: Rule[]; provider: string; account_id: string } }

async function request<T>(key: string, signal: AbortSignal, input: Request): Promise<T> {
  const headers = new Headers({ Authorization: `Bearer ${key}`, Accept: "application/json" })
  if ("body" in input) headers.set("Content-Type", "application/json")
  const response = await fetch(base + input.endpoint, {
    method: input.method,
    headers,
    body: "body" in input ? JSON.stringify(input.body) : undefined,
    mode: "same-origin",
    credentials: "same-origin",
    redirect: "error",
    cache: "no-store",
    referrerPolicy: "no-referrer",
    signal,
  })
  if (!response.ok) {
    let detail: string | undefined
    // Do not surface authentication responses or arbitrary proxy HTML.
    if (response.status !== 401 && response.status !== 403 && response.headers.get("content-type")?.includes("application/json")) {
      const data: unknown = await response.json().catch(() => null)
      if (data && typeof data === "object" && "error" in data && typeof data.error === "string" && data.error.trim() && !data.error.includes(key)) {
        detail = data.error.trim()
      }
    }
    throw new APIError(response.status, detail)
  }
  return response.json() as Promise<T>
}

export function status(key: string, signal: AbortSignal) {
  return request<Status>(key, signal, { endpoint: "status", method: "GET" })
}

export function policy(key: string, signal: AbortSignal) {
  return request<Policy>(key, signal, { endpoint: "policy", method: "GET" })
}

export function save(key: string, signal: AbortSignal, revision: string, rules: Rule[]) {
  return request<Policy>(key, signal, { endpoint: "policy", method: "PUT", body: { revision, rules } })
}

export function evaluate(key: string, signal: AbortSignal, rules: Rule[], provider: string, account_id: string) {
  return request<Evaluation>(key, signal, { endpoint: "evaluate", method: "POST", body: { rules, provider, account_id } })
}

export function errorMessage(error: unknown, fallback: string) {
  return error instanceof APIError ? error.detail ?? fallback : fallback
}
