#!/usr/bin/env bash
# Linux integration test for a CPA v8.1 binary and a matching native plugin.
# The fixture needs Python 3 and OpenSSL; no provider access is required.
set -euo pipefail

if [[ $# != 2 && $# != 3 ]]; then
  printf 'Usage: %s CPA_BINARY PLUGIN_SO [QUOTA_GUARD_INIT]\n' "$0" >&2
  exit 2
fi

# All fixture credentials, process state, and upstream traffic are local.
exec python3 - "$@" <<'PY'
import contextlib
import datetime as dt
import http.client
import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import socketserver
import ssl
import subprocess
import sys
import tempfile
import threading
import time

CPA = Path(sys.argv[1]).resolve(strict=True)
PLUGIN = Path(sys.argv[2]).resolve(strict=True)
INIT = Path(sys.argv[3]).resolve(strict=True) if len(sys.argv) == 4 else None
# Model IDs from the v8.1.24 embedded catalogs.
MODELS = {'codex': 'gpt-5.6-luna', 'claude': 'claude-sonnet-4-6'}
HOSTS = {'chatgpt.com': 'codex', 'api.anthropic.com': 'claude'}
QUOTA_PATHS = {'codex': '/backend-api/wham/usage', 'claude': '/api/oauth/usage'}
UPSTREAM_PATHS = {'codex': '/backend-api/codex/responses', 'claude': '/v1/messages?beta=true'}
UI_KEY = 'smoke-ui-only'
PROXY_KEY = 'smoke-client-only'
CREDENTIALS = '/v8/management/credentials'
PLUGINS = '/v8/management/plugins'
PLUGIN_CONFIG = '/v8/management/config/plugins/configs/quota-guard'
LOGS = '/v8/management/observability/logs'
DASHBOARD = '/v0/management/plugins/quota-guard/dashboard'
STATUS = '/v0/management/plugins/quota-guard/status'
POLICY = '/v0/management/plugins/quota-guard/policy'
EVALUATE = '/v0/management/plugins/quota-guard/evaluate'
RESOURCE_BASE = '/v0/resource/plugins/quota-guard'
OVERVIEW = f'{RESOURCE_BASE}/overview'
FIVE_HOUR_LEAD = 15 * 60
PRIORITIES = {'manual': 30, 'late': 20, 'early': 10}


def token(provider, name):
    return f'smoke-{provider}-{name}'


def credential_stem(provider, name):
    return name if provider == 'codex' else f'{provider}-{name}'


TOKENS = {f'Bearer {token(provider, name)}': (provider, name)
          for provider in MODELS for name in PRIORITIES}


def check(condition, detail):
    if not condition:
        raise AssertionError(detail)


def utc(timestamp):
    return dt.datetime.fromtimestamp(timestamp, dt.timezone.utc).isoformat().replace('+00:00', 'Z')


def canonical_key(row):
    return f"{row['provider'].lower()}\0{row['id']}"


class Upstream(http.server.BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass

    def reply(self, payload, content_type='application/json', headers=()):
        self.send_response(200)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(payload)))
        for key, value in headers:
            self.send_header(key, str(value))
        self.end_headers()
        self.wfile.write(payload)

    def account(self, paths):
        provider, name = TOKENS.get(self.headers.get('Authorization'), (None, None))
        self.server.hits.append((self.command, self.path, name))
        if self.path != paths.get(provider) or HOSTS.get(self.headers.get('Host')) != provider:
            self.send_error(400, 'unexpected upstream fixture request')
            return None, None
        return provider, name

    def do_GET(self):
        provider, name = self.account(QUOTA_PATHS)
        if name is None:
            return
        if name in self.server.retry_after:
            self.send_response(429)
            self.send_header('Retry-After', self.server.retry_after[name])
            self.end_headers()
            return
        # When enabled, every fixture (including the manually disabled one)
        # would trigger protection if queried. No request should query manual.
        used = 95 if self.server.low_quota else 20
        reset = self.server.quota_reset or int(time.time()) + FIVE_HOUR_LEAD + 300
        if provider == 'codex':
            payload = {'rate_limit': {'primary_window': {
                'used_percent': used, 'limit_window_seconds': 18000,
                'reset_at': None if self.server.omit_reset else reset,
            }}}
        else:
            payload = {'five_hour': {'utilization': used, 'resets_at': None if self.server.omit_reset else utc(reset)}}
        self.reply(json.dumps(payload).encode())

    def do_POST(self):
        provider, name = self.account(UPSTREAM_PATHS)
        if name is None:
            return
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        # Quota headers are single-use. Requests probing the scheduler after an
        # async observation can't trigger (or accidentally extend) protection.
        headers = self.server.next_headers.pop(provider, ())
        if provider == 'codex':
            # CPA's normal Codex path only publishes usage if this event has
            # a usage payload. Both Codex HTTP executor paths consume SSE.
            event = {'type': 'response.completed', 'response': {
                'id': f'resp_{name}', 'object': 'response', 'model': MODELS[provider],
                'status': 'completed', 'output': [],
                'usage': {'input_tokens': 2, 'output_tokens': 1, 'total_tokens': 3},
            }}
            self.reply(('data: ' + json.dumps(event) + '\n\n').encode(), 'text/event-stream', headers)
        else:
            message = {'id': f'msg_{name}', 'type': 'message', 'role': 'assistant',
                       'model': MODELS[provider], 'content': [{'type': 'text', 'text': 'fixture'}],
                       'stop_reason': 'end_turn', 'stop_sequence': None,
                       'usage': {'input_tokens': 2, 'output_tokens': 1}}
            if payload.get('stream'):
                events = [
                    ('message_start', {'message': dict(message, content=[], stop_reason=None,
                                                       usage={'input_tokens': 2, 'output_tokens': 0})}),
                    ('content_block_start', {'index': 0, 'content_block': {'type': 'text', 'text': ''}}),
                    ('content_block_delta', {'index': 0, 'delta': {'type': 'text_delta', 'text': 'fixture'}}),
                    ('content_block_stop', {'index': 0}),
                    ('message_delta', {'delta': {'stop_reason': 'end_turn', 'stop_sequence': None},
                                       'usage': {'output_tokens': 1}}),
                    ('message_stop', {}),
                ]
                body = ''.join(f'event: {typ}\ndata: {json.dumps(dict(data, type=typ))}\n\n'
                               for typ, data in events)
                self.reply(body.encode(), 'text/event-stream', headers)
            else:
                self.reply(json.dumps(message).encode(), headers=headers)


class LocalConnect(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(5)
        line = self.rfile.readline(4096).split()
        # No forwarding: all other hosts (even on loopback) are rejected.
        if len(line) != 3 or line[0] != b'CONNECT' or line[1] not in self.server.authorities:
            self.wfile.write(b'HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n')
            return
        while True:
            header = self.rfile.readline(4096)
            if header == b'\r\n':
                break
            if not header:
                return
        self.wfile.write(b'HTTP/1.1 200 Connection Established\r\n\r\n')
        with self.server.tls.wrap_socket(self.request, server_side=True) as connection:
            Upstream(connection, self.client_address, self.server)


@contextlib.contextmanager
def local_upstream(work):
    cert, key = work / 'fixture.pem', work / 'fixture.key'
    subprocess.run([
        'openssl', 'req', '-new', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
        '-subj', '/CN=chatgpt.com', '-addext', 'subjectAltName=' + ','.join(f'DNS:{host}' for host in HOSTS),
        '-keyout', str(key), '-out', str(cert),
    ], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    with socketserver.ThreadingTCPServer(('127.0.0.1', 0), LocalConnect) as server:
        server.daemon_threads = True
        server.authorities = {f'{host}:443'.encode() for host in HOSTS}
        server.hits = []
        server.low_quota = False
        server.quota_reset = None
        server.retry_after = {}
        server.omit_reset = False
        server.next_headers = {}
        server.tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        server.tls.load_cert_chain(cert, key)
        server.tls.set_alpn_protocols(['http/1.1'])
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield server, cert
        finally:
            server.shutdown()
            thread.join()


def request(port, path, key=None, payload=None, method=None):
    headers = {'Authorization': f'Bearer {key}'} if key else {}
    if payload is not None:
        headers['Content-Type'] = 'application/json'
        payload = json.dumps(payload).encode()
    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=3)
    try:
        conn.request(method or ('GET' if payload is None else 'POST'), path, body=payload, headers=headers)
        response = conn.getresponse()
        return response.status, response.read()
    finally:
        conn.close()


def get_json(port, path, key=UI_KEY):
    status, body = request(port, path, key)
    check(status == 200, (path, status, body))
    return json.loads(body)


def until(description, predicate, timeout=10):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = predicate()
        if result:
            return result
        time.sleep(0.05)
    raise AssertionError(f'timed out waiting for {description}')


@contextlib.contextmanager
def run_cpa(work, proxy, cert, *, plugins, management, providers=('codex',), threshold=None,
            seed_config=False, file_logs=False, debug=False, poll_interval=60):
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        port = listener.getsockname()[1]
    # Only the management tests need the dummy UI key. The keyless routing
    # tests omit it entirely rather than just leaving it out of their requests.
    secret = f'  secret-key: "{UI_KEY}"\n' if management else ''
    threshold_config = f'      threshold_percent: {threshold}\n' if threshold is not None else ''
    timing_config = '' if seed_config else f'      poll_interval_seconds: {poll_interval}\n      request_timeout_seconds: 3\n'
    models = {MODELS[provider] for provider in providers}
    (work / 'config.yaml').write_text(f'''config-version: 8
server:
  host: 127.0.0.1
  port: {port}
  kv-store:
    disabled: true
management:
{secret}  disable-control-panel: true
observability:
  logs:
    debug: {str(debug).lower()}
    logging-to-file: {str(file_logs).lower()}
access:
  api-keys: ["{PROXY_KEY}"]
oauth:
  auth-dir: ./auths
requests:
  proxy-url: "{proxy}"
routing:
  strategy: fill-first
  retry:
    request-retry: 0
plugins:
  enabled: {str(plugins).lower()}
  dir: plugins
  configs:
    quota-guard:
      enabled: true
{threshold_config}{timing_config}''')
    if seed_config and INIT is not None:
        subprocess.run([str(INIT), str(work / 'config.yaml')], check=True, capture_output=True)
    # Do not inherit real CPA keys/storage settings, system TLS roots, or proxies.
    env = {'HOME': str(work), 'PATH': os.defpath, 'SSL_CERT_FILE': str(cert),
           'SSL_CERT_DIR': str(work / 'empty-certs'), 'HTTP_PROXY': proxy,
           'HTTPS_PROXY': proxy, 'NO_PROXY': '127.0.0.1,localhost'}
    with (work / 'cpa.log').open('ab') as log:
        process = subprocess.Popen([str(CPA), '-config', 'config.yaml', '-local-model'],
                                   cwd=work, env=env, stdout=log, stderr=subprocess.STDOUT)
    try:
        def ready():
            check(process.poll() is None, f'CPA exited with code {process.returncode}')
            try:
                status, body = request(port, '/v1/models', PROXY_KEY)
            except (ConnectionError, TimeoutError):
                return False
            return status == 200 and models <= {model['id'] for model in json.loads(body)['data']}

        until(f'CPA to serve {sorted(models)}', ready)
        yield port
    finally:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


def file_snapshot(auths):
    return {file.name: (file.read_bytes(), file.stat().st_ino,
                        file.stat().st_mtime_ns, file.stat().st_ctime_ns)
            for file in auths.glob('*.json')}


def credentials(port):
    rows = {row['name']: row for row in get_json(port, CREDENTIALS)['files']}
    check(set(rows) == {f'{name}.json' for name in PRIORITIES}, rows)
    for name, row in rows.items():
        check(row['provider'] == 'codex' and row['id'] and row['auth_index'], row)
        check(row['disabled'] is (name == 'manual.json'), row)
    return rows


def check_plugin_fields(port, *, active):
    listing = get_json(port, PLUGINS)
    entries = [entry for entry in listing['plugins'] if entry['id'] == 'quota-guard']
    check(len(entries) == 1, listing)
    entry = entries[0]
    check(listing['plugins_enabled'] is active and entry['registered'] is active
          and entry['effective_enabled'] is active, entry)
    fields = {field['name']: (field['type'], field['default']) for field in entry['config_fields']}
    expected = {
        'threshold_percent': ('integer', 20),
        'poll_interval_seconds': ('integer', 300),
        'request_timeout_seconds': ('integer', 20),
    } if active else {}
    check(fields == expected, entry)
    menus = {(menu['menu'], menu['path']) for menu in entry.get('menus') or []}
    check(menus == ({('Quota Guard', OVERVIEW)} if active else set()), entry)
    if active:
        hints = {field['name']: field['description'] for field in entry['config_fields']}
        for name, hint in {
            'threshold_percent': 'Default: 20%.',
            'poll_interval_seconds': 'Default: 300 seconds.',
            'request_timeout_seconds': 'Default: 20 seconds.',
        }.items():
            check(hints[name].startswith(hint), (name, hints[name]))


def infer(port, upstream, expected, *, provider='codex', stream=False, settle=0):
    payload = {'model': MODELS[provider], 'stream': stream}
    if provider == 'codex':
        path, prefix = '/v1/responses', 'resp'
        payload['input'] = 'smoke test'
    else:
        path, prefix = '/v1/messages', 'msg'
        payload.update(max_tokens=32, messages=[{'role': 'user', 'content': 'smoke test'}])

    def attempt():
        start = len(upstream.hits)
        status, body = request(port, path, PROXY_KEY, payload)
        hits = [hit for hit in upstream.hits[start:] if hit[0] == 'POST']
        if status == 503:
            check(b'no auth available' in body and not hits,
                  ('expected a local rejection with no upstream request', provider, status, body, hits))
            actual = None
        else:
            check(status == 200 and len(hits) == 1 and hits[0][:2] == ('POST', UPSTREAM_PATHS[provider]),
                  ('expected a successful inference with one upstream request', provider, status, body, hits))
            actual = hits[0][2]
            if stream:
                events = [json.loads(line[6:]) for line in body.splitlines()
                          if line.startswith(b'data: {')]
                if provider == 'codex':
                    ids = [event['response']['id'] for event in events if event['type'] == 'response.completed']
                else:
                    check(any(event['type'] == 'message_stop' for event in events), body)
                    ids = [event['message']['id'] for event in events if event['type'] == 'message_start']
            else:
                ids = [json.loads(body)['id']]
            check(ids == [f'{prefix}_{actual}'], ('unexpected inference response', provider, body, hits))
        if not settle:
            check(actual == expected, (f'{provider}: expected inference through {expected}', status, body, hits))
        return actual == expected

    if settle:
        # The persister may finish its atomic rename just before the worker
        # publishes the in-memory routing snapshot. Probe without quota headers.
        until(f'{provider} routing through {expected}', attempt, timeout=settle)
    else:
        attempt()


def protections(state):
    data = json.loads(state.read_text())
    check(data['version'] == 2, data)
    return data['protections']


def write_credentials(auths, proxy, provider):
    for name, priority in PRIORITIES.items():
        stem = credential_stem(provider, name)
        (auths / f'{stem}.json').write_text(json.dumps({
            'type': provider, 'email': f'{stem}@example.invalid', 'plan_type': 'plus',
            'access_token': token(provider, name), 'expired': utc(time.time() + 86400),
            'proxy_url': proxy, 'priority': priority, 'weight': 42, 'disabled': name == 'manual',
        }, sort_keys=True, separators=(',', ':')))


def run(work, upstream, cert):
    proxy = f'http://127.0.0.1:{upstream.server_address[1]}'
    for directory in ('auths', 'plugins', 'empty-certs'):
        (work / directory).mkdir()
    shutil.copyfile(PLUGIN, work / 'plugins' / 'quota-guard.so')
    write_credentials(work / 'auths', proxy, 'codex')
    original = file_snapshot(work / 'auths')
    state = work / 'plugins' / 'quota-guard-state.json'

    if INIT is not None:
        # Read the same saved config as Management Center, not just field metadata.
        with run_cpa(work, proxy, cert, plugins=True, management=True, seed_config=True) as port:
            check_plugin_fields(port, active=True)
            saved = get_json(port, PLUGIN_CONFIG)
            check(saved['enabled'] is True and saved['poll_interval_seconds'] == 300
                  and saved['request_timeout_seconds'] == 20 and saved['threshold_percent'] == 20, saved)

    # Learn CPA's actual ID/index and prove the highest-priority available
    # account normally wins. The higher-priority manual account is disabled.
    with run_cpa(work, proxy, cert, plugins=False, management=True) as port:
        check_plugin_fields(port, active=False)
        rows = credentials(port)
        infer(port, upstream, 'late')
    check(original == file_snapshot(work / 'auths'), 'baseline CPA inference changed a credential file')

    # On restart an overdue record must be pruned; the other must exclude the
    # higher priority account until its own deadline (well before the next poll).
    now = time.time()
    release_at = now + 60
    keys, saved = {}, {}
    for name, reset in [('early.json', now - 30), ('late.json', release_at)]:
        row = rows[name]
        keys[name] = canonical_key(row)
        legacy_key = ':'.join(row[field] for field in ('provider', 'id', 'auth_index'))
        saved[legacy_key] = {field: row[field] for field in ('provider', 'id', 'auth_index', 'name')}
        saved[legacy_key].update(excluded_at=utc(now - 60), release_at=utc(reset), reasons=['five_hour'])
    state.write_text(json.dumps({'version': 2, 'protections': saved}))
    with run_cpa(work, proxy, cert, plugins=True, management=False) as port:
        check(request(port, CREDENTIALS, UI_KEY)[0] == 404, 'CPA management must be disabled')
        until('the overdue record to be pruned', lambda: set(protections(state)) == {keys['late.json']})
        check(time.time() < release_at, 'missed the pre-release test window')
        infer(port, upstream, 'early')
        until('the future record to be pruned without another quota poll',
              lambda: not protections(state), timeout=90)
        check(time.time() >= release_at, 'protection was released early')
        infer(port, upstream, 'late')
    check(original == file_snapshot(work / 'auths'), 'restart/release changed a credential file')

    # Now measure actual low quota through CPA's host callbacks instead of
    # seeding protections. Enable CPA management only for observation checks.
    upstream.low_quota = True
    hits_before = len(upstream.hits)
    with run_cpa(work, proxy, cert, plugins=True, management=True) as port:
        check_plugin_fields(port, active=True)
        until('native quota polling to protect both enabled accounts',
              lambda: set(protections(state)) == set(keys.values()))
        infer(port, upstream, None, settle=2)
        current = credentials(port)
        check(all((current[name]['id'], current[name]['auth_index']) == (row['id'], row['auth_index'])
                  for name, row in rows.items()), 'CPA credential identities changed')
        for path, method in ((STATUS, 'GET'), (DASHBOARD, 'GET'), (POLICY, 'GET'),
                             (POLICY, 'PUT'), (EVALUATE, 'POST')):
            check(request(port, path, method=method)[0] == 401,
                  f'{method} {path} accepted an unauthenticated request')
            # CPA bans an IP after multiple consecutive failures; a valid
            # operator request resets the failure counter between checks.
            get_json(port, STATUS)
        for name in ('status', 'dashboard', 'policy', 'evaluate'):
            path = f'{RESOURCE_BASE}/{name}'
            check(request(port, path)[0] == 404, f'{path} must not exist as a public resource')
        code, shell = request(port, OVERVIEW)
        check(code == 200 and b'<title>Quota Guard</title>' in shell, (OVERVIEW, code))
        assets = ('app.js', 'app.css') if b'/app.js' in shell else ('overview.js',)
        for name in assets:
            path = f'{RESOURCE_BASE}/{name}'
            code, body = request(port, path)
            check(code == 200 and body, (path, code))
            check(all(row['id'].encode() not in body for row in rows.values()),
                  f'{path} exposed live account data')
        check(all(row['id'].encode() not in shell for row in rows.values()),
              'public page exposed live account data')

        def status_updated():
            status = get_json(port, STATUS)
            check(status['enabled'] and status['running'] and status['threshold_percent'] == 20
                  and not status.get('error'), status)
            by_id = {row['id']: row for row in status['accounts']}
            for name, row in rows.items():
                account = by_id[row['id']]
                manual = name == 'manual.json'
                check(account['disabled'] is manual, account)
                if account['status'] != ('manual_disabled' if manual else 'excluded'):
                    return False
            return True

        until('the dashboard status to show both exclusions and the manual disable', status_updated)
        code, body = request(port, DASHBOARD, UI_KEY)
        check(code == 200 and b'Quota Guard' in body, (code, body))

        initial = get_json(port, POLICY)
        check(initial['threshold_percent'] == 20 and not initial['rules']
              and initial['release_defaults'] == {'five_hour': 15, 'weekly': 120, 'other': 0}, initial)
        early = rows['early.json']['id']
        check(any(t['account_id'] == early and t['provider'] == 'codex' and 'five-hour' in t['window_ids']
                  for t in initial['targets']), initial)
        rules = [{'provider': 'codex', 'account_id': early, 'window_id': 'five-hour', 'threshold_percent': 1}]
        before = protections(state)
        checks_before = len(upstream.hits)
        code, body = request(port, EVALUATE, UI_KEY, {'provider': 'codex', 'account_id': early, 'rules': rules})
        check(code == 200, (code, body))
        preview = json.loads(body)
        check(preview['account']['release_at'] and not preview.get('would_exclude_until'), preview)
        check(all(w['threshold_percent'] == 1 and w['threshold_source'] == 'account_window'
                  for w in preview['windows']), preview)
        change = {'revision': initial['revision'], 'rules': rules}
        code, body = request(port, POLICY, UI_KEY, change, method='PUT')
        check(code == 200 and json.loads(body)['revision'] != initial['revision'], (code, body))
        check(request(port, POLICY, UI_KEY, change, method='PUT')[0] == 409, 'stale policy save was accepted')
        check(protections(state) == before and len(upstream.hits) == checks_before,
              'saving or previewing a policy changed exclusions or contacted upstream')
    def quota_hits_since(offset):
        return sorted(hit for hit in upstream.hits[offset:] if hit[0] == 'GET')

    codex_hits = [('GET', QUOTA_PATHS['codex'], name) for name in ('early', 'late')]
    check(quota_hits_since(hits_before) == codex_hits, 'expected one check per enabled account')
    hits_before = len(upstream.hits)
    with run_cpa(work, proxy, cert, plugins=True, management=True) as port:
        def rechecked():
            accounts = {row['id']: row for row in get_json(port, STATUS)['accounts']}
            for record in before.values():
                row = accounts.get(record['id'], {})
                checked = row.get('last_checked')
                if not checked or dt.datetime.fromisoformat(checked) <= dt.datetime.fromisoformat(record['last_checked']):
                    return False
                check(row['status'] == 'excluded', row)
            return True

        until('excluded accounts to show fresh low readings', rechecked)
        saved_policy = get_json(port, POLICY)
        check(saved_policy['rules'] == rules and protections(state) == before, (saved_policy, protections(state)))
    check(quota_hits_since(hits_before) == codex_hits, 'expected excluded accounts to be rechecked')
    (state.parent / (state.name + '.policy.json')).unlink()

    # Prove recovery on a regular poll while CPA stays running. Simulate a
    # provider-side reset that restores quota without moving the reset date.
    state.write_text(json.dumps({'version': 2, 'protections': {}}))
    upstream.quota_reset = int(time.time()) + FIVE_HOUR_LEAD + 300
    hits_before = len(upstream.hits)
    with run_cpa(work, proxy, cert, plugins=True, management=False) as port:
        check(request(port, CREDENTIALS)[0] == 404, 'CPA management must be disabled')
        def both_excluded():
            current = protections(state)
            return current if set(current) == set(keys.values()) else None

        protected = until('startup poll to exclude both accounts', both_excluded)
        infer(port, upstream, None, settle=2)
        check(quota_hits_since(hits_before) == codex_hits, 'expected one startup check per enabled account')
        upstream.low_quota = False
        until('the next scheduled poll to remove both exclusions', lambda: not protections(state), timeout=90)
        check(all(dt.datetime.now(dt.timezone.utc) < dt.datetime.fromisoformat(row['release_at'])
                  for row in protected.values()), 'scheduled expiry cannot satisfy the recovery check')
        infer(port, upstream, 'late', settle=2)
    check(quota_hits_since(hits_before) == sorted(codex_hits * 2), 'expected one startup and one recovery check per enabled account')
    upstream.quota_reset = None
    check(original == file_snapshot(work / 'auths'), 'quota polling/exclusion/recovery changed a credential file')

    # One account is still low; the other has reset while its read-only quota
    # endpoint is rate-limited for three days. Use its real inference response
    # to confirm recovery without bypassing Retry-After or rewriting auths.
    state.write_text(json.dumps({'version': 2, 'protections': protected}))
    upstream.low_quota = True
    upstream.retry_after = {'late': 3 * 86400}
    upstream.quota_reset = int(time.time()) + FIVE_HOUR_LEAD + 180
    hits_before = len(upstream.hits)
    with run_cpa(work, proxy, cert, plugins=True, management=False) as port:
        check(request(port, CREDENTIALS)[0] == 404, 'CPA management must be disabled')
        until('the rate-limited quota deadline to be saved',
              lambda: keys['late.json'] in json.loads(state.read_text()).get('poll_retries', {}))
        check(keys['late.json'] in protections(state), 'the quota 429 removed protection by itself')
        upstream.next_headers['codex'] = (
            ('X-Codex-Primary-Window-Minutes', '300'),
            ('X-Codex-Primary-Used-Percent', '0'),
            ('X-Codex-Primary-Reset-At', int(dt.datetime.fromisoformat(
                protected[keys['late.json']]['windows'][0]['reset_at']).timestamp())),
        )
        infer(port, upstream, 'late')
        until('healthy inference headers to release the rate-limited account',
              lambda: set(protections(state)) == {keys['early.json']})
        check(dt.datetime.now(dt.timezone.utc) < dt.datetime.fromisoformat(
            protected[keys['late.json']]['release_at']), 'scheduled expiry cannot satisfy the rate-limited recovery check')
        infer(port, upstream, 'late', settle=2)
    # Restart while the 429 deadline is active. The unprotected, recovered
    # account must route normally but must not contact the quota endpoint.
    check(quota_hits_since(hits_before) == codex_hits, 'recovery bypassed quota backoff')
    hits_before = len(upstream.hits)
    with run_cpa(work, proxy, cert, plugins=True, management=False) as port:
        until('startup quota check for the other account', lambda: bool(quota_hits_since(hits_before)))
        infer(port, upstream, 'late')
    check(quota_hits_since(hits_before) == [codex_hits[0]], 'restart bypassed quota backoff')
    check(original == file_snapshot(work / 'auths'), 'rate-limited recovery changed a credential file')
    upstream.quota_reset = None
    upstream.retry_after = {}

    # Start fresh with healthy quota polls for both providers. From then on
    # only inference response headers can cause new protections.
    upstream.low_quota = False
    write_credentials(work / 'auths', proxy, 'claude')
    original = file_snapshot(work / 'auths')
    state.write_text(json.dumps({'version': 2, 'protections': {}}))
    hits_before = len(upstream.hits)

    def quota_hits_since_start():
        return sorted(hit for hit in upstream.hits[hits_before:] if hit[0] == 'GET')

    startup_hits = sorted(('GET', path, name) for path in QUOTA_PATHS.values()
                          for name in ('early', 'late'))
    with run_cpa(work, proxy, cert, plugins=True, management=False, providers=MODELS,
                 threshold=35, poll_interval=180) as port:
        check(request(port, CREDENTIALS)[0] == 404, 'CPA management must be disabled')
        until('one healthy startup quota request per enabled account',
              lambda: quota_hits_since_start() == startup_hits)
        check(not protections(state), 'healthy startup polls should not exclude an account')
        for provider in MODELS:
            passive_quota(port, upstream, state, provider)
    check(quota_hits_since_start() == startup_hits,
          ('passive exclusions and release must not cause extra quota polls', quota_hits_since_start()))
    check(original == file_snapshot(work / 'auths'), 'passive quota observations changed a credential file')
    check_host_logs(work, upstream, cert)


def check_host_logs(work, upstream, cert):
    proxy = f'http://127.0.0.1:{upstream.server_address[1]}'
    state = work / 'plugins' / 'quota-guard-state.json'
    state.write_text(json.dumps({'version': 2, 'protections': {}}))
    upstream.low_quota = upstream.omit_reset = True
    for debug in (False, True):
        with run_cpa(work, proxy, cert, plugins=True, management=True, file_logs=True, debug=debug) as port:
            def checked():
                rows = get_json(port, STATUS)['accounts']
                return sum('had no provider reset time' in row.get('error', '') for row in rows) == 4

            until('quota decisions with no reset', checked)
            lines = plugin_logs(port, 'quota_check_completed')
            check(len(lines) == (4 if debug else 0), lines)
            check(all('[debug]' in line and 'decision=missing_future_reset' in line and 'windows=' in line
                      for line in lines), lines)
            if not debug:
                check(not plugin_logs(port, 'poll_completed'), 'poll summary recorded with debug off')
                check(not plugin_logs(port, 'quota_check_skipped'), 'skip diagnostics recorded with debug off')
            if debug:
                summary = until('poll summary in Logs Viewer', lambda: plugin_logs(port, 'poll_completed'))
                check(len(summary) == 1 and 'checked=4' in summary[0] and 'measured=4' in summary[0]
                      and 'skipped=2' in summary[0] and 'skipped_disabled=2' in summary[0]
                      and 'new_exclusions=0' in summary[0], summary)
                poll_id = next(part for part in summary[0].split() if part.startswith('poll_id='))
                check(all(poll_id in line for line in lines), (poll_id, lines))
                skipped = plugin_logs(port, 'quota_check_skipped')
                check(len(skipped) == 2 and all('[debug]' in line and poll_id in line and 'reason=disabled_in_cpa' in line
                                                  for line in skipped), skipped)
                upstream.next_headers['codex'] = quota_headers('codex', 95, int(time.time()) + FIVE_HOUR_LEAD + 4)
                infer(port, upstream, 'late')
                entries = until('exclusion in Logs Viewer', lambda: plugin_logs(port, 'account_excluded'))
                check(len(entries) == 1 and '[info ' in entries[0] and 'response_headers' in entries[0]
                      and 'quota-guard: Account excluded from CPA routing because remaining quota is below the threshold | auth=late.json provider=codex' in entries[0]
                      and 'example.invalid' not in entries[0] and token('codex', 'late') not in entries[0], entries)
                entries = until('expiry in Logs Viewer', lambda: plugin_logs(port, 'exclusion_expired'))
                check(len(entries) == 1 and '[info ' in entries[0] and 'release_at=' in entries[0], entries)
    upstream.low_quota = upstream.omit_reset = False


def plugin_logs(port, event):
    return [line for line in get_json(port, LOGS)['lines']
            if f'event={event}' in line and 'plugin_id=quota-guard' in line and 'quota-guard: ' in line]


def quota_headers(provider, used, reset):
    if provider == 'codex':
        return [('x-codex-primary-used-percent', used), ('x-codex-primary-window-minutes', 300),
                ('x-codex-primary-reset-at', reset)]
    return [('anthropic-ratelimit-unified-5h-utilization', used / 100),
            ('anthropic-ratelimit-unified-5h-reset', reset)]


def passive_quota(port, upstream, state, provider):
    def infer_here(expected, **kwargs):
        infer(port, upstream, expected, provider=provider, **kwargs)

    def excluded():
        return {row['name']: row for row in protections(state).values() if row['provider'] == provider}

    def check_protection(name, reset):
        record = excluded()[name]
        release = utc(reset - FIVE_HOUR_LEAD)
        check(record['release_at'] == release, record)
        check(any(window['source'] == 'response_headers' and window['remaining_percent'] == 30
                  and window['reset_at'] == utc(reset) and window['release_at'] == release
                  for window in record['windows']), record)

    late, early = (f'{credential_stem(provider, name)}.json' for name in ('late', 'early'))
    later_reset = int(time.time()) + FIVE_HOUR_LEAD + 300
    upstream.next_headers[provider] = quota_headers(provider, 65, later_reset)
    infer_here('late')  # This one response reports exactly the configured 35%.
    infer_here('late')  # The subsequent header-free request should still use late.
    check(not excluded(), (provider, 'exactly 35% remaining must not exclude', excluded()))

    short_release = int(time.time()) + 30
    short_reset = short_release + FIVE_HOUR_LEAD
    upstream.next_headers[provider] = quota_headers(provider, 70, short_reset)
    infer_here('late')
    until(f'{provider} non-streaming response to exclude {late}', lambda: set(excluded()) == {late}, timeout=15)
    # Also rules out an asynchronously applied protection from the 35% response,
    # which carried a different deadline and should never have been persisted.
    check_protection(late, short_reset)
    infer_here('early', settle=2)

    upstream.next_headers[provider] = quota_headers(provider, 70, later_reset)
    infer_here('early', stream=True)
    until(f'{provider} streaming response to exclude {early}', lambda: set(excluded()) == {late, early}, timeout=3)
    check_protection(early, later_reset)
    infer_here(None, settle=2)
    check(time.time() < short_release, (provider, 'missed the pre-release test window'))

    until(f'{provider} to remove only the short protection without another poll',
          lambda: set(excluded()) == {early}, timeout=45)
    check(short_release <= time.time() < short_reset, (provider, 'wrong early release timing'))
    upstream.next_headers[provider] = quota_headers(provider, 70, short_reset)
    infer_here('late')
    infer_here('late')  # A fresh low sample for the same cycle cannot re-exclude late.


with tempfile.TemporaryDirectory(prefix='quota-guard-smoke-') as tmp:
    work = Path(tmp)
    with local_upstream(work) as (upstream, cert):
        try:
            run(work, upstream, cert)
        except Exception:
            print(f'Local upstream requests: {upstream.hits}', file=sys.stderr)
            log = work / 'cpa.log'
            if log.exists():
                print(log.read_text(errors='replace'), file=sys.stderr)
            raise
print('CPA: visual config metadata, keyless routing, scheduled release, quota recovery with and without Retry-After, all-candidate exclusion, unchanged credentials, and authenticated dashboard passed.')
print('Codex and Claude: keyless passive quota at the configured 35% boundary, normal and streaming exclusion, and release without extra polls passed.')
PY
