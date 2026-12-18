import { ArrowRight, GitCompareArrows, RotateCcw, ShieldCheck } from "lucide-react"
import { useEffect, useId, useMemo, useRef, useState } from "react"
import { Notice } from "@/components/detail"
import { SearchPicker } from "@/components/search-picker"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { percent, quotaWindowLabel, releaseLeadLabel } from "@/lib/format"
import { editGroupKey, editGroups, hasUnavailableEdits, parseReleaseMinutes, releaseDefaultPlaceholder, resolvePolicy, ruleChanges, sameRuleValues, scopeKey, scopeOptions, thresholdSource, upsertRule, validThreshold, windowReleaseDefault, type Draft, type Option } from "@/lib/policy"
import type { Rule } from "@/lib/api"

function PolicyValues({ percent: value, source, releaseMinutes, defaultMinutes, explicit }: ReturnType<typeof resolvePolicy> & { defaultMinutes?: number; explicit?: boolean }) {
  const origin = source === "global" ? thresholdSource(source) : `${explicit ? "Override" : "Inherited"} · ${thresholdSource(source)}`
  const minutes = releaseMinutes ?? defaultMinutes
  return <div className="grid gap-1 text-xs">
    <p>Threshold: <strong className="tabular-nums">{percent(value)}</strong> <span className="text-muted-foreground">({origin})</span></p>
    <p>Release: <strong className="tabular-nums">{minutes === undefined ? "Not reported" : releaseLeadLabel(minutes)}</strong> <span className="text-muted-foreground">({releaseMinutes === undefined ? "Window default" : origin})</span></p>
  </div>
}

function RuleInput({ option, draft, disabled, jump, onChange }: {
  option: Option
  draft: Draft
  disabled: boolean
  jump?: { key: string }
  onChange: (rules: Rule[]) => void
}) {
  const id = useId()
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => { if (jump) heading.current?.focus() }, [jump])
  const { policy, rules } = draft
  const key = scopeKey(option.scope)
  const direct = rules.find((rule) => scopeKey(rule) === key)
  const saved = policy.rules.find((rule) => scopeKey(rule) === key)
  const effective = resolvePolicy(rules, option.scope, policy.threshold_percent)
  const inherited = resolvePolicy(rules, option.scope, policy.threshold_percent, true)
  const defaultMinutes = windowReleaseDefault(policy.window_release_defaults, option.scope)
  // Keep an un-staged edit across a manual refresh of status/targets.
  const [text, setText] = useState<string>()
  const [releaseText, setReleaseText] = useState<string>()
  const value = text ?? String(effective.percent)
  const releaseValue = releaseText ?? String(direct?.release_before_reset_minutes ?? "")
  const valid = validThreshold(value, policy)
  const releaseMinutes = parseReleaseMinutes(releaseValue, policy)
  const nextRule: Rule | undefined = valid && releaseMinutes !== null ? {
    ...option.scope,
    threshold_percent: Number(value),
    ...(releaseMinutes !== undefined && { release_before_reset_minutes: releaseMinutes }),
  } : undefined
  const clearInputs = () => {
    setText(undefined)
    setReleaseText(undefined)
  }
  const reset = () => {
    clearInputs()
    onChange(rules.filter((rule) => scopeKey(rule) !== key))
  }
  return (
    <section aria-labelledby={`${id}-title`} className="grid gap-3 rounded-lg border p-3 sm:p-4">
      <div className="flex flex-wrap items-center gap-2">
        <h3 ref={heading} tabIndex={-1} id={`${id}-title`} className="text-sm font-semibold wrap-anywhere">{quotaWindowLabel(option.scope.window_id)}</h3>
        <Badge variant="outline">{direct ? "Override" : effective.source === "global" ? "Default" : "Inherited"}</Badge>
      </div>
      <div className="grid gap-x-4 gap-y-3 rounded-md bg-muted/45 p-3 sm:grid-cols-2">
        <div><p className="mb-1 text-xs font-medium text-muted-foreground">Current draft</p><PolicyValues {...effective} defaultMinutes={defaultMinutes} explicit={!!direct} /></div>
        {direct && <div><p className="mb-1 text-xs font-medium text-muted-foreground">Without this override</p><PolicyValues {...inherited} defaultMinutes={defaultMinutes} /></div>}
      </div>
      {option.discoverable ? (
        <form className="grid gap-3" onSubmit={(event) => {
          event.preventDefault()
          if (!nextRule || sameRuleValues(direct, nextRule) || disabled) return
          onChange(upsertRule(rules, nextRule))
          clearInputs()
        }}>
          <div className="grid gap-1.5">
            <Label htmlFor={id}>Override threshold (%)</Label>
            <Input id={id} className="w-24" type="text" inputMode="numeric" aria-describedby={`${id}-bounds`} aria-invalid={!valid || undefined} value={value} disabled={disabled} onChange={(event) => setText(event.target.value)} />
            <p id={`${id}-bounds`} className={valid ? "text-xs text-muted-foreground" : "text-xs text-destructive"}>Enter a whole number from {policy.min_threshold_percent} to {policy.max_threshold_percent}.</p>
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor={`${id}-release`}>Release before reset (minutes)</Label>
            <Input id={`${id}-release`} className="w-40" type="text" inputMode="numeric" placeholder={releaseDefaultPlaceholder(defaultMinutes)} aria-describedby={`${id}-release-help`} aria-invalid={releaseMinutes === null || undefined} value={releaseValue} disabled={disabled} onChange={(event) => setReleaseText(event.target.value)} />
            <p id={`${id}-release-help`} className={releaseMinutes === null ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>Leave blank to use the window default. Enter a whole number from {policy.min_release_before_reset_minutes} to {policy.max_release_before_reset_minutes}. Enter 0 to disable early release.</p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button type="submit" variant="secondary" disabled={!nextRule || sameRuleValues(direct, nextRule) || disabled}>Set override</Button>
            {direct && <Button type="button" variant="ghost" disabled={disabled} onClick={reset}><RotateCcw aria-hidden="true" /> Remove override</Button>}
          </div>
          <p className="text-xs text-muted-foreground">Set override adds both values to the draft. Review and save the draft to apply your changes.</p>
        </form>
      ) : (
        <div className="grid gap-2 text-sm">
          <p className="text-muted-foreground">This window is unavailable for the selected provider or account. {saved ? "You can keep or remove the saved override, but you can’t edit it." : direct ? "Remove this override before saving." : "You can’t set an override."}</p>
          <div className="flex flex-wrap gap-2">
            {direct && <Button type="button" variant="outline" disabled={disabled} onClick={reset}><RotateCcw aria-hidden="true" /> Remove override</Button>}
            {saved && !sameRuleValues(saved, direct) && <Button type="button" variant="outline" disabled={disabled} onClick={() => { clearInputs(); onChange(upsertRule(rules, saved)) }}>Keep saved override</Button>}
          </div>
        </div>
      )}
    </section>
  )
}

export function PolicyEditor({ draft, busy, policyUnavailable, onChange, onSave, onReload, onCancel }: {
  draft: Draft
  busy: string
  policyUnavailable: boolean
  onChange: (rules: Rule[]) => void
  onSave: () => Promise<boolean>
  onReload: () => Promise<boolean>
  onCancel: () => void
}) {
  const { policy, rules, targets, conflict } = draft
  const [scope, setScope] = useState("")
  const [jump, setJump] = useState<{ key: string }>()
  const [review, setReview] = useState(false)
  const [reload, setReload] = useState(false)
  const options = useMemo(() => scopeOptions(targets, policy.rules, rules), [targets, policy.rules, rules])
  const groups = useMemo(() => editGroups(options), [options])
  const choices = [...groups].map(([value, group]) => ({ value, label: group.label, hint: `${group.hint}${group.discoverable ? "" : " · No available windows"}`, keywords: group.keywords }))
  const selectedKey = groups.has(scope) ? scope : [...groups].find(([, group]) => group.discoverable)?.[0] ?? choices[0]?.value ?? ""
  const selected = groups.get(selectedKey)
  const changes = ruleChanges(policy.rules, rules)
  const unavailableEdits = hasUnavailableEdits(policy, targets, rules)
  const releaseDefault = (option: Option) => windowReleaseDefault(policy.window_release_defaults, option.scope)
  return (
    <div className="space-y-4">
      {conflict && <Notice title="Saved policy has changed" error>
        <p>Your draft hasn’t been saved. Reload the saved policy to continue.</p>
        <Dialog open={reload} onOpenChange={(open) => { setReload(open); if (!open && busy) onCancel() }}>
          <DialogTrigger asChild><Button type="button" variant="outline" size="sm" className="mt-2" disabled={!!busy}>Reload saved policy…</Button></DialogTrigger>
          <DialogContent>
            <DialogHeader><DialogTitle>Discard draft and reload?</DialogTitle><DialogDescription>Reloading discards your unsaved changes. It does not change the saved policy or active exclusions.</DialogDescription></DialogHeader>
            <DialogFooter>
              {busy && <Button type="button" variant="outline" onClick={() => { onCancel(); setReload(false) }}>Cancel request</Button>}
              <DialogClose asChild><Button type="button" variant="outline" disabled={!!busy}>Keep draft</Button></DialogClose>
              <Button type="button" disabled={!!busy} onClick={async () => { if (await onReload()) setReload(false) }}>{busy === "reload" ? "Reloading…" : "Discard and reload"}</Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      </Notice>}
      <Card className="gap-4">
        <CardHeader>
          <CardTitle><h2>Quota policy</h2></CardTitle>
          <CardDescription>Quota Guard excludes an account only if its remaining quota is below the threshold and the window’s exclusion cutoff is still in the future. Saving does not change active exclusions. A fresh quota check can release an account early if its quota has recovered.</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-3">
          <p className="text-sm"><strong>Default threshold: {percent(policy.threshold_percent)}</strong> <span className="text-muted-foreground">· Set in CPA settings</span></p>
          <p className="text-sm"><strong>Early-release defaults (minutes):</strong> 5-hour: {policy.release_defaults.five_hour} · Weekly: {policy.release_defaults.weekly} · Other windows: {policy.release_defaults.other}</p>
          <p className="text-xs text-muted-foreground">The highest-priority matching override sets both values. If its release field is blank, Quota Guard uses the window default, not a lower-priority override.</p>
          <p className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground"><span>Highest priority first:</span> Account + window <ArrowRight className="size-3" aria-hidden="true" /> Provider + window <ArrowRight className="size-3" aria-hidden="true" /> Plugin defaults</p>
        </CardContent>
      </Card>
      <div className="grid gap-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <Card className="gap-4">
          <CardHeader><CardTitle><h2>Edit window overrides</h2></CardTitle><CardDescription>Select a provider or account to see its available quota windows. Each override applies to one window.</CardDescription></CardHeader>
          <CardContent className="grid gap-4">
            {selected ? <>
              <SearchPicker label="Select a provider or account" searchLabel="Search providers and accounts" value={selectedKey} options={choices} onSelect={(key) => { setScope(key); setJump(undefined) }} disabled={!!busy} />
              <div className="grid gap-3">
                {selected.rows.map((option) => {
                  const key = scopeKey(option.scope)
                  return <RuleInput key={key} option={option} draft={draft} jump={jump?.key === key ? jump : undefined} onChange={onChange} disabled={!!busy} />
                })}
              </div>
            </> : <p className="text-sm text-muted-foreground">No quota windows are available for overrides yet.</p>}
          </CardContent>
        </Card>
        <Card className="gap-4">
          <CardHeader><CardTitle><h2>Draft overrides</h2></CardTitle><CardDescription>{rules.length} {rules.length === 1 ? "override" : "overrides"}. Select an override to view or remove it.</CardDescription></CardHeader>
          <CardContent>
            {rules.length ? <ul className="max-h-70 divide-y overflow-y-auto rounded-md border">{rules.map((rule) => {
              const key = scopeKey(rule)
              const option = options.get(key)!
              const minutes = rule.release_before_reset_minutes ?? releaseDefault(option)
              return <li key={key}><Button type="button" variant="ghost" className="h-auto w-full justify-between gap-3 rounded-none px-3 py-2 text-left whitespace-normal" onClick={() => { setScope(editGroupKey(rule)); setJump({ key }) }} disabled={!!busy}>
                <span className="min-w-0 wrap-anywhere">{option.label}<span className="block text-xs font-normal text-muted-foreground">{option.hint}{!option.discoverable && " · Window unavailable"}</span></span>
                <span className="text-right tabular-nums">{percent(rule.threshold_percent)}<span className="block text-xs font-normal text-muted-foreground">{minutes === undefined ? "Window default" : releaseLeadLabel(minutes)}{rule.release_before_reset_minutes === undefined && minutes !== undefined && " (window default)"}</span></span>
              </Button></li>
            })}</ul> : <p className="rounded-md border border-dashed p-3 text-sm text-muted-foreground">No window overrides. Thresholds and release lead times use plugin defaults.</p>}
          </CardContent>
        </Card>
      </div>
      {unavailableEdits && <Notice title="Some edited windows are no longer available" error><p>Keep the saved overrides or remove the affected overrides before saving.</p></Notice>}
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-card p-3">
        <div className="flex items-center gap-2 text-sm"><GitCompareArrows className="size-4 text-primary" aria-hidden="true" /><span>{changes.length ? `${changes.length} unsaved ${changes.length === 1 ? "change" : "changes"}` : "No unsaved changes"}</span></div>
        <Dialog open={review && !conflict} onOpenChange={(open) => { setReview(open); if (!open && busy) onCancel() }}>
          <DialogTrigger asChild><Button type="button" disabled={!changes.length || !!busy || policyUnavailable || conflict || unavailableEdits}>Review changes</Button></DialogTrigger>
          <DialogContent>
            <DialogHeader><DialogTitle>Review policy changes</DialogTitle><DialogDescription>Compare the saved and draft settings for each edited window.</DialogDescription></DialogHeader>
            <ul className="max-h-[45dvh] space-y-2 overflow-y-auto rounded-md border p-3 text-sm">
              {changes.map(({ key, from, to }) => {
                const option = options.get(key)!
                const before = resolvePolicy(policy.rules, option.scope, policy.threshold_percent)
                const after = resolvePolicy(rules, option.scope, policy.threshold_percent)
                return <li key={key} className="space-y-2 border-b pb-2 last:border-0 last:pb-0">
                  <div className="flex flex-wrap items-center gap-2"><strong className="wrap-anywhere">{option.label}</strong><Badge variant="outline">{!from ? "Add" : !to ? "Remove" : "Edit"}</Badge></div>
                  <div className="grid gap-2 sm:grid-cols-2">
                    <div><p className="mb-1 text-xs font-medium text-muted-foreground">Before</p><PolicyValues {...before} defaultMinutes={releaseDefault(option)} explicit={!!from} /></div>
                    <div><p className="mb-1 text-xs font-medium text-muted-foreground">After</p><PolicyValues {...after} defaultMinutes={releaseDefault(option)} explicit={!!to} /></div>
                  </div>
                </li>
              })}
            </ul>
            <p className="flex items-center gap-1.5 text-xs text-muted-foreground"><ShieldCheck className="size-4 shrink-0 text-primary" aria-hidden="true" /> Saving does not change scheduled releases for active exclusions.</p>
            <DialogFooter>
              {busy && <Button type="button" variant="outline" onClick={() => { onCancel(); setReview(false) }}>Cancel request</Button>}
              <DialogClose asChild><Button type="button" variant="outline" disabled={!!busy}>Back to editing</Button></DialogClose>
              <Button type="button" disabled={!!busy || unavailableEdits || !changes.length} onClick={async () => { await onSave(); setReview(false) }}>{busy === "save" ? "Saving…" : "Save policy"}</Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      </div>
    </div>
  )
}
