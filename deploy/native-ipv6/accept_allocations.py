"""Verify an unbound allocation across both slots without using model accounts."""
import json
import sys
import time
import uuid
import subprocess

sys.path.insert(0, '/opt/cag-deploy/bluegreen/main')
import native_ipv6_release as r
from verify_2410 import issue

actor = json.loads(r.sql("SELECT row_to_json(t) FROM (SELECT email FROM users WHERE role='admin' AND status='active' AND deleted_at IS NULL AND id<>1 ORDER BY id LIMIT 1)t"))
token = issue(actor['email'])
operation_file = r.RELEASE / 'allocation-check.json'
if operation_file.exists():
    operation = json.loads(operation_file.read_text())['operation']
else:
    operation = str(uuid.uuid4())
    r.save('allocation-check.json', {'operation': operation})
proxies = []
for port in r.PORTS.values():
    code, body = r.request(port, '/api/v1/admin/proxies/ipv6/allocate', token, {'operation': operation}, 'POST')
    assert code == 200, (code, body[:500])
    proxies.append(json.loads(body)['data'])
assert proxies[0]['id'] == proxies[1]['id'] and proxies[0]['host'] == proxies[1]['host']
proxy = proxies[0]
assert r.sql('SELECT count(*) FROM accounts WHERE deleted_at IS NULL AND proxy_id=' + str(proxy['id'])) == '0'
# This is a newly created unbound acceptance address, not an account's source.
subprocess.run(['ip', '-6', 'addr', 'del', proxy['host'] + '/128', 'dev', 'bond0'], check=True)
deadline = time.monotonic() + 12
recovered = False
while time.monotonic() < deadline:
    result = subprocess.check_output(['ip', '-j', '-6', 'addr', 'show', 'dev', 'bond0'], text=True)
    addresses = [a for device in json.loads(result) for a in device.get('addr_info', []) if a['local'] == proxy['host']]
    if addresses and not addresses[0].get('tentative') and not addresses[0].get('dadfailed'):
        recovered = True
        break
    time.sleep(.5)
assert recovered
time.sleep(6)
for port in r.PORTS.values():
    code, body = r.request(port, '/api/v1/admin/proxies/ipv6/status', token)
    status = json.loads(body)['data']
    assert code == 200 and status['available'] and status['ready'] >= 1
result = {'operation': operation, 'proxy_id': proxy['id'], 'address': proxy['host'],
          'cross_slot_idempotency': True, 'nic_recovery': True, 'bound_accounts': 0}
r.save('allocation-check.json', result)
print(json.dumps(result), flush=True)
