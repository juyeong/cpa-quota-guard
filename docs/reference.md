# Quota Guard reference

For installation and day-to-day use, see the [README](../README.md).

## Configuration and upgrades

The library must match CPA's OS, architecture, and C runtime. Quota Guard uses native ABI 1 and negotiates RPC schema 10 or newer. Linux `no-plugin` builds can't load it.

| Setting | Default |
| --- | --- |
| `threshold_percent` | `20` (whole numbers from 1 to 100) |
| `poll_interval_seconds` | `300` (minimum 60) |
| `request_timeout_seconds` | `20` |

Overrides use the first match: account + window, provider + window, then the plugin defaults.

Edit these settings in CPA's config or under **Management Center → Plugins → Installed → Quota Guard**. Management Center v1.29.6 shows saved values only; Quota Guard still uses defaults for settings left blank. To fill in missing settings, stop CPA and run the separately published `quota-guard-init /path/to/config.yaml` as the file's owner. It doesn't overwrite values or enable the plugin.

`state_path` defaults to `plugins/quota-guard-state.json` relative to CPA's working directory, regardless of `plugins.dir`. Give CPA write access to the file and parent directory and use a separate path per instance. The state path and the Google Ultra settings `google_ultra_client_version` and `google_ultra_model_ids` are config-file only.

Keep the state file and `<state_path>.policy.json` together during a migration or rollback. For the old default `quota-guard-state.json`, stop CPA and move both files or set `state_path` to that location. Quota Guard doesn't move them automatically. If the policy can't be read on startup, saved deadlines still apply, but no new exclusions are added until the policy is repaired and reloaded.

If upgrading from a build that disabled accounts, review and restore the affected accounts in CPA before archiving the version-1 state file. Quota Guard won't import nonempty version-1 state or change CPA's `disabled` flags. Remove legacy `management_base_url`, `management_key_env`, and `QUOTA_GUARD_MANAGEMENT_KEY` settings. The worker doesn't call the Management API.

The scheduler hook returns `ExcludeCandidates` with `Handled: false`. Configure plugin `priority` so Quota Guard runs before any final-selection hook. Paths that bypass `scheduler.pick`, such as Antigravity prompt-cache keepalives in CPA v8.1.24, aren't covered. When all candidates are excluded and no recovery offer applies, CPA returns its normal no-auth error. An expired exclusion never filters a candidate even if state cleanup hasn't run.

### Troubleshooting registration

If Management Center says **“This plugin does not declare visual config fields”**, check the Installed list for **Not registered**. Verify that `plugins.enabled` and `plugins.configs.quota-guard.enabled` are set, the library is in the running instance's plugin directory, and CPA was restarted after installation. Check the startup log for load errors. `plugin schema version 13 is not supported` indicates an old binary that declares schema 13 unconditionally; use a build that negotiates the schema.

The authenticated `GET /v8/management/plugins` endpoint should report `registered: true`, `effective_enabled: true`, and the three visible `config_fields` above.

## Quota behavior and coverage

An exclusion needs a measured percentage below the threshold, a future provider reset, and a release deadline that hasn't passed. A reading at the threshold, an unknown balance, or an HTTP 429 on its own doesn't qualify. Saving a policy doesn't run a quota check or change active exclusions. An exclusion applies to the whole account, even if a model-specific window triggered it. Disabling Quota Guard removes its filter without changing accounts; keeping the state file allows unexpired exclusions to resume on restart.

Rules use CPA credential IDs, not account names or email addresses. Overrides need measured windows with stable IDs. Antigravity uses the provider's bucket ID for rule identity and the reported window and label to recognize five-hour and weekly defaults. Unavailable rules stay saved and can be removed, but matching an email or label cannot move them to a different credential.

The winning rule supplies the threshold and can set `release_before_reset_minutes` to a whole number from 0 to 10080. An omitted value uses the window default, not a lower-priority rule. The release time is the provider reset minus that offset. A new low window can extend an exclusion if it has a later usable deadline; a reading without a usable future reset can't extend or veto another window's protection. Setting the offset to `0` schedules release at reset without disabling confirmed recovery.

For early recovery, one fresh check for the current credential must measure every triggering window at or above both its original and current thresholds, with no other window calling for exclusion. A changed reset timestamp isn't required. Older records without triggering thresholds expire on schedule. Recovery persists removal and the observation watermark before restoring eligibility.

A quota endpoint's HTTP 429 with a valid future `Retry-After` pauses checks only for that credential. The pause survives restart and doesn't move the scheduled release. An unusable header leaves the normal schedule unchanged. During the pause, Quota Guard can include one otherwise excluded Codex or Claude candidate on a real incoming request if response headers can measure every triggering window. Offers per account are spaced by at least the configured poll interval or five minutes, whichever is longer. CPA still chooses the account. Only a successful response correlated to that request with fresh readings meeting the same recovery criteria as a poll can release the exclusion. Outside this exception, response headers can't release an exclusion early. No test inference requests are sent.

Quota lookups use native host callbacks. Checks run at startup and continue for idle accounts and for windows not covered by response headers where a quota endpoint is available. Claude and Codex response headers can also trigger exclusions before the next poll if they carry a percentage and a future reset and the sample is less than five minutes old. Quota Guard doesn't retain raw response headers or usage records.

- Some lookups require a readable auth file. Coverage isn't identical to CPA Quota Management. CPA v8.1.24 doesn't expose additional registered quota sources through a native quota callback; fileless credentials, provider-specific refresh, and live responses aren't fully verified.
- Google Ultra needs a client version. With no explicit model list, it uses model IDs from CPA v8.1.24.
- Grok OAuth uses a read-only billing lookup for shared weekly quota regardless of OAuth tier or inference routing flags. xAI API keys aren't queried for subscription quota. A weekly percentage without a reset can be shown but can't trigger an exclusion.
- Devin is disabled. The native HTTP bridge in CPA v8.1.24 can resend request bodies on redirects. Quota Guard won't send credentials in request bodies.

## Management API

Plugin Pages assets are public but contain no account data. The plugin sends the management key only to its same-origin management endpoints. These endpoints require CPA management authentication and work without Plugin Pages. The base path is `/v0/management/plugins/quota-guard`.

| Endpoint | Result |
| --- | --- |
| `GET /dashboard` | Returns the HTML dashboard. |
| `GET /status` | Returns cached status as JSON. |
| `GET /policy` | Returns the revision, bounds, rules, and discovered targets. |
| `PUT /policy` | Saves `{revision, rules}`. Returns HTTP 409 if the revision is stale. |
| `POST /evaluate` | Takes `{provider, account_id, rules}` and previews the rules against cached readings. |

Each rule requires `provider` and `window_id`. Include `account_id` for an account override. Preview doesn't evaluate CPA's model eligibility, priority, or cooldowns. Plugin Pages can reuse a same-origin saved Management Center v2 login only when the user chose to remember it. **Lock** clears the page's key, account data, and drafts, not the saved Management Center login. The Overview refreshes cached status every 15 seconds while visible; neither it nor **Refresh status** queries providers. The dashboard uses `Asia/Seoul`; state, JSON and logs use UTC.

## Logs

With CPA file logging enabled, filter **Logs Viewer** by `plugin_id=quota-guard` or `quota-guard:`. CPA's Debug setting controls debug output. Quota Guard has no separate log-level setting.

- `info`: exclusions, scheduled releases, recovery, successful checks after a failure, and pauses (`quota_check_deferred`). Exclusion entries include triggering windows and measurement sources, `window_thresholds`, `window_resets`, `window_releases`, and `release_at`. `threshold_percent` is the global default. `exclusion_recovered` records the old deadline and confirming check time (`recovered_at`).
- `warn`: account discovery and quota lookup failures. Repeated failures of the same kind are suppressed. `xai_api_key` and `xai_no_weekly_quota` aren't lookup failures.
- `error`: state load or save problems and unexpected worker stops. Existing exclusions still expire on schedule if a state save fails.
- `debug`: `quota_check_completed`, `quota_check_skipped`, and `poll_completed` share a `poll_id`. `skipped` counts accounts that weren't checked; `unsupported` counts checks that ran and found an unsupported source. Skip messages are limited per account and reason. Passive observations don't log each successful request.

A reading can look like `windows=five-hour:75%@2026-12-14T12:56:15Z`. Match `auth=<CPA credential ID>` to CPA's session-affinity logs or the dashboard account ID. IDs can contain filenames or email addresses. Quota Guard doesn't log separate account labels, raw tokens, headers, response bodies, or individual scheduler filter calls.

## Build from source

Use Go 1.26.10, a C compiler, and Node.js 24 LTS. Build against the same C runtime as CPA. For a glibc CPA binary, use a glibc toolchain rather than Alpine's default musl toolchain.

```sh
npm --prefix web ci
npm --prefix web run build
mkdir -p dist
CGO_ENABLED=1 go build -buildmode=c-shared -o dist/quota-guard.so ./cmd/quota-guard
```

Use `quota-guard.dylib` on macOS or `quota-guard.dll` on Windows. Install only the library, not the generated `.h` file. A Go-only development build without the bundle serves the original read-only overview. Build the optional helper with `go build -o dist/quota-guard-init ./cmd/quota-guard-init`.

CI verifies the target OS, architecture, and exported `cliproxy_plugin_init` symbol on all seven platforms. Branch and pull request artifacts retain the plugin and helper for seven days. Tagged releases publish one ZIP per platform with only the library at its root, plus `checksums.txt` and separate init helpers.

## Testing

[GitHub Actions CI](../.github/workflows/ci.yml) checks source and workflows, tests Go and Plugin Pages, builds the Linux amd64/glibc plugin and helper, and runs a network-isolated smoke test against a checksum-verified CPA v8.1.24 binary. CI on branch pushes or pull requests doesn't publish releases.

```sh
test -z "$(gofmt -l .)"
go mod tidy -diff
go vet ./...
go test -race ./...
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web test
node --check cmd/quota-guard/overview.js
bash -n scripts/smoke-cpa.sh
```

On Linux with Python 3 and OpenSSL, test a compatible CPA binary against a local mock upstream. The smoke test has been verified with CPA v8.1.0, v8.1.15, v8.1.20, and v8.1.24 (RPC schemas 10 through 13).

```sh
bash scripts/smoke-cpa.sh /path/to/cli-proxy-api dist/quota-guard.so
```
