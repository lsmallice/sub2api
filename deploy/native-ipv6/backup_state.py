"""Include native address ownership in the existing business backup bundle."""
import fcntl
import json
import os
from pathlib import Path
import tarfile


def include(directory, files, manifest):
    state = Path('/opt/cag-deploy/bluegreen/main/native-ipv6')
    if not state.exists():
        return
    names = ['initialized', 'state.json', 'counter.json', 'counter.guard.json']
    with (state / 'lock').open('a') as lock:
        owner = state.stat()
        os.fchown(lock.fileno(), owner.st_uid, owner.st_gid)
        fcntl.flock(lock, fcntl.LOCK_SH)
        ownership = json.loads((state / 'state.json').read_text())
        counters = [json.loads((state / name).read_text()) for name in names[2:]]
        assert all(c['prefix'] == ownership['prefix'] and c['interface'] == ownership['interface'] for c in counters)
        assert max(int(c['issued']) for c in counters) >= int(ownership['issued'])
        filename = 'native-ipv6-state.tar.gz'
        with tarfile.open(directory / filename, 'w:gz') as archive:
            for name in names:
                archive.add(state / name, arcname='native-ipv6/' + name, recursive=False)
    files.append(filename)
    manifest['native_ipv6'] = {
        'prefix': ownership['prefix'], 'interface': ownership['interface'],
        'issued': max(int(ownership['issued']), *(int(c['issued']) for c in counters)),
        'restore_note': 'Restore only to an idle prefix. Never rewind a live allocation counter.',
    }
