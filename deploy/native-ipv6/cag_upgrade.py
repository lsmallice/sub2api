#!/usr/bin/env python3
"""Upgrade an existing native-IPv6 CAG pair without changing other services."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

ROOT = Path('/opt/cag-deploy/bluegreen/main')
sys.path.insert(0, str(ROOT))
import native_ipv6_release as base
from shared_database_promote import env_of, inspect, sql, digest_state

VERSION = '2.4.11'
OLD_BLUE, OLD_GREEN = 'cag-main-ipv6-blue', 'cag-main-ipv6-green'
base.VERSION = VERSION
base.RELEASE = ROOT / 'releases' / VERSION
base.PACKAGE = base.RELEASE / 'package'
base.BLUE, base.GREEN = 'cag-main-2411-blue', 'cag-main-2411-green'
base.PORTS = {base.BLUE: 18102, base.GREEN: 18103}
base.IMAGE = 'smallice/sub2api:' + VERSION
base.POOL = Path('/opt/1panel/www/conf.d/cag-main-2411.conf')
base.previous.BLUE, base.previous.GREEN = OLD_BLUE, OLD_GREEN
native_env = base.native_env
base.native_env = lambda: {**native_env(), 'UPDATE_STRATEGY': 'disabled'}
base.RELEASE.mkdir(parents=True, exist_ok=True)
os.umask(0o077)


def prepare():
    if (base.RELEASE / 'prepared.json').exists():
        return
    base.save('protected.json', base.previous.protected())
    base.save('routing-before.json', digest_state())
    base.save('old-container.private.json', inspect(OLD_GREEN))
    base.save('old-env.private.json', env_of(OLD_GREEN))
    paths = [base.ingress.ROUTE, base.ingress.PROXY, base.ingress.PAYMENT,
             base.PREVIEW_BLUE, base.PREVIEW_GREEN, base.BLUE_PROBE, base.POOL]
    base.save('routes-before.private.json', {str(p): p.read_text() if p.exists() else None for p in paths})
    base.save('migrations-before.json', sql('SELECT filename FROM schema_migrations ORDER BY filename').splitlines())
    pg = '1Panel-postgresql-lURE'
    target = base.RELEASE / 'business.private.dump'
    args = ['docker', 'exec', pg, 'pg_dump', '-U', env_of(pg)['POSTGRES_USER'],
            '-d', env_of(OLD_GREEN)['DATABASE_DBNAME'], '-Fc', '--compress=1',
            '--no-owner', '--no-privileges', '--lock-wait-timeout=5s']
    for table in ['usage_logs', 'ops_error_logs', 'ops_upstream_error_logs',
                  'request_connection_traces', 'request_connection_events', 'user_traffic_events']:
        args += ['--exclude-table-data=public.' + table]
    with target.with_suffix('.partial').open('wb') as out:
        base.command(args, 'backup', stdout=out)
    target.with_suffix('.partial').rename(target)
    with target.open('rb') as src:
        base.command(['docker', 'exec', '-i', pg, 'pg_restore', '--list'], 'backup-list', stdin=src)
    # The allocator's sequence must never be rewound, including during rollback.
    import fcntl
    with (base.STATE / 'lock').open('r+') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        backup = base.RELEASE / 'allocator-before'
        backup.mkdir(exist_ok=True)
        for p in base.STATE.iterdir():
            if p.is_file() and p.name != 'lock':
                shutil.copy2(p, backup / p.name)
    base.save('prepared.json', {'backup_bytes': target.stat().st_size, 'time': time.time()})
    print('backup_validated', target.stat().st_size, flush=True)


def fixture():
    pg = 'cag-main-kedaya-rehearsal-pg'
    pe = env_of(pg)
    values = {'SCOPED_ADMIN_TEST_DSN': 'host=' + pg + ' port=5432 user=' + pe['POSTGRES_USER'] +
              ' password=' + pe['POSTGRES_PASSWORD'] + ' dbname=native_ipv6_fixture sslmode=disable'}
    args = ['docker', 'run', '--rm', '--network', 'cag-main-kedaya-rehearsal', '--read-only',
            '--cap-drop=ALL', '--tmpfs', '/tmp', '--env-file', str(base.env_file('fixture', values)),
            '--workdir', '/app/internal/repository']
    for name in ['369_native_ipv6_ownership.sql', '370_native_ipv6_all_accounts.sql']:
        args += ['-v', str(base.RELEASE / name) + ':/app/migrations/' + name + ':ro']
    args += ['-v', str(base.RELEASE / 'repository.test') + ':/repository.test:ro', '--entrypoint',
             '/repository.test', base.IMAGE, '-test.run', '^TestNativeIPv6DatabaseOwnership$', '-test.v']
    base.command(args, 'database-test')
    values = {'IPV6_TEST_PREFIX': '2a02:ae02:18:500:fffe::/112', 'IPV6_TEST_INTERFACE': 'bond0'}
    base.command(['docker', 'run', '--rm', '--network=host', '--user=1000:1000', '--read-only',
                  '--cap-drop=ALL', '--cap-add=NET_ADMIN', '--tmpfs', '/tmp',
                  '--env-file', str(base.env_file('egress-test', values)),
                  '-v', str(base.RELEASE / 'repository.test') + ':/repository.test:ro',
                  '--entrypoint', '/usr/sbin/capsh', base.IMAGE, '--inh=cap_net_admin', '--shell=/bin/sh',
                  '--', '-c', 'exec /repository.test -test.run ^TestNativeIPv6LinuxEgress$ -test.v'], 'egress-test')
    base.save('fixture.json', {'database_ownership': True, 'real_ipv6_egress': True})
    print('database_and_egress_verified', flush=True)


def rehearse():
    if (base.RELEASE / 'rehearsed.json').exists():
        return
    pg = 'cag-main-kedaya-rehearsal-pg'
    pe = env_of(pg)
    db = 'release_2411_native_ipv6'
    base.command(['docker', 'exec', pg, 'createdb', '-U', pe['POSTGRES_USER'], db], 'rehearsal-create')
    for name, opts in [('schema', ['--schema-only']), ('metadata', ['--data-only', '-t', 'schema_migrations', '-t', 'atlas_schema_revisions'])]:
        with (base.RELEASE / 'business.private.dump').open('rb') as src:
            base.command(['docker', 'exec', '-i', pg, 'pg_restore', '-U', pe['POSTGRES_USER'], '-d', db,
                          '--no-owner', '--no-privileges', '--exit-on-error', *opts], 'rehearsal-' + name, stdin=src)
    values = {**env_of(OLD_GREEN), 'DATABASE_HOST': pg, 'DATABASE_PORT': '5432',
              'DATABASE_USER': pe['POSTGRES_USER'], 'DATABASE_PASSWORD': pe['POSTGRES_PASSWORD'], 'DATABASE_DBNAME': db}
    base.migration(values, 'cag-main-kedaya-rehearsal', 'rehearsal-apply')
    base.migration(values, 'cag-main-kedaya-rehearsal', 'rehearsal-check', True)
    base.save('rehearsed.json', {'migration': 370, 'validated': True})
    print('migration_rehearsed', flush=True)


def migrate():
    assert (base.RELEASE / 'rehearsed.json').exists() and (base.RELEASE / 'fixture.json').exists()
    base.migration(env_of(OLD_GREEN), 'host', 'production-apply')
    base.migration(env_of(OLD_GREEN), 'host', 'production-check', True)
    assert digest_state() == json.loads((base.RELEASE / 'routing-before.json').read_text())
    base.save('migrated.json', {'migration': 370, 'routing_preserved': True})
    print('production_migration_verified', flush=True)


def checks():
    from verify_2410 import issue
    base.previous.NETWORK = 'host'
    port = base.PORTS[base.BLUE]
    actors = json.loads(sql("SELECT json_agg(t) FROM (SELECT DISTINCT ON (role) id,email,role FROM users WHERE deleted_at IS NULL AND status='active' AND role IN ('admin','user') AND id<>1 ORDER BY role,id)t"))
    results = []
    for actor in actors:
        token = issue(actor['email'])
        code, body = base.request(port, '/api/v1/admin/proxies/ipv6/status', token)
        expected = 200 if actor['role'] == 'admin' else 403
        assert code == expected, 'Ipv6 permission mismatch'
        results.append({'role': actor['role'], 'user_id': actor['id'], 'status': code})
        if expected == 200:
            status = json.loads(body)['data']
            assert status['configured'] and status['available']
            assert status['policy']['auto_assign'] == json.loads((base.STATE / 'state.json').read_text())['policy']['auto_assign']
            for path in ['/api/v1/admin/users?page=1&page_size=1', '/api/v1/admin/settings']:
                assert base.request(port, path, token)[0] == 200
            code, body = base.request(port, '/api/v1/admin/system/check-updates?force=true', token)
            assert code == 200
            update = json.loads(body)['data']
            assert update['current_version'] == VERSION
            assert update['latest_version'] == VERSION
            assert update['release_info']['html_url'].startswith('https://github.com/lsmallice/sub2api/')
            base.save('update-source.json', {k: update.get(k) for k in ['current_version', 'latest_version', 'has_update', 'update_strategy']})
        else:
            assert base.request(port, '/api/v1/admin/proxies/ipv6/settings', token, {}, 'PUT')[0] == 403
        assert base.request(port, '/api/v1/auth/me', token)[0] == 200
    assert base.request(port, '/api/v1/admin/proxies/ipv6/status')[0] == 401
    keys = json.loads(sql("SELECT coalesce(json_agg(t),'[]') FROM (SELECT k.id,k.key FROM api_keys k JOIN users u ON u.id=k.user_id JOIN groups g ON g.id=k.group_id WHERE k.deleted_at IS NULL AND k.key<>'' AND k.status='active' AND g.deleted_at IS NULL AND g.status='active' AND u.deleted_at IS NULL AND u.status='active' AND u.balance>10 AND k.quota=0 AND (k.expires_at IS NULL OR k.expires_at>NOW()) ORDER BY k.id LIMIT 3)t"))
    for key in keys:
        assert base.request(port, '/v1/models', key['key'])[0] == 200
    assert len(keys) == 3
    base.save('checks.json', {'actors': results, 'api_keys_verified': 3})
    print('authenticated_candidate_verified', flush=True)


def route(percent, new_green=False):
    assert (base.RELEASE / 'checks.json').exists() and 0 <= percent <= 100
    base.ready(base.PORTS[base.BLUE])
    if new_green:
        base.ready(base.PORTS[base.GREEN])
    baseline = json.loads((base.RELEASE / 'routes-before.private.json').read_text())
    paths = [base.POOL, base.ingress.ROUTE, base.PREVIEW_BLUE, base.PREVIEW_GREEN, base.BLUE_PROBE, base.ingress.PROXY]
    before = {p: p.read_text() if p.exists() else None for p in paths}
    green_port = 18103 if new_green else 18101
    try:
        base.ingress.write(base.POOL, f'upstream cag_main_2411_blue {{ server 127.0.0.1:18102; keepalive 1024; }}\nupstream cag_main_2411_green {{ server 127.0.0.1:{green_port}; keepalive 1024; }}\n')
        conf = baseline[str(base.ingress.ROUTE)]
        split = '* green;' if percent == 0 else ('* blue;' if percent == 100 else f'{percent}% blue;\n    * green;')
        conf, count = re.subn(r'(split_clients "\$cag_main_identity" \$cag_main_slot \{).*?(\n\})', lambda m: m[1] + '\n    ' + split + m[2], conf, flags=re.S)
        assert count == 1
        conf = conf.replace('cag_main_ipv6_blue', 'cag_main_2411_blue').replace('cag_main_ipv6_green', 'cag_main_2411_green')
        conf = conf.replace('127.0.0.1:18100', '127.0.0.1:18102').replace('127.0.0.1:18101', f'127.0.0.1:{green_port}')
        base.ingress.write(base.ingress.ROUTE, conf)
        for path in [base.PREVIEW_BLUE, base.BLUE_PROBE]:
            base.ingress.write(path, baseline[str(path)].replace('cag_main_ipv6_blue', 'cag_main_2411_blue').replace('127.0.0.1:18100', '127.0.0.1:18102'))
        target_pool = 'cag_main_2411_green' if new_green or percent < 100 else 'cag_main_2411_blue'
        target_port = green_port if new_green or percent < 100 else 18102
        for path in [base.PREVIEW_GREEN, base.ingress.PROXY]:
            base.ingress.write(path, baseline[str(path)].replace('cag_main_ipv6_green', target_pool).replace('127.0.0.1:18101', f'127.0.0.1:{target_port}'))
        base.publish_web(assets_only=True)
        base.reload_nginx()
    except Exception:
        for p, value in before.items():
            p.unlink(missing_ok=True) if value is None else base.ingress.write(p, value)
        base.reload_nginx()
        raise
    base.save('traffic.json', {'blue_percent': percent, 'new_green': new_green, 'time': time.time()})
    print('traffic_verified', percent, new_green, flush=True)


def drained(name, port):
    if not inspect(name)['State']['Running']:
        return True
    count = sum(line.split()[0] not in ('LISTEN', 'TIME-WAIT', 'CLOSED') for line in subprocess.check_output(['ss', '-Htan', f'( sport = :{port} )'], text=True).splitlines())
    print('connections', name, count, flush=True)
    return count == 0


def promote():
    traffic = json.loads((base.RELEASE / 'traffic.json').read_text())
    assert traffic['blue_percent'] == 100 and not traffic['new_green']
    for name, port in [(OLD_BLUE, 18100), (OLD_GREEN, 18101)]:
        for _ in range(3):
            if not drained(name, port):
                raise RuntimeError('Old requests still draining; retained old process')
            time.sleep(2)
        if inspect(name)['State']['Running']:
            base.command(['docker', 'update', '--restart=no', name], 'drain-restart-' + name)
            base.command(['docker', 'kill', '--signal=SIGTERM', name], 'drain-stop-' + name)
            for _ in range(45):
                if not inspect(name)['State']['Running']:
                    break
                time.sleep(1)
            assert not inspect(name)['State']['Running'], 'Graceful shutdown still in progress'
    base.start(base.GREEN, True)
    base.save('promoted.json', {'background_owner': base.GREEN})


def final():
    base.final()
    state = json.loads((base.ingress.ROOT / 'state.json').read_text())
    state['release_manager'] = str(ROOT / 'cag_upgrade_2411.py')
    base.ingress.save('state.json', state)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('action', choices=['prepare', 'image', 'fixture', 'rehearse', 'migrate', 'candidate', 'checks', 'route', 'promote', 'final'])
    parser.add_argument('--percent', type=int, default=0)
    parser.add_argument('--new-green', action='store_true')
    args = parser.parse_args()
    if args.action == 'route':
        route(args.percent, args.new_green)
    elif args.action in globals():
        globals()[args.action]()
    else:
        getattr(base, args.action)()
