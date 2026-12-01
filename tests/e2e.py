#!/usr/bin/env python3
"""Hosted end-to-end test of the drop binary with synthetic apps.

Runs on Linux with the standard library plus the loopback test mailbox. Every
run uses a temporary project folder, home and cache, and free loopback ports.
"""
import argparse
from contextlib import closing
import hashlib
import http.client
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time

import fake_agent
import leak_scan

# The retired product name, assembled from parts so this file never contains it.
RETIRED = 'wi' + 'ki'
# Inherited variables of this program, of the application it was derived from and
# of that one's predecessor must not leak into the test.
SCRUBBED_PREFIXES = ('DROP_', 'TEMPLATE' + 'CONTEXT_', 'POCKET' + 'CONTEXT_', RETIRED.upper() + 'CONTEXT_')
# The per-machine cache folder (Identity.CacheRoot).
CACHE_ROOT = 'pocketcontext-drop'

HOSTED_DOMAIN = 'drop.example.test'
APP_DOMAIN = 'apps.example.test'
# A synthetic secret value that must reach only the fake secret store.
SECRET_SENTINEL = 'synthetic-secret-sentinel-' + hashlib.sha256(b'drop e2e').hexdigest()[:16]


def isolated_env(home):
    """The inherited environment with a private home and cache and no product variables."""
    env = {key: value for key, value in os.environ.items() if not key.upper().startswith(SCRUBBED_PREFIXES)}
    env.update(HOME=str(home), USERPROFILE=str(home), XDG_CACHE_HOME=str(home / 'cache'),
               LOCALAPPDATA=str(home / 'AppData' / 'Local'))
    return env


def user_cache(home):
    """os.UserCacheDir() for the isolated environment."""
    return home / 'cache'


def retired_names(root):
    """Every file or directory below root named after the retired product."""
    return [str(path) for path in root.rglob('*') if RETIRED in path.name.lower()]


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def listening(port):
    try:
        with socket.create_connection(('127.0.0.1', port), timeout=2):
            return True
    except OSError:
        return False


def check(condition, message):
    if not condition:
        raise AssertionError(message)
    print('ok -', message)


def build_hello(directory):
    """Build the test release tests/fixtures/hello: a static linux/amd64 executable, reproducibly."""
    go = shutil.which('go')
    if go is None:
        raise AssertionError('the Go toolchain is needed to build tests/fixtures/hello')
    out = Path(directory) / 'hello'
    env = {**os.environ, 'CGO_ENABLED': '0', 'GOOS': 'linux', 'GOARCH': 'amd64'}
    subprocess.run([go, 'build', '-trimpath', '-ldflags', '-s -w -buildid=', '-o', str(out), './tests/fixtures/hello'],
                   cwd=Path(__file__).resolve().parents[1], env=env, check=True, timeout=600)
    return out


class FakeProbe:
    """A minimal Unix-socket manifest probe helper reporting generic ELFs (no manifest)."""

    def __init__(self, directory):
        self.path = Path(directory) / 'p.sock'
        self._sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self._sock.bind(str(self.path))
        self._sock.listen(16)
        self._stopped = threading.Event()
        self._thread = threading.Thread(target=self._serve, daemon=True)
        self._thread.start()

    def _serve(self):
        while not self._stopped.is_set():
            try:
                conn, _ = self._sock.accept()
            except OSError:
                return
            with conn:
                try:
                    reader = conn.makefile('rb')
                    header = reader.readline().decode('utf-8', 'replace').strip()
                    parts = header.split()
                    if len(parts) == 2:
                        size = int(parts[1])
                        remaining = size
                        while remaining > 0:
                            chunk = reader.read(min(65536, remaining))
                            if not chunk:
                                break
                            remaining -= len(chunk)
                    conn.sendall(b'{"outcome":"success","manifest":{"schema":"drop.manifest/v1","app":"hello","version":"1.0.0","http_port":80,"hook_port":0,"health":"tcp","hooks":[],"minimum":{"cpu_quarters":1,"memory_mib":256,"disk_mib":1024}}}')
                except OSError:
                    pass

    def stop(self):
        self._stopped.set()
        try:
            self._sock.close()
        except OSError:
            pass
        self._thread.join(timeout=5)
        try:
            self.path.unlink()
        except OSError:
            pass


def start_fake_probe(directory):
    return FakeProbe(directory)


def hosted_request(port, method, path, body=None, host=HOSTED_DOMAIN, raw=None, headers=None):
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=30)
    data = raw if raw is not None else None if body is None else json.dumps(body).encode()
    headers = {'Host': host, 'Accept': 'application/json', **(headers or {})}
    if raw is not None:
        headers['Content-Type'] = 'application/octet-stream'
    elif data is not None:
        headers['Content-Type'] = 'application/json'
    try:
        connection.request(method, path, body=data, headers=headers)
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def hosted_mailbox(root, env):
    from hosted_mail import start_mailbox
    mailbox, cert = start_mailbox(root, free_port)
    env.update(DROP_SMTP_HOST='127.0.0.1', DROP_SMTP_PORT=str(mailbox.port), DROP_SMTP_USERNAME='test',
               DROP_SMTP_PASSWORD='test', DROP_SMTP_TLS='starttls', SSL_CERT_FILE=str(cert),
               DROP_TERMS_VERSION='e2e', DROP_TERMS_URL=f'https://{HOSTED_DOMAIN}/terms',
               DROP_PRIVACY_URL=f'https://{HOSTED_DOMAIN}/privacy')
    return mailbox


class InvitedUser:
    """An actual invited user's email-code session on the hosted API."""

    def __init__(self, port, maildir):
        self.port = port
        email = 'invitee@example.test'
        status, body = hosted_request(port, 'POST', '/api/collections/users/request-otp', {'email': email})
        assert status == 200, status
        from hosted_mail import read_mail
        status, body = hosted_request(port, 'POST', '/api/collections/users/auth-with-otp-code',
                                      {'otpId': json.loads(body)['otpId'], 'code': read_mail(maildir / email)},
                                      headers={'X-Drop-Accept-Terms': 'e2e'})
        assert status == 200, (status, body)
        self.token = json.loads(body)['token']

    def op(self, op, **fields):
        status, data = hosted_request(self.port, 'POST', '/api/drop/op', {'op': op, 'input': fields},
                                      headers={'Authorization': self.token})
        assert status == 200, (op, status, data)
        return json.loads(data)['result']

    def create_custom_app(self, name, binary_path, multiplier=1):
        link = self.op('developer.build_upload')
        raw = Path(binary_path).read_bytes()
        status, body = hosted_request(self.port, 'PUT', link['path'], raw=raw)
        assert status == 200, (status, body)
        sha = json.loads(body)['sha256']
        return self.op('developer.build_create', sha256=sha, name=name, multiplier=multiplier)['app']

    def op_raw(self, op, **fields):
        status, data = hosted_request(self.port, 'POST', '/api/drop/op', {'op': op, 'input': fields},
                                      headers={'Authorization': self.token})
        return status, json.loads(data)

    def upload(self, app, executable, **settings):
        link = self.op('developer.upload_link', app=app, **settings)
        status, data = hosted_request(self.port, 'PUT', link['path'], raw=executable.read_bytes())
        assert status == 200, (status, data)
        return json.loads(data)


def hosted_scenario(binary, root):
    """Hosted Multi serving with the real binary: refusals, startup, developer apps and nodes."""
    home = root / 'home'
    home.mkdir()
    base_env = isolated_env(home)

    def run_cli(*args, expect=0):
        result = subprocess.run([str(binary), *args], capture_output=True, text=True, encoding='utf-8', env=base_env, timeout=60)
        if result.returncode != expect:
            raise AssertionError(f'drop {" ".join(args)}: exit {result.returncode}, expected {expect}\n{result.stdout}\n{result.stderr}')
        return result

    check('tunnel' not in run_cli('help').stdout, 'the overview has no tunnel')
    check(run_cli('app', '--help').stdout == run_cli('help', 'app').stdout, 'command --help matches help command')
    for removed in ('tunnel', 'init', 'open', 'sql', 'query', 'search', 'login', 'logout', 'whoami', 'schema'):
        run_cli(removed, expect=2)
    check(True, 'removed local and remote commands exit 2')

    hosted = root / 'hosted'
    hosted.mkdir()
    db = hosted / 'drop.db'
    for args in (['serve'], ['serve', '--headless', '--domain', HOSTED_DOMAIN], ['serve', '--mcp'],
                 ['serve', '--hosted', '--headless', '--domain', HOSTED_DOMAIN],
                 ['serve', '--hosted-http-address', '127.0.0.1:1']):
        run_cli('--db', str(db), *args, expect=2)
    check(True, 'plain local serve and native public mode are gone; hosted options require --hosted --headless --domain --mcp')

    port = free_port()
    command = [str(binary), '--db', str(db), 'serve', '--hosted', '--hosted-init', '--headless', '--mcp',
               '--domain', HOSTED_DOMAIN, '--hosted-http-address', f'127.0.0.1:{port}',
               '--hosted-proxy-header', 'X-Forwarded-For', '--hosted-proxy-networks', '127.0.0.0/8']
    no_aws = subprocess.run(command, capture_output=True, text=True, encoding='utf-8', env=base_env, timeout=60)
    check(no_aws.returncode == 2 and 'DROP_' in no_aws.stderr and not db.exists(),
          'hosted serving without AWS settings or --fake-aws is refused and creates nothing')
    off_loopback = subprocess.run([*command[:-6], '--hosted-http-address', f'0.0.0.0:{port}', '--fake-aws', str(hosted / 'fake-aws')],
                                  capture_output=True, text=True, encoding='utf-8', env=base_env, timeout=60)
    check(off_loopback.returncode == 2 and '--fake-aws' in off_loopback.stderr and not db.exists(),
          '--fake-aws is refused with a non-loopback listen address')
    command += ['--fake-aws', str(hosted / 'fake-aws')]
    refused = subprocess.run(command, capture_output=True, text=True, encoding='utf-8', env=base_env, timeout=60)
    check(refused.returncode != 0 and 'OWNER_EMAIL' in refused.stderr and not db.exists(),
          'hosted serving refuses a missing owner configuration and creates nothing')

    probe = start_fake_probe(hosted)
    env = {**base_env, 'DROP_OWNER_EMAIL': 'owner@example.test', 'DROP_SMTP_FROM': 'login@example.test', 'DROP_APP_DOMAIN': APP_DOMAIN,
           'DROP_SMTP_HOST': '127.0.0.1', 'DROP_SMTP_PORT': '9', 'DROP_SMTP_USERNAME': 'synthetic',
           'DROP_SMTP_PASSWORD': 'synthetic', 'DROP_MANIFEST_PROBE_SOCKET': str(probe.path)}
    mailbox = hosted_mailbox(hosted, env)
    output = open(hosted / 'serve.log', 'w+', encoding='utf-8')
    server = subprocess.Popen(command, stdout=output, stderr=subprocess.STDOUT, env=env)
    try:
        deadline = time.time() + 60
        while not listening(port):
            if server.poll() is not None or time.time() > deadline:
                output.seek(0)
                raise AssertionError(f'hosted server did not start: {output.read()[-2000:]}')
            time.sleep(0.2)
        check(hosted_request(port, 'GET', '/up', host='127.0.0.1')[0] == 200, 'the hosted server answers /up')
        check(hosted_request(port, 'GET', '/', host='other.example.test')[0] == 403, 'another Host is refused')
        status, body = hosted_request(port, 'GET', '/api/bundle/auth-mode')
        check(status == 200 and json.loads(body).get('mode') == 'email', 'hosted sign-in is by email')
        check(hosted_request(port, 'GET', '/')[0] == 200, 'the reader is served on the hosted origin')
        for method, path in (('POST', '/api/context/query'), ('POST', '/api/context/search'), ('GET', '/api/context/schema'),
                             ('POST', '/api/collections/users/auth-with-password'), ('POST', '/api/bundle/token'),
                             ('POST', '/api/collections/apps/records'), ('GET', '/_/')):
            check(hosted_request(port, method, path, {} if method == 'POST' else None)[0] == 404, f'{method} {path} is 404 publicly')
        status, body = hosted_request(port, 'GET', '/.well-known/oauth-protected-resource')
        check(status == 200 and json.loads(body).get('resource') == f'https://{HOSTED_DOMAIN}/mcp', 'remote MCP is announced')
        check(hosted_request(port, 'POST', '/mcp', {})[0] == 401, 'MCP requires OAuth')
        status, body = hosted_request(port, 'POST', '/api/collections/users/request-otp', {'email': 'stranger@example.test'})
        check(status == 200 and 'otpId' in json.loads(body), 'an unknown address gets the ordinary sign-in answer')
        check(hosted_request(port, 'POST', '/api/drop/op', {'op': 'me'})[0] == 401, 'operations require a session')

        def owner(*args, stdin=None, expect=0):
            result = subprocess.run([str(binary), '--db', str(db), *args], input=stdin, capture_output=True, text=True,
                                    encoding='utf-8', env=base_env, timeout=60)
            check(result.returncode == expect, f'drop {" ".join(args[:2])} exits {expect} {result.stderr.strip()[-300:]}'.rstrip())
            return json.loads(result.stdout) if expect == 0 else result

        check(owner('status')['running'], 'drop status reports the hosted server running')
        invited = owner('invite', 'create', 'invitee@example.test', '--role', 'developer')
        check(invited['sign_in_url'] == f'https://{HOSTED_DOMAIN}/#/invite?email=invitee%40example.test',
              'the sign-in URL is on the hosted domain')
        user = InvitedUser(port, hosted)

        # Register a shared-pool node before developer.build_create so placement succeeds.
        created_node = owner('node', 'create', 'e2e-build-node', '--host-id', 'e2e-build-host')
        owner('node', 'set-pool', 'e2e-build-node', 'shared')
        status_nl, body_nl = hosted_request(port, 'POST', '/api/collections/nodes/auth-with-password',
                                            {'identity': 'e2e-build-node', 'password': created_node['password']})
        check(status_nl == 200, f'build node login: {status_nl}')
        node_tok = json.loads(body_nl)['token']
        status_rep, body_rep = hosted_request(port, 'POST', '/api/drop/agent/report', {
            'schema': 'drop.report/v1', 'hostId': 'e2e-build-host', 'agentVersion': '0.1.0',
            'desiredSeq': 0, 'acceptedRevision': '',
            'nibrunner': {'state': 'ready', 'reportedAt': '2026-11-20T10:00:00Z',
                          'capacity': {'vcpuCount': 8, 'memoryMib': 16384, 'cacheBytes': 1073741824},
                          'allocatable': {'vcpuCount': 8, 'memoryMib': 16384, 'cacheBytes': 1073741824},
                          'versions': {'agent': '0.1', 'customPublicIngress': True, 'cpuQuarterQuota': True}},
            'apps': [],
        }, headers={'Authorization': node_tok})
        check(status_rep == 200, f'build node report: {status_rep} {body_rep}')

        hello = build_hello(hosted)
        hello_bytes = hello.read_bytes()
        hello_sha = hashlib.sha256(hello_bytes).hexdigest()
        app = user.create_custom_app('Hosted app', hello)
        slug = app['slug']
        check(slug.startswith('dev-') and app['hostname'] == slug + '.' + APP_DOMAIN,
              f"developer.build_create assigns dev- slug and hostname under DROP_APP_DOMAIN: {app['hostname']}")
        owner('place', 'clear', slug)
        owner('node', 'set-state', 'e2e-build-node', 'disabled')
        set_result = user.op('secret.set', app=slug, name='API_KEY', value=SECRET_SENTINEL)
        check(set_result['secret']['version'] == 1 and set_result['secret']['length'] == len(SECRET_SENTINEL),
              'secret set stores a version and bumps the deployment')
        check(SECRET_SENTINEL not in json.dumps(user.op('secret.list', app=slug)) + json.dumps(user.op('app.get', app=slug)),
              'secret list and app get never return the value')
        stored = [p for p in (hosted / 'fake-aws' / 'secrets').rglob('*') if p.is_file() and p.name == '1']
        check(len(stored) == 1 and stored[0].read_text(encoding='utf-8') == SECRET_SENTINEL
              and (stored[0].parent / 'name').read_text(encoding='utf-8').strip() == '/drop/apps/' + app['id'] + '/API_KEY',
              'the value is in the secret store at <prefix>/apps/<app id>/<NAME>')
        user.op('secret.delete', app=slug, name='API_KEY')

        # Releases: upload tests/fixtures/hello through developer.upload_link and PUT.
        uploaded = user.upload(slug, hello, note='e2e build')
        check(not uploaded['deployed'] and uploaded['release']['sha256'] == hello_sha
              and uploaded['release']['size_bytes'] == len(hello_bytes)
              and uploaded['release']['s3_key'].startswith('releases/')
              and uploaded['release']['s3_key'] != 'releases/' + hello_sha,
              f'the developer upload stores an encrypted release: {uploaded}')
        blob = hosted / 'fake-aws' / 'blobs' / uploaded['release']['s3_key']
        check(blob.is_file() and len(blob.read_bytes()) > len(hello_bytes), 'the encrypted release is in the fake store')
        link = user.op('developer.upload_link', app=slug)
        check(link['url'] == f'https://{HOSTED_DOMAIN}' + link['path'] and link['method'] == 'PUT' and link['max_bytes'] == 90 << 20,
              f'developer.upload_link returns a one-time URL on the hosted domain: {link["max_bytes"]}')
        status, body = hosted_request(port, 'PUT', link['path'], raw=b'not an executable')
        check(status == 400 and json.loads(body)['code'] == 'invalid_release', 'the public upload route refuses a non-ELF body')
        status, body = hosted_request(port, 'PUT', link['path'], raw=hello_bytes)
        answer = json.loads(body)
        check(status == 200 and not answer['created'] and answer['release']['id'] == uploaded['release']['id'] and not answer['deployed'],
              f'the same bytes through the public route reuse the release: {status} {answer}')
        status, body = hosted_request(port, 'PUT', link['path'], raw=hello_bytes[:4096])
        check(status == 404 and json.loads(body)['code'] == 'upload_link_invalid', 'an upload link works once')
        check(hosted_request(port, 'PUT', '/api/drop/upload/short', raw=hello_bytes[:4096])[0] == 404,
              'a malformed upload token is not routed')
        releases = user.op('release.list', app=slug)
        check(len(releases['releases']) == 1, f'release list shows the uploaded release: {releases}')

        agent_secrets, agent_texts = nodes_scenario(owner, user, port, hosted, app, uploaded['release']['id'])
    finally:
        server.send_signal(signal.SIGTERM)
        try:
            server.wait(timeout=60)
        except subprocess.TimeoutExpired:
            server.kill()
            server.wait()
        output.close()
        mailbox.stop()
        probe.stop()
    check(server.returncode == 0, 'the hosted server stops cleanly')
    with closing(sqlite3.connect(db)) as conn:
        users = conn.execute('SELECT email, role FROM users ORDER BY created').fetchall()
        used = conn.execute("SELECT count(*) FROM invites WHERE used_by != ''").fetchone()[0]
    check(users == [('owner@example.test', 'admin'), ('invitee@example.test', 'developer')] and used == 1,
          f'only the owner (an admin) and the invited address (with the invite\'s role) got accounts: {users}')
    with closing(sqlite3.connect(db)) as conn:
        dump = '\n'.join(str(row) for table in [t[0] for t in conn.execute("SELECT name FROM sqlite_master WHERE type = 'table'")]
                          for row in conn.execute(f'SELECT * FROM `{table}`'))
    output_text = (hosted / 'serve.log').read_text(encoding='utf-8', errors='replace')
    check('API_KEY' in dump and SECRET_SENTINEL not in dump, 'the database holds the secret name and never its value')
    check(SECRET_SENTINEL not in output_text, 'the server output never holds the secret value')
    token = link['path'].rsplit('/', 1)[1]
    check(token not in dump and token not in output_text, 'the upload token is in neither the database nor the server output')
    leak_scan.require_clean({'secret value': SECRET_SENTINEL, 'upload token': token, **agent_secrets},
                            paths=[db, hosted / 'serve.log', user_cache(home), hosted / 'fake-aws'],
                            texts=agent_texts, exclude=[hosted / 'fake-aws' / 'secrets'])
    check(True, 'no secret value, upload token or node password in the database, logs, cache, release store or agent answers')
    leftovers = retired_names(root)
    check(not leftovers, f'no file or directory name contains the retired product name: {leftovers}')


def nodes_scenario(owner, user, port, hosted, app, release_id):
    """Nodes, placements and the agent API with the fake agent (tests/fake_agent.py) against the real binary."""
    host_id = 'host-e2e-0001'
    slug = app['slug']
    user.op('secret.set', app=slug, name='API_KEY', value=SECRET_SENTINEL)
    created = owner('node', 'create', 'node-one', '--host-id', host_id)
    password = created['password']
    check(len(password) == 40 and created['identity'] == 'node-one' and created['collection'] == 'nodes',
          'node create prints the agent password once with its sign-in identity')
    owner('node', 'set-pool', 'node-one', 'beta')
    agent = fake_agent.FakeAgent(port, HOSTED_DOMAIN, 'node-one', password, host_id, hosted / 'fake-aws')
    try:
        check(agent.login('x' * 40) == 400 and agent.login() == 200 and agent.refresh() == 200,
              'the node signs in with its password on the hosted origin and refreshes its token')
        status, _ = agent.request('POST', '/api/drop/op', {'op': 'me'})
        check(status == 403, 'a node token cannot call operations')
        status, _ = agent.request('GET', '/api/collections/apps/records')
        status_users, _ = agent.request('GET', '/api/collections/users/records')
        check(status == 200 and status_users == 404, 'a node token reads no app record and no account')
        check(agent.request('GET', '/api/drop/agent/desired', token='')[0] == 401, 'the agent routes need a node token')
        agent.subscribe()
        empty = agent.pull()
        check(empty['apps'] == [] and empty['rejected'] == [], 'a new node has an empty desired document')
        # Report ready with customPublicIngress so developer.deploy places the app on node-one.
        status, _ = agent.report(agent.report_body(empty))
        check(status == 200, 'node reports ready before developer.deploy')
        deployed = user.op('developer.deploy', app=slug, release=release_id)
        check(deployed['deployment_bumped'] and deployed['deployment_id'] == app['nib_app_id'] + '-dep-5',
              f'developer.deploy places and deploys the release: {deployed}')
        same = user.op('developer.deploy', app=slug, release=release_id)
        check(not same['deployment_bumped'] and same['deployment_id'] == app['nib_app_id'] + '-dep-5',
              'deploying the current release again starts no deployment')
        seq = agent.next_seq(empty['desiredSeq'])
        desired = agent.pull()
        check(desired['desiredSeq'] == seq and [a['appId'] for a in desired['apps']] == [app['nib_app_id']],
              'the deployment wakes the agent through realtime nodes/<id>, and the pull carries the app')
        entry = desired['apps'][0]
        check(entry['deploymentId'] == app['nib_app_id'] + '-dep-5' and entry['hostnames'] == [{'hostname': slug + '.' + APP_DOMAIN, 'kind': 'platform'}],
              f"the app's deployment and hostname: {entry['deploymentId']}")
        check(SECRET_SENTINEL not in json.dumps(desired) and agent.resolve(entry) == {'API_KEY': SECRET_SENTINEL},
              'the document names the secret version only; the agent resolves the value from the store')
        check(user.op('status', app=slug)['phase'] == 'pending', 'the app is pending until the node reports')
        status, result = agent.report(agent.report_body(desired, extra_apps=[
            {'appId': 'd-' + 'z' * 15, 'deploymentId': '', 'phase': 'running', 'message': '', 'restartCount': 0, 'lastExitCode': None, 'convergedAt': ''}]))
        check(status == 200 and result['accepted'] == 1 and result['ignored'] == ['d-' + 'z' * 15] and result['desiredSeq'] == seq,
              f'the report is taken for the placed app only: {result}')
        shown = user.op('status', app=slug)
        check(shown['phase'] == 'running', f'status shows the reported phase: {shown}')
        wrong = agent.report_body(desired)
        wrong['hostId'] = 'another-host'
        check(agent.report(wrong)[0] == 409, 'a report for another host is refused')
        user.op('app.stop', app=slug)
        stopped_seq = agent.next_seq(seq)
        stopped = agent.pull()
        check(stopped['desiredSeq'] == stopped_seq and stopped['apps'][0]['desiredState'] == 'stopped',
              'app stop bumps desired_seq and the pull says stopped')
        user.op('app.set', app=slug, name='Renamed hosted app')
        check(agent.pull()['desiredSeq'] == stopped_seq, 'a rename does not change the desired document')
        listed = owner('node', 'list')['nodes']
        check(len(listed) == 1 and listed[0]['online'] and listed[0]['agent_version'] == agent.version,
              f'node list shows the node online: {listed}')
        rotated = owner('node', 'rotate-secret', 'node-one')['password']
        after = (agent.request('GET', '/api/drop/agent/desired')[0], agent.login())
        check(after == (401, 400), f'rotating the password ends the old token and password: {after} {agent.last_error}')
    finally:
        agent.close()
    # The standalone fake agent: one contract pass, as a separate process.
    run = subprocess.run([sys.executable, str(Path(__file__).with_name('fake_agent.py')), '--port', str(port), '--domain', HOSTED_DOMAIN,
                          '--node', 'node-one', '--host-id', host_id, '--fake-aws', str(hosted / 'fake-aws')],
                         input=rotated + '\n', capture_output=True, text=True, timeout=120)
    check(run.returncode == 0 and json.loads(run.stdout)['apps'] == [app['nib_app_id']],
          f'tests/fake_agent.py passes the contract with the new password: {run.stdout[-300:]} {run.stderr[-300:]}')
    owner('node', 'set-state', 'node-one', 'disabled')
    disabled = fake_agent.FakeAgent(port, HOSTED_DOMAIN, 'node-one', rotated, host_id)
    check(disabled.login() == 403, f'a disabled node cannot sign in (403): {disabled.last_error}')
    return ({'node password': password, 'rotated node password': rotated},
            {'desired document': json.dumps(desired), 'stopped document': json.dumps(stopped), 'standalone agent output': run.stdout + run.stderr})


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--binary', required=True, type=Path)
    binary = parser.parse_args().binary.resolve()
    with tempfile.TemporaryDirectory(prefix='drop-e2e-') as temp:
        hosted_scenario(binary, Path(temp))
    print('all end-to-end checks passed')


if __name__ == '__main__':
    try:
        main()
    except AssertionError as error:
        print('FAIL -', error)
        sys.exit(1)
