import { Activity, FlaskConical, KeyRound, Lock, RefreshCw, ShieldCheck, SlidersHorizontal } from "lucide-react"
import { useCallback, useEffect, useRef, useState, type FormEvent } from "react"
import { flushSync } from "react-dom"
import { Diagnostics } from "@/components/diagnostics"
import { Notice } from "@/components/detail"
import { Overview } from "@/components/overview"
import { PolicyEditor } from "@/components/policy-editor"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import * as api from "@/lib/api"
import { hasUnavailableEdits, newDraft, refreshDraft, ruleChanges, type Draft } from "@/lib/policy"
import { readWithTimeout } from "@/lib/read-timeout"
import { browserRememberedLogin, rememberedLoginStorageKey } from "@/lib/remembered-login"

const denial = "CPA denied access. Check the Management Key and CPA management access settings."
const tabs = [
  { id: "overview", label: "Overview", icon: Activity },
  { id: "policy", label: "Policy", icon: SlidersHorizontal },
  { id: "diagnostics", label: "Diagnostics", icon: FlaskConical },
] as const

type Operation = "" | "unlock" | "refresh" | "save" | "reload" | "evaluate"
const overviewRefreshMS = 15_000

export function App() {
  const key = useRef("")
  const pending = useRef<AbortController | null>(null)
  const overviewRequest = useRef<AbortController | null>(null)
  const rememberedAttempt = useRef(false)
  const usingRemembered = useRef(false)
  const keyInput = useRef<HTMLInputElement>(null)
  const refreshButton = useRef<HTMLButtonElement>(null)
  const focusNext = useRef<"key" | "refresh">(null)
  const [status, setStatus] = useState<api.Status | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [evaluation, setEvaluation] = useState<api.Evaluation | null>(null)
  // A preview also reads the live account row. Keep that status only until the next full snapshot.
  const [previewAccount, setPreviewAccount] = useState<api.AccountStatus | null>(null)
  const [statusError, setStatusError] = useState<string | null>(null)
  const [page, setPage] = useState<string>("overview")
  const [operation, setOperation] = useState<Operation>("")
  const [error, setError] = useState("")
  const [policyError, setPolicyError] = useState("")
  const [message, setMessage] = useState<{ text: string; screenReaderOnly?: boolean }>()

  const lock = useCallback((text = "", shouldFocus = true) => {
    pending.current?.abort()
    pending.current = null
    overviewRequest.current?.abort()
    overviewRequest.current = null
    usingRemembered.current = false
    key.current = ""
    if (keyInput.current) keyInput.current.value = ""
    focusNext.current = shouldFocus ? "key" : null
    setStatus(null)
    setStatusError(null)
    setDraft(null)
    setEvaluation(null)
    setPreviewAccount(null)
    setPage("overview")
    setOperation("")
    setError(text)
    setPolicyError("")
    setMessage(undefined)
  }, [])

  useEffect(() => {
    const pagehide = () => flushSync(() => lock("", false))
    const storage = (event: StorageEvent) => {
      if (!usingRemembered.current || (event.key !== rememberedLoginStorageKey && event.key !== null)) return
      if (browserRememberedLogin() !== key.current) lock("Management Center login changed. Unlock Quota Guard to continue.")
    }
    window.addEventListener("pagehide", pagehide)
    window.addEventListener("storage", storage)
    return () => {
      window.removeEventListener("pagehide", pagehide)
      window.removeEventListener("storage", storage)
    }
  }, [lock])

  const unlocked = status !== null
  useEffect(() => {
    if (!unlocked || page !== "overview") return
    async function updateOverview() {
      if (document.hidden || pending.current || overviewRequest.current || !key.current) return
      const controller = new AbortController()
      overviewRequest.current = controller
      try {
        const next = await readWithTimeout(controller.signal, (signal) => api.status(key.current, signal))
        if (overviewRequest.current === controller) {
          setStatus(next)
          setPreviewAccount(null)
          setStatusError(null)
        }
      } catch (problem) {
        if (overviewRequest.current !== controller) return
        if (api.isDenied(problem)) lock(denial)
        else setStatusError((previous) => previous ?? "")
      } finally {
        if (overviewRequest.current === controller) overviewRequest.current = null
      }
    }
    const timer = window.setInterval(() => void updateOverview(), overviewRefreshMS)
    const onVisibility = () => { if (!document.hidden) void updateOverview() }
    document.addEventListener("visibilitychange", onVisibility)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener("visibilitychange", onVisibility)
      overviewRequest.current?.abort()
      overviewRequest.current = null
    }
  }, [unlocked, page, lock])

  useEffect(() => {
    if (operation || !focusNext.current) return
    const next = focusNext.current === "key" ? keyInput.current : refreshButton.current
    next?.focus()
    focusNext.current = null
  }, [status, operation, error])

  const start = useCallback((task: Operation) => {
    if (!key.current || pending.current) return null
    overviewRequest.current?.abort()
    overviewRequest.current = null
    const controller = new AbortController()
    pending.current = controller
    setError("")
    setMessage(undefined)
    setOperation(task)
    return controller
  }, [])

  const finish = useCallback((controller: AbortController) => {
    if (pending.current === controller) {
      pending.current = null
      setOperation("")
    }
  }, [])

  function cancelOperation() {
    const controller = pending.current
    if (!controller) return
    pending.current = null
    controller.abort()
    setOperation("")
    setMessage({ text: "Request canceled. Refresh status before retrying." })
  }

  const report = useCallback((controller: AbortController, problem: unknown, fallback: string, policyOnly = false) => {
    if (pending.current !== controller) return
    if (api.isDenied(problem)) lock(denial)
    else (policyOnly ? setPolicyError : setError)(api.errorMessage(problem, fallback))
  }, [lock])

  const refresh = useCallback(async (source: "manual" | "remembered" | "refresh" = "refresh") => {
    const unlocking = source !== "refresh"
    const controller = start(unlocking ? "unlock" : "refresh")
    if (!controller) return
    try {
      try {
        const next = await readWithTimeout(controller.signal, (signal) => api.status(key.current, signal))
        if (pending.current !== controller) return
        setStatus(next)
        setPreviewAccount(null)
        setStatusError(null)
        setEvaluation(null)
        if (unlocking) focusNext.current = "refresh"
        setMessage(unlocking ? { text: "Status loaded.", screenReaderOnly: true } : { text: "Status refreshed." })
      } catch (problem) {
        if (pending.current !== controller) return
        if (unlocking) {
          lock(source === "remembered" ? "Could not use the remembered login. Enter your CPA Management Key." :
            api.isDenied(problem) ? denial : api.errorMessage(problem, "Could not load Quota Guard status."))
          return
        }
        if (api.isDenied(problem)) lock(denial)
        else setStatusError(api.errorMessage(problem, ""))
      }
      if (pending.current !== controller) return
      try {
        const next = await readWithTimeout(controller.signal, (signal) => api.policy(key.current, signal))
        if (pending.current !== controller) return
        setDraft((previous) => refreshDraft(previous, next))
        setPolicyError("")
      } catch (problem) {
        report(controller, problem, "Could not load Quota Guard policy.", true)
      }
    } finally {
      finish(controller)
    }
  }, [start, lock, report, finish])

  useEffect(() => {
    if (rememberedAttempt.current) return
    rememberedAttempt.current = true
    const saved = browserRememberedLogin()
    if (!saved) return
    key.current = saved
    usingRemembered.current = true
    void refresh("remembered")
  }, [refresh])

  function unlock(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const input = keyInput.current
    if (!input || pending.current) return
    key.current = input.value.trim()
    input.value = ""
    if (key.current) void refresh("manual")
    else input.focus()
  }

  async function saveDraft() {
    if (!draft || draft.conflict || policyError || !ruleChanges(draft.policy.rules, draft.rules).length || hasUnavailableEdits(draft.policy, draft.targets, draft.rules)) return false
    const controller = start("save")
    if (!controller) return false
    try {
      const next = await api.save(key.current, controller.signal, draft.policy.revision, draft.rules)
      if (pending.current !== controller) return false
      setDraft(newDraft(next))
      setEvaluation(null)
      setMessage({ text: "Policy saved. Saving does not change active exclusions." })
      return true
    } catch (problem) {
      if (pending.current === controller && problem instanceof api.APIError && problem.status === 409) {
        setDraft({ ...draft, conflict: true })
      } else report(controller, problem, "Could not save the draft.")
      return false
    } finally {
      finish(controller)
    }
  }

  async function reloadPolicy() {
    const controller = start("reload")
    if (!controller) return false
    try {
      const next = await readWithTimeout(controller.signal, (signal) => api.policy(key.current, signal))
      if (pending.current !== controller) return false
      setDraft(newDraft(next))
      setEvaluation(null)
      setPolicyError("")
      setMessage({ text: "Latest saved policy loaded." })
      return true
    } catch (problem) {
      report(controller, problem, "Could not reload the saved policy. Your draft was kept.")
      return false
    } finally {
      finish(controller)
    }
  }

  async function evaluate(target: api.Target) {
    if (!draft || policyError || hasUnavailableEdits(draft.policy, draft.targets, draft.rules)) return
    const controller = start("evaluate")
    if (!controller) return
    setEvaluation(null)
    try {
      const result = await readWithTimeout(controller.signal, (signal) => api.evaluate(key.current, signal, draft.rules, target.provider, target.account_id))
      if (pending.current !== controller) return
      setPreviewAccount(result.account)
      setEvaluation(result)
      setMessage({ text: "Preview ready." })
    } catch (problem) {
      report(controller, problem, "Could not preview the draft.")
    } finally {
      finish(controller)
    }
  }

  return (
    <main className="mx-auto max-w-7xl space-y-4 p-3 sm:space-y-5 sm:p-6">
      <header className="flex flex-wrap items-center justify-between gap-3 rounded-xl border bg-card px-4 py-4 sm:px-6 sm:py-5">
        <div className="flex min-w-0 items-start gap-3 sm:items-center">
          <div className="grid size-10 shrink-0 place-items-center rounded-lg border border-primary/20 bg-primary/10 text-primary sm:size-12"><ShieldCheck className="size-5 sm:size-6" aria-hidden="true" /></div>
          <div className="min-w-0">
            <h1 className="text-2xl leading-tight font-bold tracking-tight">Quota Guard</h1>
            <p className="text-sm text-muted-foreground">Account quotas, exclusion policies, and scheduled releases.</p>
          </div>
        </div>
        {status ? <div className="flex flex-wrap gap-2">
          <Button ref={refreshButton} variant="outline" type="button" disabled={!!operation} onClick={() => void refresh()}><RefreshCw className={operation === "refresh" ? "animate-spin" : ""} aria-hidden="true" />{operation === "refresh" ? "Refreshing…" : "Refresh status"}</Button>
          <Button variant="outline" type="button" onClick={() => lock()}><Lock aria-hidden="true" /> Lock</Button>
        </div> : <Badge variant="outline" className="text-muted-foreground"><Lock aria-hidden="true" /> Locked</Badge>}
      </header>
      {error && <Notice title={status ? "Request failed" : "Unable to unlock"} error><p>{error}</p></Notice>}
      {statusError !== null && <Notice title="Status refresh unavailable">
        {statusError && <p>{statusError}</p>}
        <p>Showing the last loaded snapshot. Quota and exclusion status may have changed.</p>
      </Notice>}
      <p className={!message || message.screenReaderOnly ? "sr-only" : "text-xs text-muted-foreground"} role="status">{message?.text}</p>
      {!status ? <Card className="max-w-xl gap-4">
        <CardHeader>
          <CardTitle><h2 className="flex items-center gap-2"><KeyRound className="size-4 text-primary" aria-hidden="true" /> Unlock Quota Guard</h2></CardTitle>
          <CardDescription>Use your remembered Management Center login on this server, or enter your CPA Management Key to view quotas and policies.</CardDescription>
        </CardHeader>
        <CardContent>
          <form className="grid gap-2" autoComplete="off" onSubmit={unlock}>
            <Label htmlFor="management-key">CPA Management Key</Label>
            <div className="flex flex-wrap gap-2 sm:flex-nowrap">
              <Input ref={keyInput} id="management-key" aria-describedby="key-help" type="password" required autoComplete="off" spellCheck={false} autoCapitalize="none" disabled={!!operation} />
              <Button type="submit" disabled={!!operation}>{operation === "unlock" ? "Unlocking…" : "Unlock"}</Button>
              {operation === "unlock" && <Button type="button" variant="outline" onClick={() => lock()}>Cancel</Button>}
            </div>
            <p id="key-help" className="text-xs text-muted-foreground">Quota Guard never saves your key and sends it only to this CPA server. Lock clears this page; reopening it can reuse a login saved by Management Center.</p>
          </form>
        </CardContent>
      </Card> : <Tabs value={page} onValueChange={setPage} className="gap-4">
        <TabsList aria-label="Quota Guard views" className="max-w-full justify-start overflow-x-auto overflow-y-hidden [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
          {tabs.map(({ id, label, icon: Icon }) => <TabsTrigger value={id} key={id} className="px-2 sm:px-4"><Icon aria-hidden="true" />{label}</TabsTrigger>)}
        </TabsList>
        <TabsContent value="overview" forceMount className={page === "overview" ? undefined : "hidden"}><Overview status={status} visible={page === "overview"} /></TabsContent>
        <TabsContent value="policy" forceMount className={page === "policy" ? undefined : "hidden"}>
          {policyError && <div className="mb-4"><Notice title="Policy unavailable" error><p>{policyError} Select Refresh status to try again.{draft && " Your unsaved changes are still in the draft."}</p></Notice></div>}
          {draft ? <PolicyEditor draft={draft} busy={operation} policyUnavailable={!!policyError} onChange={(rules) => { setDraft({ ...draft, rules }); setEvaluation(null); setMessage(undefined); setError("") }} onSave={saveDraft} onReload={reloadPolicy} onCancel={cancelOperation} /> : !policyError && <p role="status" className="text-sm text-muted-foreground">Loading policy…</p>}
        </TabsContent>
        <TabsContent value="diagnostics" forceMount className={page === "diagnostics" ? undefined : "hidden"}>
          {policyError ? <Notice title="Policy preview unavailable" error><p>{policyError} You can still view the last loaded status in Overview.</p></Notice> : draft ? <Diagnostics draft={draft} status={status} previewAccount={previewAccount} evaluation={evaluation} busy={operation} onEvaluate={(target) => void evaluate(target)} clearEvaluation={() => { setEvaluation(null); setError(""); setMessage(undefined) }} /> : <p role="status" className="text-sm text-muted-foreground">Loading policy…</p>}
        </TabsContent>
      </Tabs>}
    </main>
  )
}
