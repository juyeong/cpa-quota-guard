'use strict';

(() => {
  const byID = (id) => document.getElementById(id);
  const form = byID('unlock');
  const keyInput = byID('key');
  const open = byID('open');
  const actions = byID('actions');
  const refresh = byID('refresh');
  const message = byID('message');
  const snapshot = byID('snapshot');
  const summary = byID('summary');
  const rows = byID('rows');
  const counts = byID('counts');
  const workerError = byID('worker-error');
  const accountTable = byID('account-table');
  const dateFormat = new Intl.DateTimeFormat('en-GB', {
    timeZone: 'Asia/Seoul', year: 'numeric', month: 'short', day: 'numeric',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  });
  const statusLabels = new Map([
    ['active', 'Not excluded'], ['excluded', 'Excluded'], ['manual_disabled', 'Disabled in CPA'],
    ['unmeasured', 'Unmeasured'], ['unsupported', 'Unsupported'], ['error', 'Quota error'],
  ]);
  let key = '';
  let pending;

  function node(tag, text) {
    const element = document.createElement(tag);
    if (text !== undefined) element.textContent = text;
    return element;
  }

  function time(value) {
    const date = new Date(value);
    return value && !Number.isNaN(date.getTime()) ? dateFormat.format(date) : '—';
  }

  function statusLabel(account) {
    if (account.status === 'error' && account.quota_check_issue === 'lookup_failed') return 'Lookup failed';
    if ((account.status === 'error' || account.status === 'unmeasured') && account.quota_check_issue === 'no_quota_reading') return 'No quota reading';
    return statusLabels.get(account.status) || account.status;
  }

  function accountRow(account) {
    const name = node('td', account.name || account.id);
    name.append(node('small', account.provider));
    if (account.name && account.name !== account.id) {
      const id = node('small', 'Auth ID: ');
      id.append(node('code', account.id));
      name.append(id);
    }
    const status = node('td', statusLabel(account));
    if (account.disabled && account.status !== 'manual_disabled') status.append(node('small', 'Disabled in CPA'));
    if (account.error) status.append(node('small', account.error));
    if (account.reasons?.length) {
      const reasons = node('ul');
      reasons.append(...account.reasons.map((reason) => node('li', reason)));
      status.append(node('small', 'Exclusion reasons'), reasons);
    }
    const quota = node('td');
    if (account.windows?.length) {
      const windows = node('ul');
      for (const window of account.windows) {
        const item = node('li', `${window.id}: ${window.remaining_percent}% left`);
        const source = window.source === 'response_headers' ? ' · Response headers' : window.source === 'poll' ? ' · Poll' : '';
        item.append(node('small', `Provider reset: ${time(window.reset_at)}`));
        if (window.release_at) item.append(node('small', `Window exclusion cutoff: ${time(window.release_at)}`));
        if (window.observed_at || source) item.append(node('small', `Measured at: ${time(window.observed_at)}${source}`));
        windows.append(item);
      }
      quota.append(windows);
    } else {
      quota.textContent = '—';
    }
    const checked = node('td', time(account.last_checked));
    if (account.retry_at) checked.append(node('small', `Quota checks paused until: ${time(account.retry_at)}`));
    const row = node('tr');
    row.append(name, status, quota, checked,
      node('td', time(account.excluded_at)), node('td', time(account.release_at)));
    return row;
  }

  function render(data) {
    const accounts = data.accounts;
    summary.replaceChildren();
    for (const [label, value] of [
      ['Quota worker', !data.enabled ? 'Disabled' : data.running ? 'Running' : 'Stopped'],
      ['Default threshold', `${data.threshold_percent}%`],
      ['Last poll started', time(data.last_poll)],
      ['Next scheduled release', time(data.next_release)],
    ]) {
      const item = node('div');
      item.append(node('dt', label), node('dd', value));
      summary.append(item);
    }
    const excluded = accounts.filter((account) => account.status === 'excluded').length;
    const disabled = accounts.filter((account) => account.disabled).length;
    counts.textContent = accounts.length
      ? `${accounts.length} tracked · ${excluded} excluded · ${disabled} disabled in CPA · Times shown in KST (Asia/Seoul)`
      : 'No accounts to show yet.';
    rows.replaceChildren(...accounts.map(accountRow));
    accountTable.hidden = !accounts.length;
    workerError.textContent = data.error || '';
    workerError.hidden = !data.error;
    snapshot.hidden = false;
  }

  function lock(text = '') {
    pending?.abort();
    pending = undefined;
    key = '';
    keyInput.value = '';
    open.disabled = false;
    keyInput.disabled = false;
    refresh.disabled = false;
    form.hidden = false;
    actions.hidden = true;
    snapshot.hidden = true;
    summary.replaceChildren();
    rows.replaceChildren();
    counts.textContent = '';
    workerError.textContent = '';
    message.textContent = text;
  }

  async function load(candidate) {
    const controller = new AbortController();
    pending = controller;
    open.disabled = true;
    keyInput.disabled = true;
    refresh.disabled = true;
    message.textContent = 'Loading status…';
    try {
      // Keep same-origin proxy session cookies, but never follow redirects with the key.
      const response = await fetch('/v0/management/plugins/quota-guard/status', {
        headers: { Authorization: `Bearer ${candidate}` },
        mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error', signal: controller.signal,
      });
      if (pending !== controller) return;
      if (response.status === 401 || response.status === 403) {
        lock('CPA denied access. Check your CPA Management Key and the management access settings, then try again.');
        keyInput.focus();
        return;
      }
      if (!response.ok) throw new Error('Status unavailable');
      const data = await response.json();
      if (pending !== controller) return;
      render(data);
      const opening = form.hidden === false;
      key = candidate;
      form.hidden = true;
      actions.hidden = false;
      refresh.disabled = false;
      if (opening) refresh.focus();
      message.textContent = 'Status loaded.';
    } catch {
      if (pending !== controller) return;
      lock('Could not load Quota Guard status. Check that CPA management and the Quota Guard plugin are enabled, then try again.');
      keyInput.focus();
    } finally {
      if (pending === controller) pending = undefined;
    }
  }

  form.addEventListener('submit', (event) => {
    event.preventDefault();
    if (pending) return;
    const candidate = keyInput.value.trim();
    keyInput.value = '';
    if (candidate) void load(candidate);
    else keyInput.focus();
  });
  refresh.addEventListener('click', () => { if (key && !pending) void load(key); });
  byID('lock').addEventListener('click', () => { lock(); keyInput.focus(); });
  window.addEventListener('pagehide', () => lock());
})();
