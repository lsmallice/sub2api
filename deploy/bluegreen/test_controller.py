import copy
import io
import json
from pathlib import Path
import tarfile
import tempfile
import threading
import unittest

from controller import Controller, Rejected
from cag_host import CAGHost, extract_package


def initial():
    return dict(green_percent=100, hashes={}, slots={s: dict(name=s, port=p, version='2.4.11',
                background=s == 'green', image_id='sha256:test') for s, p in [('blue', 18102), ('green', 18103)]})


class FakeHost:
    def __init__(self):
        self.calls = []
        self.changed = False
        self.fail = False
        self.block = None

    def drift(self, state): return self.changed

    def observe(self, state):
        return {'slots': state['slots'], 'drift': self.changed}

    def route(self, state, green):
        if self.fail: raise Rejected('健康检查失败')
        self.calls.append(('route', green))
        return {}

    def check(self, *_args, **_kwargs):
        if self.fail: raise Rejected('健康检查失败')

    def prepare(self, state, tag, event):
        self.calls.append(('prepare', tag))
        if self.block: self.block.wait(5)
        if self.fail: raise RuntimeError('SECRET must not escape')
        slots = copy.deepcopy(state['slots'])
        slots['blue']['version'] = tag
        return {'slots': slots, 'candidate': 'blue'}

    def finalize(self, state, event, save):
        self.calls.append(('finalize',))
        save({'candidate': None, 'rollback': None})


class ControllerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'state.json'
        self.host = FakeHost()
        self.c = Controller(self.path, self.host, initial())
        self.counter = 0

    def request(self, action, **kw):
        self.counter += 1
        return dict(action=action, revision=self.c.snapshot()['revision'], actor_id=42,
                    request_id=f'operation-{self.counter:020}', **kw)

    def run_job(self, action, **kw):
        result = self.c.submit(self.request(action, **kw))
        self.c.worker.join(5)
        self.assertFalse(self.c.worker.is_alive())
        return result

    def test_prepare_is_zero_traffic_and_persisted(self):
        self.run_job('prepare', tag='v2.4.12')
        self.assertEqual(self.c.snapshot()['green_percent'], 100)
        self.assertEqual(self.host.calls, [('prepare', 'v2.4.12')])
        self.assertEqual(json.loads(self.path.read_text())['candidate'], 'blue')

    def test_idempotency_survives_restart_and_stale_revision(self):
        self.c.save_changes({'candidate': 'blue'})
        req = self.request('traffic', slot='blue', percent=5)
        result = self.c.submit(req); self.c.worker.join(5)
        restarted = Controller(self.path, self.host)
        self.assertEqual(restarted.submit(req), result)
        self.assertEqual(self.host.calls, [('route', 95)])
        with self.assertRaises(Rejected): restarted.submit({**req, 'percent': 25})

    def test_stale_request_and_unknown_fields_rejected(self):
        with self.assertRaises(Rejected): self.c.submit({**self.request('traffic', slot='blue', percent=5), 'revision': -1})
        with self.assertRaises(Rejected): self.c.submit(self.request('prepare', tag='v2.4.12', command='id'))
        self.assertFalse(self.host.calls)

    def test_invalid_tags_and_percent(self):
        for tag in ('latest', '../../anything', 'v1.2.3;id', '1.2.3\n'):
            with self.assertRaises(Rejected): self.c.submit(self.request('prepare', tag=tag))
        for percent in (-1, 101, 1.5, True):
            with self.assertRaises(Rejected): self.c.submit(self.request('traffic', slot='blue', percent=percent))

    def test_traffic_requires_prepared_candidate(self):
        for action in ('traffic', 'rollout'):
            with self.assertRaisesRegex(Rejected, '请先准备版本'):
                self.c.submit(self.request(action, slot='blue', percent=5, observe_seconds=30))
        self.assertFalse(self.host.calls)
        self.assertEqual(self.c.snapshot()['green_percent'], 100)

    def test_wrong_target_cannot_invert_traffic_or_start_rollout(self):
        for candidate in ('blue', 'green'):
            other = 'green' if candidate == 'blue' else 'blue'
            share = 100 if candidate == 'blue' else 0
            self.c.save_changes({'candidate': candidate, 'green_percent': share})
            for action in ('traffic', 'rollout'):
                with self.assertRaisesRegex(Rejected, '目标与本次候选实例不一致'):
                    self.c.submit(self.request(action, slot=other, percent=5, observe_seconds=30))
            self.assertEqual(self.c.snapshot()['green_percent'], share)
        self.assertFalse(self.host.calls)

    def test_green_candidate_receives_requested_share(self):
        self.c.save_changes({'candidate': 'green', 'green_percent': 0})
        self.run_job('traffic', slot='green', percent=5)
        self.assertEqual(self.c.snapshot()['green_percent'], 5)
        self.run_job('rollback')
        self.assertEqual(self.c.snapshot()['green_percent'], 0)

    def test_resume_revalidates_candidate(self):
        request = self.request('rollout', slot='green', percent=5, observe_seconds=30)
        self.c.save_changes({'candidate': 'blue', 'job': dict(action='rollout', status='paused', request=request)})
        with self.assertRaisesRegex(Rejected, '目标与本次候选实例不一致'):
            self.c.submit(self.request('resume'))
        self.assertFalse(self.host.calls)

    def test_exclusive_worker(self):
        self.host.block = threading.Event()
        self.c.submit(self.request('prepare', tag='v2.4.12'))
        try:
            with self.assertRaises(Rejected): self.c.submit(self.request('traffic', slot='blue', percent=25))
        finally:
            self.host.block.set(); self.c.worker.join(5)

    def test_drift_prevents_mutation(self):
        self.host.changed = True
        with self.assertRaises(Rejected): self.c.submit(self.request('traffic', slot='blue', percent=25))
        self.assertFalse(self.host.calls)

    def test_rollback_restores_original_share(self):
        self.c.save_changes({'candidate': 'blue'})
        self.run_job('traffic', slot='blue', percent=25)
        self.run_job('traffic', slot='blue', percent=50)
        self.run_job('rollback')
        self.assertEqual(self.c.snapshot()['green_percent'], 100)
        self.assertIsNone(self.c.snapshot()['rollback'])

    def test_failed_route_does_not_claim_success(self):
        self.c.save_changes({'candidate': 'blue'})
        self.host.fail = True
        self.run_job('traffic', slot='blue', percent=100)
        self.assertEqual(self.c.snapshot()['green_percent'], 100)
        self.assertEqual(self.c.status()['job']['status'], 'failed')

    def test_rollback_after_drain_timeout_restores_original_instance(self):
        self.c.save_changes({'green_percent': 0, 'candidate': 'blue', 'drain_source': 'green', 'rollback': {'green_percent': 100}})
        original = self.host.route
        def route(state, green):
            self.assertIsNone(state.get('drain_source'))
            return original(state, green)
        self.host.route = route
        self.run_job('rollback')
        self.assertEqual(self.c.snapshot()['green_percent'], 100)

    def test_private_error_is_not_exposed(self):
        self.host.fail = True
        self.run_job('prepare', tag='v2.4.12')
        self.assertNotIn('SECRET', json.dumps(self.c.status()))

    def test_restart_interrupts_without_replaying(self):
        state = self.c.snapshot()
        state['job'] = dict(id='test', action='prepare', status='running', stage='download', message='', actor_id=42, started_at='', updated_at='')
        self.path.write_text(json.dumps(state))
        c = Controller(self.path, self.host)
        self.assertEqual(c.status()['job']['status'], 'interrupted')
        self.assertFalse(self.host.calls)

    def test_finalize_requires_full_candidate_traffic(self):
        self.run_job('prepare', tag='v2.4.12')
        with self.assertRaises(Rejected): self.c.submit(self.request('finalize'))
        self.run_job('traffic', slot='blue', percent=100)
        self.run_job('finalize')
        self.assertIsNone(self.c.snapshot()['candidate'])

    def test_uncertain_handoff_disables_rollback_and_traffic(self):
        self.c.save_changes({'handoff': True, 'rollback': {'green_percent': 100}})
        for action in ('rollback', 'traffic'):
            with self.assertRaises(Rejected): self.c.submit(self.request(action, slot='blue', percent=100))

    def test_pause_stops_progression(self):
        self.c.save_changes({'candidate': 'blue'})
        entered, release = threading.Event(), threading.Event()
        original = self.host.route
        def route(state, green):
            entered.set()
            release.wait(5)
            return original(state, green)
        self.host.route = route
        self.c.submit(self.request('rollout', slot='blue', percent=5, observe_seconds=30))
        self.assertTrue(entered.wait(5))
        try:
            self.c.submit(self.request('pause'))
        finally:
            release.set()
        self.c.worker.join(5)
        self.assertFalse(self.c.worker.is_alive())
        self.assertEqual(self.c.status()['job']['status'], 'paused')
        self.assertLessEqual(len(self.host.calls), 1)


class PackageTests(unittest.TestCase):
    def archive(self, entries):
        directory = tempfile.TemporaryDirectory(); self.addCleanup(directory.cleanup)
        root = Path(directory.name); archive = root / 'p.tar.gz'; target = root / 'package'; target.mkdir()
        with tarfile.open(archive, 'w:gz') as tar:
            for name, kind in entries:
                entry = tarfile.TarInfo(name); entry.type = kind
                data = b'fixture'
                if kind == tarfile.REGTYPE: entry.size = len(data)
                else: entry.linkname = '/etc/passwd'
                tar.addfile(entry, io.BytesIO(data) if kind == tarfile.REGTYPE else None)
        return archive, target

    def test_only_binary_and_web_are_extracted(self):
        archive, target = self.archive([(n, tarfile.REGTYPE) for n in ['sub2api', 'web/index.html', 'web/assets/a.js', 'deploy/anything']])
        extract_package(archive, target)
        self.assertTrue((target / 'web/assets/a.js').exists())
        self.assertFalse((target / 'deploy').exists())

    def test_traversal_symlinks_duplicates_missing_web_rejected(self):
        for entries in [[('../escape', tarfile.REGTYPE)], [('web/link', tarfile.SYMTYPE)], [('sub2api', tarfile.REGTYPE)] * 2,
                        [('sub2api', tarfile.REGTYPE)]]:
            archive, target = self.archive(entries)
            with self.assertRaises(Rejected): extract_package(archive, target)


class RoutingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        route = root / 'route.conf'; pool = root / 'pool.conf'; blue = root / 'blue.conf'; green = root / 'green.conf'
        route.write_text('split_clients "$cag_main_identity" $cag_main_slot {\n    * green;\n}\nmap $cag_main_slot $cag_main_ws_address {\n blue 127.0.0.1:18102;\n green 127.0.0.1:18103;\n}\n')
        pool.write_text('upstream test_blue { server 127.0.0.1:18102; keepalive 1024; }\nupstream test_green { server 127.0.0.1:18103; keepalive 1024; }\n')
        blue.write_text('proxy_http_version 2; proxy_pass http://127.0.0.1:18102;')
        green.write_text('proxy_http_version 2; proxy_pass http://127.0.0.1:18103;')
        self.host = CAGHost(dict(state_dir=str(root), pool=str(pool), route=str(route), paths=[str(p) for p in (route, pool, blue, green)],
                                pools=dict(blue='test_blue', green='test_green'), slot_paths=dict(blue=[str(blue)], green=[str(green)]), nginx='test'))
        self.state = initial(); self.state['hashes'] = self.host.hashes()

    def test_split_endpoints_and_h2_preserved(self):
        files = self.host.render(self.state, 25)
        self.assertIn('25% green;', files[self.host.config['route']])
        self.assertIn('proxy_http_version 2;', files[self.host.config['slot_paths']['blue'][0]])

    def test_draining_moves_both_http_and_ws(self):
        self.state['drain_source'] = 'green'
        files = self.host.render(self.state, 0)
        self.assertIn('green 127.0.0.1:18102;', files[self.host.config['route']])
        self.assertIn('server 127.0.0.1:18102;', files[self.host.config['pool']])
        self.assertIn('127.0.0.1:18102', files[self.host.config['slot_paths']['green'][0]])

    def test_invalid_nginx_restores_all_files(self):
        original = {p: Path(p).read_text() for p in self.host.config['paths']}
        calls = []
        def cmd(args, **_):
            calls.append(args)
            if len(calls) == 1: raise RuntimeError('nginx rejected')
        self.host.cmd = cmd
        with self.assertRaises(Rejected): self.host.apply(self.state, self.host.render(self.state, 25))
        self.assertEqual(original, {p: Path(p).read_text() for p in original})

    def test_undo_drain_restores_preview_and_websocket_ports(self):
        self.state['drain_source'] = 'green'
        files = self.host.render(self.state, 0)
        for p, content in files.items(): Path(p).write_text(content)
        self.state['drain_source'] = None
        restored = self.host.render(self.state, 100)
        self.assertIn('green 127.0.0.1:18103;', restored[self.host.config['route']])
        self.assertIn('127.0.0.1:18103', restored[self.host.config['slot_paths']['green'][0]])


if __name__ == '__main__': unittest.main()
