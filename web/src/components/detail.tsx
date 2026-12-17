import { CircleAlert, Info } from "lucide-react"
import type { ReactNode } from "react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import type { AccountStatus, WindowStatus } from "@/lib/api"
import { accountStatusLabel, decisionLabel, hasTime, measurementSource, percent, quotaWindowLabel, time, windowDeadlines } from "@/lib/format"
import { thresholdSource } from "@/lib/policy"

export function Notice({ title, children, error = false }: { title: string; children: ReactNode; error?: boolean }) {
  const Icon = error ? CircleAlert : Info
  return (
    <Alert variant={error ? "destructive" : "default"} role={error ? "alert" : "status"}>
      <Icon aria-hidden="true" />
      <AlertTitle className="line-clamp-none">{title}</AlertTitle>
      <AlertDescription>{children}</AlertDescription>
    </Alert>
  )
}

export function AccountBadge({ account }: { account: AccountStatus }) {
  return (
    <div className="flex flex-wrap gap-1.5">
      <Badge variant="outline" className={
        account.status === "excluded" ? "border-warning/25 bg-warning/10 text-warning" :
        account.status === "error" ? "border-destructive/25 bg-destructive/10 text-destructive" : "bg-muted text-muted-foreground"
      }>{accountStatusLabel(account)}</Badge>
      {account.disabled && account.status !== "manual_disabled" && <Badge variant="secondary">Disabled in CPA</Badge>}
      {account.discovered === false && <Badge variant="outline">Not discovered</Badge>}
    </div>
  )
}

export function WindowDeadlines({ window }: { window: WindowStatus }) {
  const { reset, release, lead } = windowDeadlines(window)
  return <div className="text-xs text-muted-foreground">
    <p>Provider reset: {reset}</p>
    {release && <p>Window exclusion cutoff: {release}</p>}
    {lead && <p>Early-release setting: {lead}</p>}
  </div>
}

export function WindowDetails({ window }: { window: WindowStatus }) {
  return (
    <div className="space-y-0.5">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3">
        <span className="font-medium wrap-anywhere">{quotaWindowLabel(window.id)}</span>
        <span className="font-semibold tabular-nums wrap-anywhere">{percent(window.remaining_percent)} <span className="text-xs font-normal text-muted-foreground">left</span></span>
      </div>
      <p className="text-xs text-muted-foreground">{typeof window.threshold_percent === "number" ? `Threshold ${percent(window.threshold_percent)} · ${thresholdSource(window.threshold_source)}` : "Threshold not recorded"}</p>
      <WindowDeadlines window={window} />
      {(hasTime(window.observed_at) || window.source) && <p className="text-xs text-muted-foreground">Measured at: {time(window.observed_at)}{window.source && ` · ${measurementSource(window.source)}`}</p>}
      {window.decision && <p className="text-xs font-medium">{decisionLabel(window.decision)}</p>}
    </div>
  )
}
