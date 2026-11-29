"""Read-only rollout observations; responses and credentials are never printed."""
import collections
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import time
import urllib.parse
import urllib.request

sys.path.insert(0, '/opt/cag-deploy/bluegreen/main')
import native_ipv6_release as release
from verify_main_ingress import curl

traffic = json.loads((release.RELEASE / 'traffic.json').read_text())
cohorts = {}
for index in range(100):
    cookie = hashlib.sha256(('ipv6-canary-' + str(index)).encode()).hexdigest()[:32]
    code, headers, body, protocol = curl('smallice.xyz', '/health', {'Cookie': 'cag_main_cohort=' + cookie})
    assert code == 200 and protocol == '2'
    cohorts.setdefault(headers['x-deployment-slot'], cookie)
    if len(cohorts) == 2 or traffic['blue_percent'] in [0, 100]:
        break
assert len(cohorts) == (1 if traffic['blue_percent'] in [0, 100] else 2)
checks = []
domains = json.loads((release.ingress.ROOT / 'state.json').read_text())['domains']
for domain in domains:
    for slot, cookie in cohorts.items():
        code, headers, body, protocol = curl(domain, '/health', {'Cookie': 'cag_main_cohort=' + cookie})
        assert code == 200 and protocol == '2' and headers['x-deployment-slot'] == slot
        checks.append({'domain': domain, 'slot': slot, 'health': code, 'http': protocol})
for slot, cookie in cohorts.items():
    for path, expected in [('/api/v1/settings/public', 200), ('/api/v1/auth/me', 401)]:
        assert curl('smallice.xyz', path, {'Cookie': 'cag_main_cohort=' + cookie})[0] == expected
rows = collections.defaultdict(collections.Counter)
cutoff = max(time.time() - 120, traffic['time'] + 2)
with release.ingress.LOG.open() as stream:
    for line in stream:
        try:
            row = json.loads(line)
        except ValueError:
            continue
        if row['at'] >= cutoff:
            rows[row['slot'] + ':' + row['kind']][str(row['status'])] += 1
result = {'checks': checks, 'statuses': dict(rows), 'seconds': round(time.time() - cutoff, 1)}
release.save('observation-' + str(int(time.time())) + '.json', result)
print(json.dumps(result), flush=True)
