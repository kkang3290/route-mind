#!/usr/bin/env python3
"""Drive owned full-mode Docker images with a disposable PostgreSQL container.

No existing database/network/container is reused. No Provider calls are made.
Requires images from the CI runtime/migration targets and postgres:16-alpine.
"""
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid


def main():
    image = os.environ.get('TEST_RUNTIME_IMAGE', 'route-mind:ci')
    migration = os.environ.get('TEST_MIGRATION_IMAGE', 'route-mind-migrate:ci')
    token = uuid.uuid4().hex
    network, database, runtime = ['rm-image-' + token[:12] + suffix for suffix in ('-net', '-pg', '-app')]
    label = 'route-mind.owner=' + token
    containers = []
    created_network = False

    def run(args, **kwargs):
        return subprocess.run(['docker', *args], check=True, capture_output=True, **kwargs)

    def owned(name):
        info = json.loads(run(['inspect', name]).stdout)[0]
        if info['Config']['Labels'].get('route-mind.owner') != token:
            raise RuntimeError('refusing cleanup without owned container evidence')
        return info

    with tempfile.TemporaryDirectory(prefix='route-mind-owned-image-') as tmp:
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        base = 'http://127.0.0.1:' + str(port)
        admin = 'packaging-admin-' + uuid.uuid4().hex + uuid.uuid4().hex
        config = Path(tmp) / 'gateway.yaml'
        config.write_text('''app:
  mode: full
server:
  address: 0.0.0.0:8000
principals:
  - id: packaging-test
    key_env: PACKAGING_KEY
    models: [small]
    providers: [mock]
providers:
  - id: mock
    format: openai
    base_url: http://127.0.0.1:18081/v1
    key_env: MOCK_KEY
    allow_http: true
models:
  - {id: small, provider: mock, upstream: mock-small, max_input_bytes: 4096, max_output_tokens: 1024}
agent:
  decision_model: small
  models: [small]
  providers: [mock]
database:
  url_env: DATABASE_URL
  schema: public
  allow_insecure: true
admin:
  enabled: true
  origin: ''' + base + '''
  key_env: PACKAGING_ADMIN
  allow_insecure_local: true
''')
        config.chmod(0o644)  # Environment references only; no credentials in file.
        dsn = 'postgres://postgres:container-disposable-only@db:5432/route_mind_test?sslmode=disable'
        environment = ['-e', 'DATABASE_URL=' + dsn, '-e', 'PACKAGING_KEY=container-inference-disposable',
                       '-e', 'MOCK_KEY=local-mock-only', '-e', 'PACKAGING_ADMIN=' + admin, '-e', 'APP_ENV=development']
        mount = ['-v', str(config) + ':/app/fixture.yaml:ro']
        try:
            run(['network', 'create', '--label', label, network]); created_network = True
            run(['run', '-d', '--name', database, '--label', label, '--network', network, '--network-alias', 'db',
                 '-e', 'POSTGRES_DB=route_mind_test', '-e', 'POSTGRES_PASSWORD=container-disposable-only', 'postgres:16-alpine'])
            containers.append(database)
            deadline = time.monotonic() + 30
            while True:
                # The image's temporary initialization server accepts Unix sockets
                # before database creation/restart. Only the final server opens TCP.
                ready = subprocess.run(['docker', 'exec', database, 'pg_isready', '-h', '127.0.0.1', '-U', 'postgres', '-d', 'route_mind_test'], capture_output=True)
                if ready.returncode == 0:
                    break
                if time.monotonic() > deadline:
                    raise AssertionError('owned PostgreSQL readiness timeout')
                time.sleep(.2)
            run(['run', '--rm', '--label', label, '--network', network, '-e', 'MIGRATION_DATABASE_URL=' + dsn, migration, 'up'])
            run(['run', '--rm', '--label', label, '--network', network, *environment, *mount, image, 'bootstrap', '-conf', '/app/fixture.yaml'])
            run(['run', '-d', '--name', runtime, '--label', label, '--network', network,
                 '-p', '127.0.0.1:' + str(port) + ':8000', *environment, *mount, image, 'serve', '-conf', '/app/fixture.yaml'])
            containers.append(runtime)
            info = owned(runtime)
            assert info['Config']['User'] in ('nonroot', '65532', '65532:65532'), 'runtime must be nonroot'

            def fetch(path, key=False):
                headers = {'Authorization': 'Bearer container-inference-disposable'} if key else {}
                try:
                    with urllib.request.urlopen(urllib.request.Request(base + path, headers=headers), timeout=3) as response:
                        return response.status, response.read(), response.headers
                except urllib.error.HTTPError as error:
                    return error.code, error.read(), error.headers

            deadline = time.monotonic() + 20
            while True:
                try:
                    if fetch('/readyz')[0] == 200:
                        break
                except OSError:
                    pass
                if time.monotonic() > deadline:
                    raise AssertionError('container readiness timeout')
                time.sleep(.1)
            code, html, headers = fetch('/admin/')
            assert code == 200 and b'<div id="root">' in html
            assert "script-src 'self'" in headers['Content-Security-Policy']
            asset = re.search(rb'src="([^"]+\.js)"', html).group(1).decode()
            code, javascript, _ = fetch(asset)
            assert code == 200 and all(value not in javascript for value in (admin.encode(), b'container-inference-disposable', b'local-mock-only'))
            assert fetch('/v1/models', True)[0] == 200
            # Admin APIs retain JSON authentication semantics instead of SPA HTML.
            code, body, headers = fetch('/admin/api/v1/state')
            assert code == 401 and headers['Content-Type'].startswith('application/json') and b'<html' not in body
            run(['run', '--rm', '--label', label, migration, 'verify'])
            print(json.dumps({'mode': 'full', 'runtime_user': info['Config']['User'], 'embedded_admin_assets': 'passed',
                              'api_not_spa': 'passed', 'managed_models': 'passed', 'migration_and_bootstrap_images': 'passed',
                              'paid_provider_calls': 0}))
        except BaseException:
            for name in containers:
                owned(name)
                subprocess.run(['docker', 'logs', '--tail', '25', name], check=False)
            raise
        finally:
            cleanup_errors = []
            for name in reversed(containers):
                try:
                    owned(name)
                    run(['rm', '-f', name])
                except BaseException as exc:
                    cleanup_errors.append(f'{name}: {exc}')
            if created_network:
                try:
                    evidence = json.loads(run(['network', 'inspect', network]).stdout)[0]
                    if evidence['Labels'].get('route-mind.owner') != token:
                        raise RuntimeError('refusing network cleanup without ownership')
                    run(['network', 'rm', network])
                except BaseException as exc:
                    cleanup_errors.append(f'{network}: {exc}')
            if cleanup_errors:
                raise RuntimeError('cleanup failures: ' + '; '.join(cleanup_errors))


if __name__ == '__main__':
    main()
