import { CalendarClock, ChevronDown, CircleAlert, ListFilter, Search, ShieldAlert } from "lucide-react"
import { useEffect, useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { AccountBadge, Notice, WindowDetails } from "@/components/detail"
import type { AccountStatus, Status, WindowStatus } from "@/lib/api"
import { hasTime, percent, quotaWindowLabel, time } from "@/lib/format"
import { accountProviders, candidateKey, deadlineDistance, exclusionReasons, overviewSummary, providerLabel, quotaMeter, retainedReadingsLabel } from "@/lib/overview"

function Deadline({ value, now }: { value?: string; now: number }) {
  if (!hasTime(value)) return <span>—</span>
  return <span className="tabular-nums"><time dateTime={value}>{time(value)}</time><span className="text-muted-foreground"> · {deadlineDistance(value, now)}</span></span>
}

function QuotaReading({ window, now }: { window: WindowStatus; now: number }) {
  const { remaining, threshold, low } = quotaMeter(window)
  const tone = low ? remaining === 0 ? "text-destructive" : "text-warning" : "text-success"
  const label = quotaWindowLabel(window.id)
  return (
    <li className="space-y-1.5">
      <div className="flex flex-wrap items-baseline justify-between gap-x-2 text-sm">
        <span className="min-w-0 font-medium wrap-anywhere">{label}</span>
        <span className={`shrink-0 font-semibold tabular-nums ${tone}`}>{percent(remaining)} left</span>
      </div>
      <div className="relative mx-px h-2 rounded-full bg-muted" aria-hidden="true">
        <div className={`h-full rounded-full bg-current ${tone}`} style={{ width: `${remaining}%` }} />
        {threshold !== undefined && <span className="absolute -inset-y-0.5 w-0.5 -translate-x-1/2 rounded-full bg-foreground" style={{ left: `${threshold}%` }} />}
      </div>
      <div className="flex flex-wrap justify-between gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
        <span>Provider reset: <Deadline value={window.reset_at} now={now} /></span>
        {threshold !== undefined && <span className="tabular-nums">Threshold: {percent(threshold)}</span>}
      </div>
    </li>
  )
}

function AccountCard({ account, now }: { account: AccountStatus; now: number }) {
  const [expanded, setExpanded] = useState(false)
  const id = useId()
  const name = account.name || account.id
  const causes = exclusionReasons(account)
  const retainedLabel = retainedReadingsLabel(account.quota_check_issue)
  const scheduled = hasTime(account.release_at)
  const retrying = hasTime(account.retry_at)
  return (
    <Card role="article" aria-labelledby={`${id}-title`} className={`min-w-0 gap-0 overflow-hidden py-0 ${scheduled ? "border-t-2 border-t-warning/70" : ""}`}>
      <CardHeader className="gap-1.5 px-4 py-4 sm:px-5">
        <p className="text-xs font-medium tracking-wide text-muted-foreground uppercase wrap-anywhere">{providerLabel(account.provider)}</p>
        <h3 id={`${id}-title`} className="text-base font-semibold wrap-anywhere">{name}</h3>
        <AccountBadge account={account} />
      </CardHeader>
      <CardContent className="flex flex-1 flex-col gap-4 px-4 pb-4 sm:px-5">
        {(scheduled || retrying) && <div className="space-y-2 rounded-lg border bg-muted/40 p-3 text-xs">
          {scheduled && <div>
            <p className="font-semibold text-warning">Scheduled release</p>
            <Deadline value={account.release_at} now={now} />
            {!!causes.length && <ul className="mt-1 space-y-0.5 text-muted-foreground">
              {causes.map(({ id: cause, label, window }) => <li key={cause} className="wrap-anywhere">
                {label}{window ? `: ${percent(window.remaining_percent)} left at exclusion` : " triggered exclusion"}
                {typeof window?.threshold_percent === "number" && ` · threshold ${percent(window.threshold_percent)}`}
              </li>)}
            </ul>}
          </div>}
          {retrying && <div className={scheduled ? "border-t pt-2" : undefined}>
            <p className="font-semibold">Quota checks paused until</p>
            <Deadline value={account.retry_at} now={now} />
          </div>}
        </div>}
        {account.windows?.length ? <div className="space-y-2">
          {retainedLabel && <p className="text-xs font-medium text-muted-foreground">{retainedLabel}</p>}
          <ul className="space-y-4" aria-label="Latest quota readings">{account.windows.map((window) => <QuotaReading key={window.id} window={window} now={now} />)}</ul>
        </div> : <p className="rounded-md bg-muted/50 px-3 py-2 text-sm text-muted-foreground">No quota measurements</p>}
        <div className="mt-auto border-t pt-2">
          <Button variant="ghost" size="sm" type="button" aria-expanded={expanded} aria-controls={`${id}-details`} aria-label={`Details for ${name}`} onClick={() => setExpanded(!expanded)}>
            Details <ChevronDown aria-hidden="true" className={expanded ? "rotate-180" : undefined} />
          </Button>
          <div id={`${id}-details`} hidden={!expanded} className="space-y-4 pt-2">
            <dl className="space-y-1 text-xs text-muted-foreground">
              <div><dt className="inline">Auth ID: </dt><dd className="inline wrap-anywhere"><code>{account.id}</code></dd></div>
              {hasTime(account.last_checked) && <div><dt className="inline">Last checked: </dt><dd className="inline">{time(account.last_checked)}</dd></div>}
              {hasTime(account.excluded_at) && <div><dt className="inline">Excluded at: </dt><dd className="inline">{time(account.excluded_at)}</dd></div>}
            </dl>
            {account.error && <p className="text-xs text-destructive wrap-anywhere">{account.error}</p>}
            {!!account.windows?.length && <div className="space-y-2">
              <p className="text-sm font-semibold">Latest measurements</p>
              <ul className="space-y-3">{account.windows.map((window) => <li key={window.id}><WindowDetails window={window} /></li>)}</ul>
            </div>}
            {!!account.trigger_windows?.length && <div className="space-y-2">
              <p className="text-sm font-semibold">Measurements that triggered exclusion</p>
              <ul className="space-y-3">{account.trigger_windows.map((window) => <li key={window.id}><WindowDetails window={window} /></li>)}</ul>
            </div>}
          </div>
        </div>
      </CardContent>
    </Card>
  )
}

export function Overview({ status, visible }: { status: Status; visible: boolean }) {
  const [query, setQuery] = useState("")
  const [provider, setProvider] = useState<string | null>(null)
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    if (!visible) return
    const update = () => { if (!document.hidden) setNow(Date.now()) }
    update()
    const timer = window.setInterval(update, 30_000)
    document.addEventListener("visibilitychange", update)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener("visibilitychange", update)
    }
  }, [visible])
  const accounts = status.accounts ?? []
  const providers = accountProviders(accounts)
  const filters: [string | null, number][] = [[null, accounts.length], ...providers]
  const selected = providers.some(([id]) => id === provider) ? provider : null
  // Once the filter falls back to All, don't reactivate it when the provider returns.
  if (provider !== selected) setProvider(selected)
  const search = query.trim().toLowerCase()
  const shown = accounts.filter((a) => (!selected || a.provider.toLowerCase() === selected) &&
    [a.name, a.id, a.provider, providerLabel(a.provider)].some((value) => value.toLowerCase().includes(search)))
  const { excluded, releasing, lookupFailed, noReading, worker } = overviewSummary(status)
  const next = releasing[0]
  return (
    <div className="space-y-5">
      <dl className="flex flex-wrap gap-x-7 gap-y-2 rounded-xl border bg-card px-4 py-3 text-sm sm:px-5">
        <div className="flex flex-wrap items-center gap-x-2">
          <dt className="flex items-center gap-1.5 text-muted-foreground"><ShieldAlert className="size-4" aria-hidden="true" /> Excluded</dt>
          <dd className="font-semibold tabular-nums">{excluded} of {accounts.length}</dd>
        </div>
        <div className="flex flex-wrap items-center gap-x-2">
          <dt className="flex items-center gap-1.5 text-muted-foreground"><CalendarClock className="size-4" aria-hidden="true" /> Next scheduled release</dt>
          <dd className="font-semibold">{next ? <Deadline value={next.account.release_at} now={now} /> : "None"}</dd>
        </div>
        {(lookupFailed > 0 || noReading > 0) && <div className="flex flex-wrap items-center gap-x-2">
          <dt className="flex items-center gap-1.5 text-muted-foreground"><CircleAlert className="size-4" aria-hidden="true" /> Check issues</dt>
          <dd>{lookupFailed} failed · {noReading} without a reading</dd>
        </div>}
      </dl>
      {status.error && <Notice title="Worker notice" error><p>{status.error}</p></Notice>}
      <section className="space-y-4" aria-labelledby="accounts-heading">
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div>
            <h2 id="accounts-heading" className="text-xl font-semibold tracking-tight">Accounts</h2>
            <p className="text-sm text-muted-foreground">{accounts.length} {accounts.length === 1 ? "account" : "accounts"} · All times in KST</p>
          </div>
          {accounts.length > 0 && <div className="relative w-full sm:w-56">
            <Search className="pointer-events-none absolute top-2.5 left-2.5 size-4 text-muted-foreground" aria-hidden="true" />
            <Input className="pl-8" type="search" aria-label="Filter accounts" placeholder="Filter accounts…" value={query} onChange={(event) => setQuery(event.target.value)} />
          </div>}
        </div>
        {(providers.length > 1 || selected !== null) && <div role="group" aria-label="Filter by provider" className="flex flex-wrap gap-1.5 border-b pb-3">
          {filters.map(([id, count]) => <Button key={id === null ? "all" : `provider:${id}`} type="button" size="sm" className="h-auto min-h-8 max-w-full py-1 text-left whitespace-normal" variant={id === selected ? "secondary" : "ghost"} aria-pressed={id === selected} onClick={() => setProvider(id)}>
            <span className="min-w-0 wrap-anywhere">{id === null ? "All providers" : providerLabel(id)}</span><span className="shrink-0 text-xs text-muted-foreground tabular-nums">{count}</span>
          </Button>)}
        </div>}
        {shown.length ? <div className="grid items-start gap-3 md:grid-cols-2 xl:grid-cols-3">
          {shown.map((account) => <AccountCard key={candidateKey(account)} account={account} now={now} />)}
        </div> : <div className="grid justify-items-center gap-2 rounded-xl border bg-card px-4 py-10 text-center text-sm text-muted-foreground"><ListFilter className="size-5" aria-hidden="true" />{accounts.length ? "No accounts match this filter." : "No account information yet."}</div>}
      </section>
      <p className="text-xs leading-relaxed text-muted-foreground">Quota worker: <strong>{worker}</strong>{hasTime(status.last_poll) && ` · Last poll started: ${time(status.last_poll)} KST`}. Status updates automatically while this view is open.</p>
    </div>
  )
}
