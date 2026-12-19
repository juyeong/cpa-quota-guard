# CPA Quota Guard

Quota Guard (`quota-guard`) is a native Go plugin for CLIProxyAPI (CPA). **It excludes an account from request selection when remaining quota drops below a configurable threshold (20% by default). The exclusion normally expires at its scheduled release time, but a fresh healthy quota reading can release it earlier after a manual or provider reset.** Quota equal to the threshold does not trigger protection. If multiple windows qualify, the exclusion lasts until the latest effective release among them.

Quota Guard returns only `ExcludeCandidates` to CPA. It does not pick an account, set `disabled`, edit credential files, or change weights, priorities, or model mappings. The CPA credential switch does not show Quota Guard's exclusions; use the plugin dashboard to see them. Existing manually disabled accounts remain under CPA's control.

## Build and install

Quota Guard requires CLIProxyAPI v8.1.0 or newer with dynamic plugin support (native ABI 1, RPC schema 10 or newer). It negotiates the RPC schema with CPA instead of requiring schema 13. On Linux, `no-plugin` builds are not supported. Build the plugin for the same OS, architecture, and C runtime as CPA. For example, do not build a `.so` for a glibc-based CPA binary directly on Alpine's musl toolchain.

```sh
npm --prefix web ci
npm --prefix web run build
mkdir -p dist
CGO_ENABLED=1 go build -buildmode=c-shared -o dist/quota-guard.so ./cmd/quota-guard
```

The build requires Go 1.26.10, a C compiler, and Node.js 24 LTS for the React/shadcn UI. The Vite bundle is embedded; the running CPA instance does not need Node.js, a frontend server, or external assets. A Go-only build without the bundle serves the original read-only overview for development. On macOS, change the output filename to `quota-guard.dylib`; on Windows, use `quota-guard.dll`. You do not need to install the generated `.h` file.

CI builds and checks native plugins for Linux amd64/arm64, macOS amd64/arm64, Windows amd64/arm64, and FreeBSD amd64. The platform workflow verifies the target OS/architecture and exported `cliproxy_plugin_init` symbol, then stores each platform's plugin and init helper as an Actions artifact for 7 days. A separate Linux amd64 CI job runs the CPA integration smoke test. Tagged releases (`vX.Y.Z`) use the same matrix and publish one ZIP per platform plus `checksums.txt`; a ZIP contains only the plugin file at its root, matching the CPA plugin-store layout. The `quota-guard-init` helper is published separately.

Copy `quota-guard.so` to CPA's plugin directory and merge these settings into `config.yaml`:

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    quota-guard:
      enabled: true
      threshold_percent: 20
      poll_interval_seconds: 300
      request_timeout_seconds: 20
```

For an existing installation, stop CPA and run `./dist/quota-guard-init /path/to/config.yaml` once before starting it again. This fills only missing keys for the three visible settings, without changing existing values or enabling the plugin. Run it as the config file's owner. When building from source, build the helper with `go build -o dist/quota-guard-init ./cmd/quota-guard-init`. If you already merged the example values above, the helper is not needed.

- Quota Guard does not accept a Management Key and does not call CPA's Management API for background work. Remove any legacy `management_base_url`, `management_key_env`, and `QUOTA_GUARD_MANAGEMENT_KEY` settings from this plugin's configuration and startup environment.
- `threshold_percent` accepts whole numbers from 1 to 100. A change applies to new quota observations; existing exclusions keep their scheduled release unless a fresh healthy reading independently confirms recovery.
- `state_path` is optional and defaults to `plugins/quota-guard-state.json`, relative to CPA's working directory. This default is independent of `plugins.dir`. Give CPA write access to the file and its parent directory. In containers, keep the file on a persistent volume. Use a separate file for each CPA instance. If upgrading from the previous default (`quota-guard-state.json`), stop CPA and move that file to the new default path, or explicitly set `state_path` to the old path. Files are not migrated automatically.
- The minimum polling interval is 60 seconds.
- The exclusion filter must run before any scheduler extension that makes a final account selection. If applicable, configure Quota Guard with higher CPA plugin `priority`. CPA paths that skip `scheduler.pick`, such as Antigravity prompt-cache keepalives in v8.1.24, are not covered by candidate exclusions.
- **Upgrading from the earlier disable-based build:** review and manually restore any accounts it disabled, then archive its version-1 state file. Quota Guard does not import nonempty version-1 state or change CPA's `disabled` flags during migration.

## Dashboard and settings

Open **Plugin Pages → Quota Guard** in CPA Management Center served from the same origin as CPA. If you opted to remember your Management Center login on that origin, Quota Guard supports reusing the panel's v2 saved login. If it is missing, unsupported, or rejected by CPA, enter the CPA Management Key manually. Quota Guard does not write credentials to browser storage. It sends the key only to its same-origin management endpoints. **Lock** discards the page's key, account data, and drafts without changing the Management Center's saved login: opening a fresh page can reuse it again. To stop reuse, turn off the panel's remembered login or sign out of the panel.

- **Overview** shows account cards with measured quota bars, effective threshold markers, provider reset times, and the cause and scheduled release of any active exclusion. A paused quota check has its own retry deadline. Filter the cards by provider or account name, and open **Details** for measurement sources and the original trigger readings. The visible Overview refreshes cached status every 15 seconds; neither that nor **Refresh status** sends quota requests to providers.
- **Policy** shows plugin defaults and window-specific overrides. Choose a provider or account to see its windows together. Each window shows its effective threshold and its release lead time, including the numeric default when no override applies. Removing an override restores the next applicable setting. Saving requires the current revision, so an outdated tab cannot silently overwrite another operator's work.
- **Diagnostics** previews the draft policy using cached readings for the selected account. It shows the latest reported status separately from the preview. It does not query providers, save changes, or change routing.

Only the empty page and its script are public. The direct HTML dashboard (`/v0/management/plugins/quota-guard/dashboard`) and JSON status (`/v0/management/plugins/quota-guard/status`) still require normal CPA management authentication. The direct endpoints also work without Plugin Pages. Operator authentication is separate from the worker: scheduled checks and routing do not need a Management Key.

The dashboards display times in `Asia/Seoul`; the state file and JSON use UTC. Edit settings in CPA Management Center under **Plugins → Installed → Quota Guard's settings icon**, or in `config.yaml`.

Management Center v1.29.6 fills the inputs with saved values only. The install example and `quota-guard-init` helper seed those values before first use. If a setting is missing or cleared in the UI, Quota Guard still applies the default shown beside the field. `state_path`, `google_ultra_client_version`, and `google_ultra_model_ids` remain available only in `config.yaml` under `plugins.configs.quota-guard`; existing overrides are preserved.

If Management Center says **“This plugin does not declare visual config fields”**, check the plugin's status in the Installed list. CPA shows the settings only after the plugin registers; a discovered file or a config entry alone is not enough. Enable both `plugins.enabled` and `plugins.configs.quota-guard.enabled`. If you replaced `quota-guard.so` at the same path, restart CPA before reopening the settings. If the plugin remains **Not registered**, check the CPA startup log for `quota-guard` load or registration errors, verify the file is in the running CPA instance's plugin directory, and confirm the binary matches CPA's platform. The error `plugin schema version 13 is not supported` indicates an older Quota Guard binary that always declares schema 13; replace it with the current build.

The authenticated `GET /v8/management/plugins` endpoint provides the same metadata. A loaded and enabled `quota-guard` entry should have `registered: true`, `effective_enabled: true`, and three `config_fields`: `threshold_percent`, `poll_interval_seconds`, and `request_timeout_seconds`.

## Advanced quota policy

The default threshold is the CPA setting `threshold_percent`. The first match wins: **account + window → provider + window → plugin defaults**. Use whole percentages from 1 to 100. For example, Codex can use a 30% weekly override, with a 15% weekly exception for one account. Neither rule changes the five-hour window.

Select connected credentials by their CPA ID, not their label. Only measured windows with stable IDs appear as rule targets; other measured windows use plugin defaults. Antigravity keeps the provider bucket ID as the rule identity but uses the response's `window` and label to recognize five-hour and weekly defaults, even when the bucket ID itself is opaque. An unavailable rule remains saved and can be removed, but cannot be retargeted by matching an email or label. A policy save applies to new observations only. It does not poll, recalculate an active exclusion using the new policy, or release an account early. A distinct, newly observed low window can extend protection to its later release; a low window without a usable reset cannot extend or veto another window's protection.

| Quota window | Default release before the provider reset |
| --- | ---: |
| Five-hour | 15 minutes |
| Weekly (including Grok) | 120 minutes |
| Other or unknown | 0 minutes |

A low reading excludes the account only before `reset_at − release_before_reset_minutes`. At that instant routing eligibility returns without another quota request, even if the provider has not reset the quota yet. While excluded, Quota Guard continues read-only checks at `poll_interval_seconds` (five minutes by default). It can release the account earlier if the same fresh poll measures every triggering window at or above both its original and current thresholds, and no other window calls for exclusion. This can pick up a manual reset even when the provider's reset timestamp does not change. Failed or incomplete checks do not release the account early. Ordinary response headers do not release it early; the rate-limit recovery exception below is the only exception. Older exclusions that did not save their triggering thresholds still expire as scheduled. Quota Guard does not select the account. The winning threshold rule can also set `release_before_reset_minutes` to a whole number from `0` to `10080`: omit it to use the window default, or set `0` to keep protection until reset. Existing exclusions keep their stored release time after an update or policy save unless fresh measurements confirm recovery.

If a quota endpoint replies with HTTP 429 and a valid future `Retry-After`, Quota Guard pauses that account's quota checks until the deadline; the other accounts keep their normal schedule. The pause survives a restart and never changes `release_at`. For Codex and Claude exclusions whose triggering windows can all be measured from headers, Quota Guard can leave one otherwise excluded candidate available for a real incoming request during the pause. CPA still chooses the account. Offers for an account are spaced by at least five minutes or the configured poll interval, whichever is longer. A successful response correlated to that request must freshly confirm recovery for every triggering window under the same thresholds as a poll. A failed response, missing or low measurements, or no native request correlation leaves the exclusion in place. Quota Guard never sends a test inference request. A 429 without a usable `Retry-After` leaves the normal polling schedule unchanged.

The policy is stored separately at `<state_path>.policy.json` (default `plugins/quota-guard-state.json.policy.json`). Keep both files on durable storage and preserve both when migrating or rolling back a deployment. An unreadable policy does not fall back silently to different settings: on startup Quota Guard restores known exclusion deadlines but does not add new exclusions until the policy is repaired and reloaded. It does not modify credential files.

The authenticated API is under `/v0/management/plugins/quota-guard`: `GET /policy` returns the revision, bounds, rules and discovered targets; `PUT /policy` accepts `{revision, rules}` and returns `409` when the revision is stale; `POST /evaluate` accepts `{provider, account_id, rules}` and evaluates cached readings. Each rule requires `provider` and `window_id`; `account_id` is optional. The preview does not evaluate CPA's own model eligibility, priority or cooldowns.

## Logs

Quota Guard sends events to CPA's logger. With CPA file logging enabled, search for `plugin_id=quota-guard` (or `quota-guard:`) in **Logs Viewer**. CPA's Debug setting controls whether debug events are recorded; the plugin has no separate log-level setting.

- `info`: candidate exclusion, scheduled exclusion expiry, confirmed quota recovery (`exclusion_recovered`), and successful quota measurement after a lookup failure. Exclusion entries include triggering quota windows and sources, their applied thresholds (`window_thresholds`), provider resets (`window_resets`), window cutoffs (`window_releases`), and the account release deadline (`release_at`). Times in logs are UTC. `threshold_percent` is the global fallback, not necessarily the triggering threshold. Recovery logs show the previous scheduled deadline and the time of the confirming check (`recovered_at`). Neither expiry nor recovery changes CPA's `disabled` flag or cooldowns, or guarantees that CPA will pick the account.
- `warn`: account discovery or quota lookup failure. Repeated failures of the same kind are suppressed. Logs distinguish unreadable credentials, missing tokens, invalid responses, host callback failures, timeouts, and known upstream HTTP statuses. An xAI API key is reported as `xai_api_key`, and a Grok billing response without a weekly percentage as `xai_no_weekly_quota`; neither is logged as a lookup failure.
- `error`: the plugin cannot load or save its state, or its worker stops unexpectedly. If state saving fails, existing exclusions still expire at their scheduled deadlines.
- `debug`: `quota_check_completed` records each active account check, including its outcome, duration, measured windows, and the decision (such as `at_threshold` or `missing_future_reset`). `poll_completed` summarizes the same `poll_id`: checks, measurements, unsupported or unmeasured accounts, failures, new exclusions, and duration. `quota_check_skipped` explains why an account was not queried (disabled in CPA, missing identity, unsupported source, or a pending `Retry-After` deadline). Quota-check pauses also appear in Overview → Details and in the `quota_check_deferred` event. The summary reports `skipped` and nonzero counts by reason separately from `checked`; `unsupported` counts checks that ran and reported an unsupported source. Passive observations do not get per-request success logs; repeated skip diagnostics are limited per account and reason.

Log messages use `quota-guard: message | key=value`, with `auth` and `provider` first when the event concerns an account. Active check windows use `window:remaining%` with `@reset` when available, for example `windows=five-hour:75%@2026-12-14T12:56:15Z`. Account logs use `auth=<CPA credential ID>`, the same identifier used by CPA session-affinity logs. You can match it to the account in the authenticated dashboard or to its `id` in the authenticated status endpoint. CPA credential IDs can contain filenames or email addresses; Quota Guard does not log separate account labels, raw tokens, headers, or response bodies. Individual scheduler candidate-filter calls are not logged.

## Coverage and edge cases

- For Claude and Codex, Quota Guard also reads five-hour and weekly quota from upstream response headers that CPA delivers after a request completes. It can exclude an account before the next poll if the headers report both a measured remaining percentage and a future reset. Missing headers, a bare HTTP 429, and samples five minutes old or older do not trigger protection. The plugin does not retain raw headers or usage records.
- Periodic polling stays enabled, including for Claude and Codex, so startup, idle accounts, and quota windows that response headers do not report remain covered wherever the corresponding quota endpoint is available.
- The built-in quota adapters cover Codex, Claude, Antigravity, Kimi, Copilot, Meta, Google Ultra, and xAI. They use native host callbacks rather than Management HTTP. Quota lookups that need a credential token depend on the corresponding auth file being readable through the host. Google Ultra additionally needs its non-secret client version; without an explicit model list the adapter uses model IDs from CPA v8.1.24. **Devin is intentionally disabled:** CPA v8.1.24 follows redirects in its native HTTP bridge and replays credential-bearing request bodies on 307/308 responses, so the adapter cannot safely send its API key. Quota Guard rejects credential-bearing request bodies rather than relying on cross-origin header stripping.
- **Full Quota Management parity is not yet verified.** CPA v8.1.24 does not expose additional registered quota sources through a native quota callback. Fileless credentials, provider-specific refresh behavior, and live responses still need verification. Credentials that cannot be measured are not automatically excluded. A model or model-group window can exclude the entire account.
- Grok OAuth subscriptions use read-only billing lookups for the measured shared weekly quota, regardless of OAuth tier or inference routing flags. xAI API keys are not queried for subscription quota, and no inference request is sent to check quota. A weekly percentage without a reset can be displayed but cannot exclude an account.
- Unlimited quotas, billing amounts, and health-check responses are not remaining quota. A failed lookup or an unknown remaining percentage is not treated as zero. Protection needs a valid future reset.
- Quota Guard saves and restores its own exclusions. An expired exclusion never filters a candidate, even if state cleanup has not run. If all eligible candidates are excluded and no rate-limit recovery offer applies, CPA returns its usual no-auth error instead of falling back to protected accounts.
- Stopping Quota Guard removes its filter without changing credentials. Preserve the state file to resume any unexpired exclusions when the plugin starts again.

## Testing

[GitHub Actions CI](.github/workflows/ci.yml) runs on branch pushes, pull requests, and manual dispatches. It checks formatting, module tidiness, workflow syntax, Go and Plugin Pages, builds the Linux x86-64/glibc plugin and init helper, and runs the smoke test against a checksum-verified CPA v8.1.24 binary in a network-isolated container. It does not publish a release.

```sh
test -z "$(gofmt -l .)"
go mod tidy -diff
go vet ./...
go test ./...
go test -race ./...
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web test
node --check cmd/quota-guard/overview.js
bash -n scripts/smoke-cpa.sh
```

The tests use quota response fixtures and dummy accounts. On Linux with Python 3 and OpenSSL, run the integration smoke test with a compatible CPA binary and the built plugin. The smoke test uses a local mock upstream and does not need provider access. It has been verified with CPA v8.1.0, v8.1.15, v8.1.20, and v8.1.24 (RPC schemas 10, 11, 12, and 13):

```sh
bash scripts/smoke-cpa.sh /path/to/cli-proxy-api dist/quota-guard.so
```

## License

[MIT](LICENSE)
