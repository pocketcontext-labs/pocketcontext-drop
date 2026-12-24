#!/usr/bin/env python3
"""Check the hosted default-deny surface and local-only CLI refusals.

Starts the real binary in hosted mode on loopback with --fake-aws, verifies
that anonymous requests only reach the documented public endpoints, that a
foreign Host is refused, that the server listens only on loopback, and that
removed local-only serve options and commands are refused.
"""
import argparse
import http.client
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time

HOSTED_DOMAIN = 'drop.example.test'


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def listening(port):
    try:
        with socket.create_connection(('127.0.0.1', port), timeout=1):
            return True
    except OSError:
        return False


def request(port, method, path, host=HOSTED_DOMAIN, headers=None):
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=30)
    body = b'{}' if method in ('POST', 'PUT', 'PATCH') else None
    all_headers = {'Host': host, 'Accept': 'application/json'}
    if body is not None:
        all_headers['Content-Type'] = 'application/json'
    all_headers.update(headers or {})
    try:
        connection.request(method, path, body=body, headers=all_headers)
        response = connection.getresponse()
        status = response.status
        data = response.read(65536) if path != '/api/realtime' else b''
        return status, data
    finally:
        connection.close()


def primary_address():
    """This computer's outbound address, without sending anything; None if there is none."""
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        try:
            s.connect(('192.0.2.1', 9))
        except OSError:
            return None
        address = s.getsockname()[0]
    return None if address.startswith('127.') or address == '0.0.0.0' else address


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--binary', type=Path, required=True)
    args = parser.parse_args()
    binary = args.binary.resolve()
    problems = []
    with tempfile.TemporaryDirectory(prefix='route-table-', ignore_cleanup_errors=True) as temp:
        home = Path(temp)
        project = home / 'project'
        project.mkdir()
        db = project / 'routes.db'
        fake_aws = project / 'fake-aws'
        port = free_port()
        scrubbed = ('DROP_', 'TEMPLATE' + 'CONTEXT_', 'POCKET' + 'CONTEXT_')
        env = {k: v for k, v in os.environ.items() if not k.upper().startswith(scrubbed)}
        env.update(HOME=str(home), USERPROFILE=str(home), XDG_CACHE_HOME=str(home / 'cache'),
                   LOCALAPPDATA=str(home / 'AppData' / 'Local'),
                   DROP_OWNER_EMAIL='owner@example.test')

        def run(*command, stdin=None):
            return subprocess.run([str(binary), *command], input=stdin, capture_output=True, text=True,
                                  encoding='utf-8', env=env, timeout=120)

        # Plain local serving, local-only flags, and removed commands are refused.
        for serve_args, expected in (
            ((), 'serve requires --hosted'),
            (('--mcp',), '--mcp requires --hosted'),
            (('--headless',), '--headless requires --hosted'),
            (('--domain', 'example.invalid'), '--domain requires --hosted'),
            (('--domain', 'example.invalid', '--headless'), '--domain requires --hosted'),
            (('--acme-email', 'a@example.invalid'), 'unknown option --acme-email'),
            (('--port', '9443'), 'unknown option --port'),
            (('--tcp-only',), 'unknown option --tcp-only'),
            (('--ui-dev', 'http://127.0.0.1:5173'), 'unknown option --ui-dev'),
            (('--hosted-http-address', '127.0.0.1:8100'), 'requires --hosted'),
            (('--hosted',), '--hosted requires --headless --domain HOST --mcp'),
            (('--hosted', '--headless', '--mcp', '--domain', 'https://example.invalid'), 'domain must'),
            (('--hosted', '--headless', '--mcp', '--domain', 'example.invalid', '--hosted-http-address', 'localhost:80'), 'literal IP'),
        ):
            result = run('serve', '--db', str(db), *serve_args)
            if result.returncode != 2 or expected not in result.stderr:
                problems.append(f'serve {" ".join(serve_args)}: exit {result.returncode}: {result.stderr.strip()[-200:]}')

        for removed in ('init', 'start', 'ensure-running', 'open', 'flush', 'recover', 'password',
                        'login-code', 'login', 'logout', 'whoami', 'schema', 'sql', 'query', 'search'):
            result = run(removed)
            if result.returncode != 2 or 'unknown command' not in result.stderr:
                problems.append(f'removed command {removed}: exit {result.returncode}: {result.stderr.strip()[-200:]}')

        log_file = open(project / 'serve.log', 'w+', encoding='utf-8')
        server = subprocess.Popen(
            [str(binary), '--db', str(db), 'serve', '--hosted', '--hosted-init', '--headless', '--mcp',
             '--domain', HOSTED_DOMAIN, '--hosted-http-address', f'127.0.0.1:{port}', '--fake-aws', str(fake_aws)],
            stdout=log_file, stderr=subprocess.STDOUT, env=env,
        )
        try:
            deadline = time.time() + 60
            while not listening(port):
                if server.poll() is not None or time.time() > deadline:
                    log_file.seek(0)
                    print(log_file.read()[-2000:])
                    return 1
                time.sleep(0.2)

            # Allowed public hosted endpoints.
            for method, path, host, expected in (
                ('GET', '/', HOSTED_DOMAIN, (200,)),
                ('GET', '/sw.js', HOSTED_DOMAIN, (200,)),
                ('GET', '/up', '127.0.0.1', (200,)),
                ('GET', '/api/bundle/auth-mode', HOSTED_DOMAIN, (200,)),
                ('GET', '/.well-known/oauth-protected-resource', HOSTED_DOMAIN, (200,)),
                ('GET', '/.well-known/oauth-protected-resource/mcp/dev-admin', HOSTED_DOMAIN, (200,)),
                ('GET', '/.well-known/oauth-authorization-server', HOSTED_DOMAIN, (200,)),
                ('POST', '/mcp', HOSTED_DOMAIN, (401,)),
                ('POST', '/mcp/dev-admin', HOSTED_DOMAIN, (401,)),
                ('POST', '/api/drop/op', HOSTED_DOMAIN, (401,)),
                ('GET', '/api/drop/me', HOSTED_DOMAIN, (401,)),
                ('POST', '/api/drop/webhooks/polar', HOSTED_DOMAIN, (503,)),
            ):
                status, _ = request(port, method, path, host=host)
                if status not in expected:
                    problems.append(f'{method} {path} (Host {host}): HTTP {status}, want {expected}')

            # Default-deny: local administration, SQL, search, records writes, files and superusers stay off the hosted origin.
            for method, path in (
                ('GET', '/_'), ('GET', '/_/'),
                ('GET', '/api/settings'), ('GET', '/api/logs'), ('GET', '/api/backups'), ('POST', '/api/batch'),
                ('GET', '/api/crons'), ('GET', '/api/collections'), ('POST', '/api/files/token'),
                ('POST', '/api/context/query'), ('POST', '/api/context/search'), ('GET', '/api/context/schema'),
                ('GET', '/api/context/maintenance'), ('GET', '/api/context/traces'),
                ('GET', '/api/bundle/instance'), ('POST', '/api/bundle/token'), ('POST', '/api/bundle/account'),
                ('POST', '/api/bundle/password'), ('POST', '/api/bundle/login-code'), ('POST', '/api/bundle/flush'),
                ('POST', '/api/bundle/stop'), ('POST', '/api/bundle/enable-tcp'),
                ('GET', '/api/collections/users/records'), ('POST', '/api/collections/users/auth-with-password'),
                ('POST', '/api/collections/_superusers/auth-with-password'),
                ('POST', '/api/billing/checkout'),
                ('POST', '/api/webhooks/polar'),
                ('GET', '/api/collections/apps/records'),
                ('GET', '/api/collections/invites/records'),
                ('GET', '/api/collections/events/records'),
                ('POST', '/api/collections/apps/records'), ('GET', '/api/files/users/aaaaaaaaaaaaaaa/file.txt'),
                ('POST', '/mcp/BAD'), ('POST', '/mcp/a/b'), ('GET', '/.well-known/oauth-protected-resource/mcp/BAD'),
            ):
                status, _ = request(port, method, path)
                if status != 404:
                    problems.append(f'anonymous {method} {path}: HTTP {status}, want 404')

            # A foreign Host is refused on hosted routes.
            for path in ('/', '/api/bundle/auth-mode', '/api/drop/me'):
                status, _ = request(port, 'GET', path, host='attacker.example')
                if status != 403:
                    problems.append(f'{path} answers a foreign Host with HTTP {status}')

            # The server listens on loopback only.
            address = primary_address()
            if address is not None:
                try:
                    with socket.create_connection((address, port), timeout=2):
                        problems.append(f'the server accepts connections on {address}')
                except OSError:
                    pass

            stopped = run('stop', '--db', str(db))
            if stopped.returncode != 0:
                problems.append(f'drop stop failed: {stopped.stderr}')
            server.wait(timeout=30)
        finally:
            if server.poll() is None:
                server.terminate()
                server.wait(timeout=30)
            log_file.close()
    for line in problems:
        print('FAIL -', line)
    if problems:
        return 1
    print('ok - hosted route boundary and CLI refusals match')
    return 0


if __name__ == '__main__':
    sys.exit(main())
