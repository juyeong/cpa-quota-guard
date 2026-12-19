import { FlaskConical, ShieldAlert } from "lucide-react"
import { useState } from "react"
import { AccountBadge, Notice, WindowDeadlines } from "@/components/detail"
import { SearchPicker } from "@/components/search-picker"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import type { AccountStatus, Evaluation, Status, Target } from "@/lib/api"
import { decisionLabel, hasTime, measurementSource, percent, quotaWindowLabel, time } from "@/lib/format"
import { latestExclusion, sameTargetAccount } from "@/lib/overview"
import { accountKey, hasUnavailableEdits, ruleChanges, thresholdSource, type Draft } from "@/lib/policy"

function CurrentExclusion({ account }: { account?: AccountStatus }) {
  return (
    <Card className="gap-3 py-4">
      <CardHeader>
        <CardTitle><h3 className="flex items-center gap-2"><ShieldAlert className="size-4 text-primary" aria-hidden="true" /> Latest reported status</h3></CardTitle>
        <CardDescription>Exclusion status from the latest loaded account data. The draft does not affect this status.</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-2 text-sm">
        {account ? <>
          <AccountBadge account={account} />
          <p>{hasTime(account.release_at) ? <>Scheduled release: <strong>{time(account.release_at)}</strong></> : "No active Quota Guard exclusion reported."}</p>
          {hasTime(account.excluded_at) && <p className="text-muted-foreground">Excluded {time(account.excluded_at)}</p>}
          {!!account.reasons?.length && <p className="text-muted-foreground wrap-anywhere">Triggered by: {account.reasons.map(quotaWindowLabel).join(", ")}</p>}
          {account.error && <p className="text-destructive wrap-anywhere">{account.error}</p>}
        </> : <p className="text-muted-foreground">No account status available.</p>}
      </CardContent>
    </Card>
  )
}

export function Diagnostics({ draft, status, previewAccount, evaluation, busy, onEvaluate, clearEvaluation }: {
  draft: Draft
  status: Status
  previewAccount: AccountStatus | null
  evaluation: Evaluation | null
  busy: string
  onEvaluate: (target: Target) => void
  clearEvaluation: () => void
}) {
  const [selection, setSelection] = useState("")
  const { policy, targets, rules } = draft
  const chosen = targets.find((target) => accountKey(target) === selection)
  const choices = targets.map((target) => ({ value: accountKey(target), label: target.name || target.account_id, hint: `${target.provider} · ${target.account_id}` }))
  const matches = (account: AccountStatus) => !!chosen && sameTargetAccount(account, chosen)
  const result = chosen && evaluation && matches(evaluation.account) ? evaluation : null
  const current = previewAccount && matches(previewAccount) ? previewAccount :
    (chosen && latestExclusion(status.accounts, { provider: chosen.provider, id: chosen.account_id })) ?? (chosen && status.accounts?.find(matches))
  const changes = ruleChanges(policy.rules, rules).length
  const unavailableEdits = hasUnavailableEdits(policy, targets, rules)
  return (
    <div className="space-y-4">
      <Card className="gap-4">
        <CardHeader><CardTitle><h2>Preview policy</h2></CardTitle><CardDescription>Preview the draft using cached quota measurements. The preview does not query providers, save changes, or change routing.</CardDescription></CardHeader>
        <CardContent className="space-y-3">
          {choices.length ? <div className="grid items-start gap-2 sm:grid-cols-[minmax(0,25rem)_auto] sm:justify-start">
            <SearchPicker label="Select an account" searchLabel="Search accounts" options={choices} value={selection} disabled={!!busy} onSelect={(value) => { setSelection(value); clearEvaluation() }} />
            <Button type="button" disabled={!chosen || !!busy || unavailableEdits} onClick={() => { if (chosen) onEvaluate(chosen) }}><FlaskConical aria-hidden="true" /> {busy === "evaluate" ? "Loading preview…" : "Preview draft"}</Button>
          </div> : <p className="text-sm text-muted-foreground">No accounts are available to preview yet.</p>}
          <p className="text-xs text-muted-foreground">{changes ? `The preview includes ${changes} unsaved ${changes === 1 ? "change" : "changes"}.` : "No unsaved changes in the draft."} All times are in KST.</p>
        </CardContent>
      </Card>
      {unavailableEdits && <Notice title="Some edited windows are no longer available" error><p>In Policy, keep the saved overrides or remove the affected overrides before previewing.</p></Notice>}
      {chosen && <div className="grid gap-4 sm:grid-cols-2">
        <CurrentExclusion account={current} />
        <Card className="gap-3 py-4">
          <CardHeader>
            <CardTitle><h3 className="flex items-center gap-2"><FlaskConical className="size-4 text-primary" aria-hidden="true" /> Preview result</h3></CardTitle>
            <CardDescription>Uses the readings available when you ran the preview, not the latest status. It does not select a CPA account.</CardDescription>
          </CardHeader>
          <CardContent className="text-sm">
            {!result ? <p className="text-muted-foreground">Select Preview draft to see the result.</p> : hasTime(result.would_exclude_until) ?
              <p>Would exclude until <strong>{time(result.would_exclude_until)}</strong>.</p> :
              <p>{result.windows?.length ? "The draft would not schedule an exclusion based on these measurements." : "No cached measurements to preview."}</p>}
          </CardContent>
        </Card>
      </div>}
      {!!result?.windows?.length && <Card className="gap-0 overflow-hidden py-0">
        <CardHeader className="py-4"><CardTitle><h3>Window decisions</h3></CardTitle><CardDescription>Decisions, thresholds, and exclusion cutoffs for each cached measurement.</CardDescription></CardHeader>
        <Table className="border-t" aria-label="Preview decisions by quota window" containerLabel="Window decisions table">
          <TableHeader className="bg-muted/60 [&_th]:px-4"><TableRow>{["Window", "Quota left", "Draft threshold", "Decision", "Measurement and timing"].map((label) => <TableHead scope="col" key={label}>{label}</TableHead>)}</TableRow></TableHeader>
          <TableBody>{result.windows.map((window) => <TableRow key={window.id} className="[&>td]:px-4 [&>td]:py-3">
            <TableCell className="max-w-48 font-medium wrap-anywhere whitespace-normal">{quotaWindowLabel(window.id)}</TableCell>
            <TableCell className="tabular-nums">{percent(window.remaining_percent)}</TableCell>
            <TableCell><strong className="tabular-nums">{percent(window.threshold_percent)}</strong><div className="text-xs text-muted-foreground">{thresholdSource(window.threshold_source)}</div></TableCell>
            <TableCell><Badge variant={window.decision === "below_threshold" ? "default" : "outline"}>{decisionLabel(window.decision)}</Badge></TableCell>
            <TableCell className="text-xs text-muted-foreground"><p>Measured at: {time(window.observed_at)}{window.source && ` · ${measurementSource(window.source)}`}</p><WindowDeadlines window={window} /></TableCell>
          </TableRow>)}</TableBody>
        </Table>
      </Card>}
    </div>
  )
}
