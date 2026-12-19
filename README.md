# CPA Quota Guard

Quota Guard takes low-quota accounts out of rotation in [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (CPA) without disabling them. With the default 20% threshold, an account with 12% of its weekly quota left can sit out while CPA uses another eligible account. Quota Guard lifts the exclusion automatically. CPA still decides which account to use.

Supported providers include Codex, Claude, Antigravity, Kimi, Copilot, Meta, Google Ultra, and xAI. Set thresholds for five-hour, weekly, and other measured quota windows.

## TL;DR: Install

Requires CPA v8.1.0 or newer with dynamic plugin support. Release ZIPs are available for Linux, macOS, and Windows on amd64 and arm64, and for FreeBSD on amd64. You don't need Node.js or a separate server to run the dashboard.

1. Download the ZIP for your platform and `checksums.txt` from [Releases](https://github.com/juyeong/cpa-quota-guard/releases/latest). Verify the ZIP, then extract the library into your CPA plugin directory (`plugins.dir`). If you're upgrading, move the old library out of that directory.
2. Merge these settings into your CPA config. Keep your existing plugin directory and other entries. Quota Guard uses the defaults shown here if you leave out the threshold, poll interval, or request timeout.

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

3. Restart CPA and open **Management Center → Plugin Pages → Quota Guard**. Use your remembered Management Center login or enter your management key to open the dashboard.

You don't need a management key for background quota checks or routing. See the [release notes](https://github.com/juyeong/cpa-quota-guard/releases) for what's included in your ZIP.

## Dashboard

![Quota Guard Overview showing available, excluded, and CPA-disabled accounts](docs/overview.png)

- **Overview** shows what each account has left, why it was excluded, and when the exclusion is scheduled to end.
- **Policy** sets thresholds and release times by provider, account, and quota window. For example, set Codex's weekly threshold to 30% and use 15% for one account.
- **Diagnostics** previews what your draft would do before you save it.

## When does an account return?

By default, an exclusion ends 15 minutes before a five-hour reset, two hours before a weekly reset, or at reset for other windows. Change **Release before reset** in **Policy** to pick a different time. If a quota check confirms recovery first, Quota Guard lifts the exclusion sooner.

[Build from source](docs/reference.md#build-from-source) · [Configuration and troubleshooting](docs/reference.md#configuration-and-upgrades) · [Technical reference](docs/reference.md)

[MIT License](LICENSE)
