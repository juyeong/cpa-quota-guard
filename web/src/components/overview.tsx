import { Activity, CalendarClock, ChevronDown, CircleAlert, ListFilter, Search, ShieldAlert } from "lucide-react"
import { useId, useState } from "react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { AccountBadge, Notice, WindowDetails } from "@/components/detail"
import type { AccountStatus, Status } from "@/lib/api"
import { hasTime, percent, quotaWindowLabel, time } from "@/lib/format"
import { candidateKey, exclusionReasons, overviewSummary, retainedReadingsLabel } from "@/lib/overview"

function AccountDetails({ account }: { account: AccountStatus }) {
  return (
    <div className="grid gap-4 whitespace-normal sm:grid-cols-3">
      <div className="space-y-1 text-xs text-muted-foreground">
        <p className="wrap-anywhere">Auth ID: <code>{account.id}</code></p>
        {hasTime(account.last_checked) && <p>Last checked: {time(account.last_checked)}</p>}
        {hasTime(account.retry_at) && <p>Quota checks paused until: {time(account.retry_at)}</p>}
        {hasTime(account.excluded_at) && <p>Excluded: {time(account.excluded_at)}</p>}
        {account.error && <p className="text-destructive wrap-anywhere">{account.error}</p>}
      </div>
      {!!account.windows?.length && <div className="space-y-2">
        <p className="font-medium">Latest measurements</p>
        <ul className="space-y-3">{account.windows.map((window) => <li key={window.id}><WindowDetails window={window} /></li>)}</ul>
      </div>}
      {!!account.trigger_windows?.length && <div className="space-y-2">
        <p className="font-medium">Measurements that triggered exclusion</p>
        <ul className="space-y-3">{account.trigger_windows.map((window) => <li key={window.id}><WindowDetails window={window} /></li>)}</ul>
      </div>}
    </div>
  )
}

function AccountRow({ account }: { account: AccountStatus }) {
  const [expanded, setExpanded] = useState(false)
  const detailsId = useId()
  const name = account.name || account.id
  const causes = exclusionReasons(account)
  const release = time(account.release_at)
  const retainedLabel = retainedReadingsLabel(account.quota_check_issue)
  return (
    <>
      <TableRow className="[&>td]:px-4 [&>td]:py-3 [&>td]:align-top">
        <TableCell className="min-w-36 whitespace-normal">
          <p className="font-medium wrap-anywhere">{name}</p>
          <p className="text-xs text-muted-foreground wrap-anywhere">{account.provider}</p>
        </TableCell>
        <TableCell className="min-w-32 whitespace-normal">
          <AccountBadge account={account} />
          {!!causes.length && <ul className="mt-1 space-y-0.5 text-xs text-muted-foreground">
            {causes.map(({ id, label, window }) => <li key={id} className="wrap-anywhere">
              {label}{window ? `: ${percent(window.remaining_percent)} left at exclusion` : " triggered exclusion"}
              {typeof window?.threshold_percent === "number" && ` (threshold: ${percent(window.threshold_percent)})`}
            </li>)}
          </ul>}
        </TableCell>
        <TableCell className="min-w-40 whitespace-normal">
          {account.windows?.length ? <>
            {retainedLabel && <p className="mb-1 text-xs font-medium text-muted-foreground">{retainedLabel}</p>}
            <ul className="space-y-0.5">{account.windows.map((window) => <li key={window.id} className="wrap-anywhere">
              {quotaWindowLabel(window.id)}: <strong className="tabular-nums">{percent(window.remaining_percent)}</strong> left
              {typeof window.threshold_percent === "number" && <span className="text-xs text-muted-foreground"> · threshold {percent(window.threshold_percent)}</span>}
            </li>)}</ul>
          </> : <span className="text-muted-foreground">No measurements</span>}
        </TableCell>
        <TableCell className="whitespace-normal tabular-nums">{release}</TableCell>
        <TableCell>
          <Button type="button" variant="ghost" size="sm" aria-expanded={expanded} aria-controls={detailsId} aria-label={`Details for ${name}`} onClick={() => setExpanded(!expanded)}>
            Details <ChevronDown aria-hidden="true" className={expanded ? "rotate-180" : undefined} />
          </Button>
        </TableCell>
      </TableRow>
      <TableRow id={detailsId} hidden={!expanded} className="bg-muted/30 hover:bg-muted/30">
        <TableCell colSpan={5} className="px-4 py-3">{expanded && <AccountDetails account={account} />}</TableCell>
      </TableRow>
    </>
  )
}

export function Overview({ status }: { status: Status }) {
  const [query, setQuery] = useState("")
  const accounts = status.accounts ?? []
  const shown = accounts.filter((account) => [account.name, account.id, account.provider].some((value) => value.toLowerCase().includes(query.trim().toLowerCase())))
  const { excluded, releasing, lookupFailed, noReading, worker } = overviewSummary(status)
  const next = releasing[0]
  const stats = [
    { label: "Excluded by Quota Guard", value: `${excluded} ${excluded === 1 ? "account" : "accounts"}`, icon: ShieldAlert },
    { label: "Next scheduled release", value: next ? `${time(next.account.release_at)} KST` : "No scheduled release", note: next && <>{next.account.name || next.account.id}{next.account.disabled && " (disabled in CPA)"}{releasing.length > 1 && ` + ${releasing.length - 1} more`}</>, icon: CalendarClock },
    { label: "Quota check issues", value: <>Lookup failures: {lookupFailed}</>, note: <>No quota reading: <strong className="font-medium text-foreground">{noReading}</strong></>, icon: CircleAlert },
    { label: "Quota worker", value: worker, note: hasTime(status.last_poll) ? `Last poll started: ${time(status.last_poll)} KST` : "No poll started yet", icon: Activity },
  ]
  return (
    <div className="space-y-4">
      <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {stats.map(({ label, value, note, icon: Icon }) => (
          <Card key={label} className="gap-2 py-4">
            <CardHeader className="px-4">
              <dt className="flex items-center gap-2 text-xs font-medium text-muted-foreground"><Icon className="size-4 shrink-0 text-primary" aria-hidden="true" />{label}</dt>
            </CardHeader>
            <CardContent className="grid gap-0.5 px-4">
              <dd className="text-lg leading-snug font-semibold tracking-tight tabular-nums">{value}</dd>
              {note && <dd className="text-xs text-muted-foreground wrap-anywhere">{note}</dd>}
            </CardContent>
          </Card>
        ))}
      </dl>
      {status.error && <Notice title="Worker notice" error><p>{status.error}</p></Notice>}
      <Card className="gap-0 overflow-hidden py-0">
        <CardHeader className="flex flex-wrap items-center justify-between gap-3 px-4 py-4">
          <div className="space-y-1.5">
            <CardTitle><h2>Accounts</h2></CardTitle>
            <CardDescription>Latest quota readings and active exclusions. All times are in KST.</CardDescription>
          </div>
          {accounts.length > 0 && <div className="relative w-full sm:w-56">
            <Search className="pointer-events-none absolute top-2.5 left-2.5 size-4 text-muted-foreground" aria-hidden="true" />
            <Input className="pl-8" type="search" aria-label="Filter accounts" placeholder="Filter accounts…" value={query} onChange={(event) => setQuery(event.target.value)} />
          </div>}
        </CardHeader>
        {shown.length ? (
          <Table className="border-t" aria-label="Account quota and scheduled releases" containerLabel="Account quota table">
            <TableHeader className="bg-muted/60 [&_th]:px-4">
              <TableRow><TableHead scope="col">Account</TableHead><TableHead scope="col">Status</TableHead><TableHead scope="col">Latest quota</TableHead><TableHead scope="col">Scheduled release</TableHead><TableHead scope="col"><span className="sr-only">Details</span></TableHead></TableRow>
            </TableHeader>
            <TableBody>{shown.map((account) => <AccountRow key={candidateKey(account)} account={account} />)}</TableBody>
          </Table>
        ) : <div className="grid justify-items-center gap-2 border-t px-4 py-10 text-center text-sm text-muted-foreground"><ListFilter className="size-5" aria-hidden="true" />{accounts.length ? "No accounts match this filter." : "No account information yet."}</div>}
      </Card>
      <p className="text-xs leading-relaxed text-muted-foreground">To edit the default threshold or worker settings, go to <strong>Plugins → Installed → Quota Guard</strong> in CPA Management Center.</p>
    </div>
  )
}
