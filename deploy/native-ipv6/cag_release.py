#!/usr/bin/env python3
"""CAG main-only native Ipv6 deployment; all changes have persisted evidence."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
import urllib.parse

ROOT = Path('/opt/cag-deploy/bluegreen/main')
sys.path.insert(0, str(ROOT))
import main_ingress as ingress
import release_2410 as previous
from shared_database_promote import env_of, inspect, sql, digest_state

VERSION = '2.4.10-ai2jarvis.2-ipv6'
RELEASE = ROOT / 'releases' / VERSION
PACKAGE = RELEASE / 'package'
STATE = ROOT / 'native-ipv6'
BLUE = 'cag-main-ipv6-blue'
GREEN = 'cag-main-ipv6-green'
PORTS = {BLUE: 18100, GREEN: 18101}
IMAGE = 'smallice/sub2api:' + VERSION
POOL = Path('/opt/1panel/www/conf.d/cag-main-native-ipv6.conf')
PREVIEW_BLUE = Path('/opt/1panel/www/sites/blue.2jarvis.com/proxy/root.conf')
PREVIEW_GREEN = Path('/opt/1panel/www/sites/green.2jarvis.com/proxy/root.conf')
BLUE_PROBE = Path('/opt/1panel/www/bluegreen/main-blue-probe.conf')
CLIENT = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def save(name, data):
    target = RELEASE / name
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(data, indent=2))
    target.chmod(0o600)


def command(args, name, stdin=None, stdout=None, timeout=1800):
    with (RELEASE / (name + '.private.log')).open('ab') as log:
        subprocess.run(args, stdin=stdin, stdout=stdout or log, stderr=log,
                       check=True, timeout=timeout)


def env_file(name, values):
    assert all('\n' not in str(v) for v in values.values())
    path = RELEASE / (name + '.private.env')
    path.write_text(''.join(k + '=' + str(v) + '\n' for k, v in values.items()))
    path.chmod(0o600)
    return path


def request(port, path, token=None, data=None, method=None):
    headers = {'Authorization': 'Bearer ' + token} if token else {}
    if data is not None:
        headers['Content-Type'] = 'application/json'
        data = json.dumps(data).encode()
    req = urllib.request.Request(f'http://127.0.0.1:{port}' + path, data=data,
                                 headers=headers, method=method)
    try:
        with CLIENT.open(req, timeout=25) as res:
            return res.status, res.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()


def prepare():
    RELEASE.mkdir(parents=True, exist_ok=True)
    if (RELEASE / 'prepared.json').exists():
        return
    save('protected.json', previous.protected())
    save('routing-before.json', digest_state())
    old = inspect(previous.GREEN)
    save('old-container.private.json', old)
    save('old-env.private.json', env_of(previous.GREEN))
    paths = [ingress.ROUTE, ingress.PROXY, ingress.PAYMENT, PREVIEW_BLUE, PREVIEW_GREEN, BLUE_PROBE, POOL]
    save('routes-before.private.json', {str(p): p.read_text() if p.exists() else None for p in paths})
    save('migrations-before.json', sql('SELECT filename FROM schema_migrations ORDER BY filename').splitlines())
    db_env = env_of(previous.GREEN)
    pg = db_env['DATABASE_HOST']
    user = env_of(pg)['POSTGRES_USER']
    target = RELEASE / 'business.private.dump'
    with target.with_suffix('.partial').open('wb') as out:
        args = ['docker', 'exec', pg, 'pg_dump', '-U', user, '-d', db_env['DATABASE_DBNAME'],
                '-Fc', '--compress=1', '--no-owner', '--no-privileges', '--lock-wait-timeout=5s']
        for table in ['usage_logs', 'ops_error_logs', 'ops_upstream_error_logs',
                      'request_connection_traces', 'request_connection_events', 'user_traffic_events']:
            args += ['--exclude-table-data=public.' + table]
        command(args, 'backup', stdout=out)
    target.with_suffix('.partial').rename(target)
    with target.open('rb') as src:
        command(['docker', 'exec', '-i', pg, 'pg_restore', '--list'], 'backup-list', stdin=src)
    save('prepared.json', {'backup_bytes': target.stat().st_size, 'time': time.time()})
    print('backup_validated', target.stat().st_size, flush=True)


def image():
    old = inspect(previous.GREEN)
    base = 'smallice/ipv6-runtime-base:' + old['Image'].split(':')[-1][:16]
    command(['docker', 'tag', old['Image'], base], 'image-base')
    dockerfile = PACKAGE / 'Dockerfile.runtime'
    dockerfile.write_text('FROM ' + base + '\nUSER root\n'
        'RUN apk add --no-cache iproute2 libcap && setcap cap_net_admin=ep /sbin/ip cap_net_admin=ep /usr/sbin/capsh\n'
        'COPY sub2api /app/sub2api\n'
        'LABEL org.opencontainers.image.version="' + VERSION + '"\n'
        'USER 1000:1000\nENTRYPOINT ["/app/sub2api"]\nCMD []\n')
    command(['docker', 'build', '-t', IMAGE, '-f', str(dockerfile), str(PACKAGE)], 'image')
    output = subprocess.check_output(['docker', 'run', '--rm', IMAGE, '-version'], stderr=subprocess.STDOUT, text=True)
    assert VERSION in output
    save('image.json', {'version': output.strip(), 'id': inspect(IMAGE)['Id']})
    print('image_verified', flush=True)


def native_env():
    return {'IPV6_PREFIX': '2a02:ae02:18:500:2000::/80', 'IPV6_INTERFACE': 'bond0',
            'IPV6_STATE_DIR': '/app/ipv6'}


def initialize():
    STATE.mkdir(mode=0o700, exist_ok=True)
    os.chown(STATE, 1000, 1000)
    if (STATE / 'initialized').exists():
        assert json.loads((STATE / 'state.json').read_text())['prefix'] == native_env()['IPV6_PREFIX']
        return
    command(['docker', 'run', '--rm', '--user', '1000:1000', '--read-only', '--cap-drop=ALL',
             '--env-file', str(env_file('initialize', native_env())), '-v', str(STATE) + ':/app/ipv6',
             IMAGE, '-ipv6-initialize'], 'initialize')
    print('allocation_state_initialized', flush=True)


def fixture():
    pg = 'cag-main-kedaya-rehearsal-pg'
    pe = env_of(pg)
    db = 'native_ipv6_fixture'
    exists = subprocess.check_output(['docker', 'exec', pg, 'psql', '-U', pe['POSTGRES_USER'],
        '-d', 'postgres', '-Atc', "SELECT 1 FROM pg_database WHERE datname='native_ipv6_fixture'"], text=True).strip()
    if not exists:
        command(['docker', 'exec', pg, 'createdb', '-U', pe['POSTGRES_USER'], db], 'fixture-create')
    values = {'SCOPED_ADMIN_TEST_DSN': 'host=' + pg + ' port=5432 user=' + pe['POSTGRES_USER'] +
              ' password=' + pe['POSTGRES_PASSWORD'] + ' dbname=' + db + ' sslmode=disable'}
    command(['docker', 'run', '--rm', '--network', 'cag-main-kedaya-rehearsal', '--read-only',
             '--cap-drop=ALL', '--tmpfs', '/tmp', '--env-file', str(env_file('fixture', values)),
             '--workdir', '/app/internal/repository',
             '-v', str(RELEASE / '369_native_ipv6_ownership.sql') + ':/app/migrations/369_native_ipv6_ownership.sql:ro',
             '-v', str(RELEASE / 'repository.test') + ':/repository.test:ro', '--entrypoint', '/repository.test',
             IMAGE, '-test.run', '^TestNativeIPv6DatabaseOwnership$', '-test.v'], 'database-test')
    values = {'IPV6_TEST_PREFIX': '2a02:ae02:18:500:fffe::/112', 'IPV6_TEST_INTERFACE': 'bond0'}
    command(['docker', 'run', '--rm', '--network=host', '--user=1000:1000', '--read-only',
             '--cap-drop=ALL', '--cap-add=NET_ADMIN', '--tmpfs', '/tmp',
             '--env-file', str(env_file('egress-test', values)),
             '-v', str(RELEASE / 'repository.test') + ':/repository.test:ro', '--entrypoint', '/usr/sbin/capsh',
             IMAGE, '--inh=cap_net_admin', '--shell=/bin/sh', '--', '-c',
             'exec /repository.test -test.run ^TestNativeIPv6LinuxEgress$ -test.v'], 'egress-test')
    save('fixture.json', {'database_ownership': True, 'real_ipv6_egress': True})
    print('database_and_ipv6_egress_verified', flush=True)


def migration(values, network, name, validate=False):
    values = {**values, 'DATABASE_MAX_OPEN_CONNS': '2', 'DATABASE_MAX_IDLE_CONNS': '1',
              'SUB2API_DISABLE_BACKGROUND_JOBS': 'true',
              'PGOPTIONS': '-c lock_timeout=5000 -c statement_timeout=120000'}
    command(['docker', 'run', '--rm', '--read-only', '--cap-drop=ALL', '--network', network,
             '--tmpfs', '/tmp', '--env-file', str(env_file(name, values)), IMAGE,
             '-check-migrations' if validate else '-migrate-only'], name)


def rehearse():
    if (RELEASE / 'rehearsed.json').exists():
        return
    pg = 'cag-main-kedaya-rehearsal-pg'
    pe = env_of(pg)
    db = 'native_ipv6_rehearsal'
    command(['docker', 'exec', pg, 'createdb', '-U', pe['POSTGRES_USER'], db], 'rehearsal-create')
    for name, options in [('schema', ['--schema-only']), ('metadata', ['--data-only', '-t', 'schema_migrations', '-t', 'atlas_schema_revisions'])]:
        with (RELEASE / 'business.private.dump').open('rb') as src:
            command(['docker', 'exec', '-i', pg, 'pg_restore', '-U', pe['POSTGRES_USER'], '-d', db,
                     '--no-owner', '--no-privileges', '--exit-on-error', *options], 'rehearsal-' + name, stdin=src)
    values = {**env_of(previous.GREEN), 'DATABASE_HOST': pg, 'DATABASE_USER': pe['POSTGRES_USER'],
              'DATABASE_PASSWORD': pe['POSTGRES_PASSWORD'], 'DATABASE_DBNAME': db}
    migration(values, 'cag-main-kedaya-rehearsal', 'rehearsal-apply')
    migration(values, 'cag-main-kedaya-rehearsal', 'rehearsal-check', True)
    save('rehearsed.json', {'migration': 369, 'validated': True})
    print('migration_rehearsed', flush=True)


def migrate():
    assert (RELEASE / 'rehearsed.json').exists() and (RELEASE / 'fixture.json').exists()
    migration(env_of(previous.GREEN), '1panel-network', 'production-apply')
    migration(env_of(previous.GREEN), '1panel-network', 'production-check', True)
    assert digest_state() == json.loads((RELEASE / 'routing-before.json').read_text())
    save('migrated.json', {'migration': 369, 'routing_preserved': True})
    print('production_migration_verified', flush=True)


def ready(port):
    for _ in range(90):
        try:
            if request(port, '/readyz')[0] == 200:
                return
        except OSError:
            pass
        time.sleep(.5)
    raise RuntimeError('Candidate did not become ready')


def start(name, background):
    assert (RELEASE / 'migrated.json').exists()
    old = json.loads((RELEASE / 'old-container.private.json').read_text())
    values = {**json.loads((RELEASE / 'old-env.private.json').read_text()), **native_env(),
              'DATABASE_HOST': '127.0.0.1', 'REDIS_HOST': '127.0.0.1',
              'SERVER_HOST': '127.0.0.1', 'SERVER_PORT': str(PORTS[name]),
              'SERVER_TRUSTED_PROXIES': '127.0.0.1/32,172.18.0.1/32',
              'SUB2API_DISABLE_BACKGROUND_JOBS': 'false' if background else 'true',
              'SUB2API_STARTUP_SLOT_CLEANUP': 'disabled'}
    args = ['docker', 'run', '-d', '--name', name, '--restart=unless-stopped', '--network=host',
            '--read-only', '--user=1000:1000', '--cap-drop=ALL', '--cap-add=NET_ADMIN',
            '--pids-limit=16384', '--ulimit=nofile=262144:262144', '--stop-timeout=3600',
            '--tmpfs', '/tmp:rw,nosuid,size=512m', '--env-file', str(env_file(name, values)),
            '-v', str(ROOT / 'shared-production/data') + ':/app/data:rw',
            '-v', str(STATE) + ':/app/ipv6:rw']
    for item in old['HostConfig'].get('ExtraHosts') or []:
        args += ['--add-host', item]
    # Preserve Docker DNS aliases used by account upstream URLs while on host networking.
    network = json.loads(subprocess.check_output(['docker', 'network', 'inspect', '1panel-network']))[0]
    for container in network['Containers'].values():
        address = container['IPv4Address'].split('/')[0]
        details = inspect(container['Name'])['NetworkSettings']['Networks']['1panel-network']
        for alias in sorted(set([container['Name']] + (details.get('Aliases') or []))):
            args += ['--add-host', alias + ':' + address]
    args += ['--entrypoint', '/usr/sbin/capsh', IMAGE, '--inh=cap_net_admin', '--shell=/bin/sh',
             '--', '-c', 'exec /app/sub2api']
    command(args, 'start-' + name)
    ready(PORTS[name])
    print('healthy', name, flush=True)


def candidate():
    start(BLUE, False)
    assert request(PORTS[BLUE], '/api/v1/admin/proxies/ipv6/status')[0] == 401
    save('candidate.json', {'port': PORTS[BLUE], 'health': True})


def checks():
    from verify_2410 import issue
    port = PORTS[BLUE]
    actors = json.loads(sql("SELECT json_agg(t) FROM (SELECT DISTINCT ON (role) id,email,role FROM users WHERE deleted_at IS NULL AND status='active' AND role IN ('admin','user') AND id<>1 ORDER BY role,id)t"))
    results = []
    for actor in actors:
        token = issue(actor['email'])
        code, body = request(port, '/api/v1/admin/proxies/ipv6/status', token)
        expected = 200 if actor['role'] == 'admin' else 403
        assert code == expected, 'Ipv6 authorization mismatch'
        results.append({'role': actor['role'], 'user_id': actor['id'], 'status': code})
        if expected == 200:
            status = json.loads(body)['data']
            assert status['configured'] and status['available'] and not status['policy']['auto_assign']
            assert status['prefix'] == native_env()['IPV6_PREFIX']
            assert request(port, '/api/v1/admin/users?page=1&page_size=1', token)[0] == 200
            assert request(port, '/api/v1/admin/settings', token)[0] == 200
        else:
            assert request(port, '/api/v1/admin/proxies/ipv6/settings', token, {}, 'PUT')[0] == 403
            assert request(port, '/api/v1/admin/proxies/ipv6/allocate', token, {}, 'POST')[0] == 403
        assert request(port, '/api/v1/auth/me', token)[0] == 200
    keys = json.loads(sql("SELECT coalesce(json_agg(t),'[]') FROM (SELECT k.id,k.key FROM api_keys k JOIN users u ON u.id=k.user_id JOIN groups g ON g.id=k.group_id WHERE k.deleted_at IS NULL AND k.key IS NOT NULL AND k.key<>'' AND k.status='active' AND u.deleted_at IS NULL AND u.status='active' AND u.balance>10 AND k.quota=0 AND (k.expires_at IS NULL OR k.expires_at>now()) AND g.subscription_type='standard' AND g.status='active' AND coalesce(k.ip_whitelist::text,'[]') IN ('[]','null') AND coalesce(k.ip_blacklist::text,'[]') IN ('[]','null') ORDER BY k.id DESC LIMIT 3)t"))
    assert len(keys) == 3
    for key in keys:
        assert request(port, '/v1/models', key['key'])[0] == 200
    assert request(port, '/api/v1/settings/public')[0] == 200
    assert env_of(BLUE)['SERVER_H2C_ENABLED'] == 'true'
    assert previous.protected() == json.loads((RELEASE / 'protected.json').read_text())
    save('checks.json', {'permissions': results, 'existing_api_keys': 3, 'h2c': True})
    print('authenticated_candidate_verified', flush=True)


def inventory():
    names = subprocess.check_output(['docker', 'ps', '--format', '{{.Names}}'], text=True).splitlines()
    targets = []
    for name in names:
        for key, value in env_of(name).items():
            if not any(marker in key.upper() for marker in ['URL', 'HOST', 'ENDPOINT', 'ORIGIN']):
                continue
            if any(s in value for s in ['172.18.0.5', '172.18.0.6', previous.BLUE, previous.GREEN]):
                parsed = urllib.parse.urlsplit(value if '://' in value else 'http://' + value)
                targets.append({'container': name, 'variable': key, 'host': parsed.hostname, 'port': parsed.port})
    print(json.dumps({'old_instance_dependencies': targets}), flush=True)


def publish_web(assets_only=False):
    for source in sorted((PACKAGE / 'web').rglob('*'), key=lambda p: p.name == 'index.html'):
        if not source.is_file():
            continue
        relative = source.relative_to(PACKAGE / 'web')
        if assets_only and relative.parts[0] != 'assets':
            continue
        target = previous.WEB / relative
        target.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
        temporary = target.with_name(target.name + '.ipv6-tmp')
        shutil.copyfile(source, temporary)
        temporary.chmod(0o644)
        os.replace(temporary, target)


def reload_nginx():
    command(['docker', 'exec', ingress.NGINX, 'nginx', '-t'], 'nginx-check')
    command(['docker', 'exec', ingress.NGINX, 'nginx', '-s', 'reload'], 'nginx-reload')


def route(percent, new_green=False):
    assert (RELEASE / 'checks.json').exists()
    assert 0 <= percent <= 100
    ready(PORTS[BLUE])
    if new_green:
        ready(PORTS[GREEN])
    files = [POOL, ingress.ROUTE, ingress.PROXY, ingress.PAYMENT, PREVIEW_BLUE, PREVIEW_GREEN, BLUE_PROBE]
    old = {p: p.read_text() if p.exists() else None for p in files}
    baseline = json.loads((RELEASE / 'routes-before.private.json').read_text())
    try:
        pools = 'upstream cag_main_ipv6_blue { server 127.0.0.1:18100; keepalive 1024; }\n'
        if new_green:
            pools += 'upstream cag_main_ipv6_green { server 127.0.0.1:18101; keepalive 1024; }\n'
        ingress.write(POOL, pools)
        conf = ingress.route_config(100 - percent).replace('blue cag_main;', 'blue cag_main_ipv6_blue;').replace('blue cag_main_kedaya_blue2410;', 'blue cag_main_ipv6_blue;').replace('blue 127.0.0.1:18086;', 'blue 127.0.0.1:18100;').replace('blue 172.18.0.6:8080;', 'blue 127.0.0.1:18100;')
        assert 'blue cag_main_ipv6_blue;' in conf and 'blue 127.0.0.1:18100;' in conf
        if new_green:
            conf = conf.replace('green cag_main_acceptance_green;', 'green cag_main_ipv6_green;').replace('green 172.18.0.5:8080;', 'green 127.0.0.1:18101;')
        ingress.write(ingress.ROUTE, conf)
        payment = old[ingress.PAYMENT]
        if 'allow 172.18.0.1;' not in payment:
            ingress.write(ingress.PAYMENT, payment.replace('    deny all;', '    allow 172.18.0.1;\n    deny all;'))
        ingress.write(PREVIEW_BLUE, baseline[str(PREVIEW_BLUE)].replace('cag_main_kedaya_blue2410', 'cag_main_ipv6_blue').replace('172.18.0.6:8080', '127.0.0.1:18100'))
        ingress.write(BLUE_PROBE, baseline[str(BLUE_PROBE)].replace('172.18.0.6:8080', '127.0.0.1:18100'))
        green_pool = 'cag_main_ipv6_green' if new_green else ('cag_main_ipv6_blue' if percent == 100 else 'cag_main_acceptance_green')
        green_address = '127.0.0.1:18101' if new_green else ('127.0.0.1:18100' if percent == 100 else '172.18.0.5:8080')
        ingress.write(PREVIEW_GREEN, baseline[str(PREVIEW_GREEN)].replace('cag_main_acceptance_green', green_pool).replace('172.18.0.5:8080', green_address))
        ingress.write(ingress.PROXY, baseline[str(ingress.PROXY)].replace('cag_main_acceptance_green', green_pool).replace('cag_main_kedaya_blue2410', 'cag_main_ipv6_blue'))
        publish_web(assets_only=True)
        reload_nginx()
    except Exception:
        for path, text in old.items():
            if text is None:
                path.unlink(missing_ok=True)
            else:
                ingress.write(path, text)
        reload_nginx()
        raise
    save('traffic.json', {'blue_percent': percent, 'new_green': new_green, 'time': time.time()})
    print('blue_percent', percent, 'new_green', new_green, flush=True)


def promote():
    traffic = json.loads((RELEASE / 'traffic.json').read_text())
    assert traffic['blue_percent'] == 100 and not traffic['new_green']
    existing = subprocess.run(['docker', 'inspect', GREEN], capture_output=True)
    if existing.returncode == 0:
        assert env_of(GREEN)['SUB2API_DISABLE_BACKGROUND_JOBS'] == 'true'
        sockets = subprocess.check_output(['ss', '-Htan', '( sport = :18101 )'], text=True)
        assert all(line.split()[0] in ['LISTEN', 'TIME-WAIT', 'CLOSED'] for line in sockets.splitlines())
        command(['docker', 'update', '--restart=no', GREEN], 'verification-restart')
        command(['docker', 'kill', '--signal=SIGTERM', GREEN], 'verification-stop')
        for _ in range(30):
            if not inspect(GREEN)['State']['Running']:
                break
            time.sleep(.5)
        assert not inspect(GREEN)['State']['Running']
        command(['docker', 'rename', GREEN, GREEN + '-verification'], 'verification-retain')
    for name in [previous.GREEN, previous.BLUE]:
        if not previous.stop_when_drained(name):
            raise RuntimeError('Draining; old process retained, retry promotion later')
    start(GREEN, True)
    save('promoted.json', {'background_owner': GREEN})


def final():
    traffic = json.loads((RELEASE / 'traffic.json').read_text())
    assert traffic['new_green'] and traffic['blue_percent'] == 0
    assert previous.protected() == json.loads((RELEASE / 'protected.json').read_text())
    for name, port in PORTS.items():
        ready(port)
        output = subprocess.check_output(['docker', 'exec', name, '/app/sub2api', '-version'], stderr=subprocess.STDOUT, text=True)
        assert VERSION in output
    publish_web()
    state = json.loads((ingress.ROOT / 'state.json').read_text())
    state.update({'green_percent': 100, 'release_manager': str(ROOT / 'native_ipv6_release.py'),
                  'blue_container': BLUE, 'green_container': GREEN})
    ingress.save('state.json', state)
    save('final.json', {'version': VERSION, 'green': GREEN, 'blue': BLUE, 'protected_services_unchanged': True})
    print('native_ipv6_release_verified', flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('action', choices=['inventory', 'prepare', 'image', 'initialize', 'fixture', 'rehearse', 'migrate', 'candidate', 'checks', 'route', 'promote', 'final'])
    parser.add_argument('--percent', type=int)
    parser.add_argument('--new-green', action='store_true')
    args = parser.parse_args()
    if args.action == 'route':
        route(args.percent, args.new_green)
    else:
        globals()[args.action]()
