#!/usr/bin/env python3
"""Capture the verified 2.4.11 CAG baseline. Does not change routing or containers."""
import json
import os
from pathlib import Path

from cag_host import CAGHost
from controller import atomic_json


def main():
    os.umask(0o077)
    root = Path('/opt/cag-deploy/bluegreen/controller')
    path = root / 'config.private.json'
    if path.exists():
        raise SystemExit('Configuration already exists; refusing to replace deployment state')
    route = '/opt/1panel/www/bluegreen/main-route.conf'
    pool = '/opt/1panel/www/conf.d/cag-main-2411.conf'
    blue = '/opt/1panel/www/sites/blue.2jarvis.com/proxy/root.conf'
    green = '/opt/1panel/www/sites/green.2jarvis.com/proxy/root.conf'
    probe = '/opt/1panel/www/bluegreen/main-blue-probe.conf'
    config = dict(state_dir=str(root / 'state'), socket='/run/sub2api-deploy/control.sock', app_uid=1000,
                  route=route, pool=pool, pools=dict(blue='cag_main_2411_blue', green='cag_main_2411_green'),
                  paths=[route, pool, blue, green, probe], slot_paths=dict(blue=[blue, probe], green=[green]),
                  nginx='1Panel-openresty-NuhA', ports=list(range(18104, 18120)),
                  data='/opt/cag-deploy/bluegreen/main/shared-production/data',
                  ipv6='/opt/cag-deploy/bluegreen/main/native-ipv6',
                  assets='/opt/1panel/www/sites/green.2jarvis.com/acceptance-web',
                  access_log='/opt/1panel/www/bluegreen/main-rollout.jsonl')
    host = CAGHost(config)
    slots = {}
    for slot, port in [('blue', 18102), ('green', 18103)]:
        name = 'cag-main-2411-' + slot
        details = host.inspect(name)
        values = host.env(name)
        assert details['State']['Running'] and host.health(port)
        assert values['SUB2API_STARTUP_SLOT_CLEANUP'] == 'disabled'
        assert values['UPDATE_STRATEGY'] == 'disabled'
        assert values['SUB2API_DISABLE_BACKGROUND_JOBS'] == ('false' if slot == 'green' else 'true')
        slots[slot] = dict(name=name, port=port, version='2.4.11', background=slot == 'green', image_id=details['Image'])
    assert '    * green;\n}' in Path(route).read_text()
    config['initial'] = dict(slots=slots, green_percent=100, hashes=host.hashes())
    atomic_json(path, config)
    print('Captured current pair; no traffic or container changes')


if __name__ == '__main__': main()
