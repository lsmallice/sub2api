#!/usr/bin/env python3
"""Root-only bootstrap acceptance; never prints tokens or account credentials."""
import argparse
import http.client
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import uuid

ROOT = Path('/opt/cag-deploy/bluegreen/controller')


class UnixHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(15)
        self.sock.connect('/run/sub2api-deploy/control.sock')


def call(path, body=None):
    connection = UnixHTTP('localhost', timeout=15)
    connection.request('POST' if body is not None else 'GET', path,
                       json.dumps(body).encode() if body is not None else None,
                       {'Content-Type': 'application/json'})
    result = connection.getresponse()
    data = json.loads(result.read())
    assert result.status in (200, 202), data
    return data


def protected():
    names = subprocess.check_output(['docker', 'ps', '--format', '{{.Names}}'], text=True).splitlines()
    result = {}
    for name in names:
        if name.startswith('cag-main-'): continue
        item = json.loads(subprocess.check_output(['docker', 'inspect', name]))[0]
        result[name] = [item['Id'], item['State']['Pid'], item['State']['StartedAt']]
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('action', choices=['baseline', 'verify', 'status', 'prepare', 'traffic', 'rollout', 'pause', 'resume', 'rollback', 'finalize'])
    parser.add_argument('--tag', default='v2.4.13')
    parser.add_argument('--slot', default='blue', choices=['blue', 'green'])
    parser.add_argument('--percent', type=int, default=5)
    args = parser.parse_args()
    os.umask(0o077)
    if args.action == 'baseline':
        path = ROOT / 'protected-before.private.json'
        assert not path.exists()
        path.write_text(json.dumps(protected()))
        print('Protected service baseline saved')
        return
    state = call('/status')
    if args.action == 'status':
        print(json.dumps({k: state[k] for k in ['revision', 'green_percent', 'slots', 'job', 'candidate', 'drift']}, ensure_ascii=False))
        return
    sys.path.insert(0, '/opt/cag-deploy/bluegreen/main')
    from shared_database_promote import sql
    if args.action == 'verify':
        from verify_2410 import issue
        from native_ipv6_release import request
        actors = json.loads(sql("SELECT json_agg(t) FROM (SELECT DISTINCT ON(role) id,email,role FROM users WHERE deleted_at IS NULL AND status='active' AND role IN ('admin','user') AND id<>1 ORDER BY role,id)t"))
        results = []
        expected_version = args.tag.removeprefix('v')
        assert any(item['version'] == expected_version for item in state['slots'].values()), 'Expected version is not running'
        for actor in actors:
            token = issue(actor['email'])
            for slot, item in state['slots'].items():
                if item['version'] != expected_version: continue
                code, body = request(item['port'], '/api/v1/admin/system/deployments', token)
                assert code == (200 if actor['role'] == 'admin' else 403), code
                if code == 200:
                    data = json.loads(body)['data']
                    assert data['configured'] and not data['drift']
                results.append(dict(slot=slot, role=actor['role'], user_id=actor['id'], status=code))
                if actor['role'] == 'user':
                    assert request(item['port'], '/api/v1/admin/system/deployments/actions', token, {}, 'POST')[0] == 403
                assert request(item['port'], '/api/v1/auth/me', token)[0] == 200
        for slot, item in state['slots'].items():
            if item['version'] != expected_version: continue
            assert request(item['port'], '/api/v1/admin/system/deployments')[0] == 401
            keys = json.loads(sql("SELECT coalesce(json_agg(t),'[]') FROM (SELECT k.key FROM api_keys k JOIN users u ON u.id=k.user_id JOIN groups g ON g.id=k.group_id WHERE k.deleted_at IS NULL AND k.key<>'' AND k.status='active' AND g.deleted_at IS NULL AND g.status='active' AND u.deleted_at IS NULL AND u.status='active' AND u.balance>10 AND k.quota=0 AND (k.expires_at IS NULL OR k.expires_at>NOW()) ORDER BY k.id LIMIT 3)t"))
            assert len(keys) == 3
            for key in keys: assert request(item['port'], '/v1/models', key['key'])[0] == 200
        baseline = json.loads((ROOT / 'protected-before.private.json').read_text())
        current = protected()
        assert all(current.get(name) == value for name, value in baseline.items())
        result = dict(actors=results, protected_services=len(baseline), existing_api_keys=3)
        (ROOT / 'accepted.json').write_text(json.dumps(result))
        print(json.dumps(result))
        return
    actor = int(sql("SELECT id FROM users WHERE role='admin' AND deleted_at IS NULL AND status='active' ORDER BY id LIMIT 1").strip())
    request_id = 'bootstrap-' + uuid.uuid4().hex
    body = dict(action=args.action, revision=state['revision'], actor_id=actor, request_id=request_id)
    if args.action == 'prepare': body['tag'] = args.tag
    if args.action in ('traffic', 'rollout'): body.update(slot=args.slot, percent=args.percent, observe_seconds=30)
    # Persist before sending, so an uncertain connection can be reconciled using
    # the same idempotency key rather than submitting another operation.
    (ROOT / (request_id + '.private.json')).write_text(json.dumps(body))
    print(json.dumps(call('/actions', body), ensure_ascii=False))


if __name__ == '__main__': main()
