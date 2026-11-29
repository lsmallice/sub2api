#!/usr/bin/env python3
"""Restricted, durable blue/green control plane. No TCP listener or shell API."""
import copy
import datetime
import fcntl
import hashlib
import http.server
import json
import os
from pathlib import Path
import re
import socket
import socketserver
import struct
import threading
import time


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def atomic_json(path, value):
    temporary = path.with_suffix('.tmp')
    with temporary.open('w') as out:
        json.dump(value, out, ensure_ascii=False, indent=2)
        out.flush()
        os.fsync(out.fileno())
    os.chmod(temporary, 0o600)
    os.replace(temporary, path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


class Rejected(Exception):
    def __init__(self, message, status=409):
        super().__init__(message)
        self.status = status


class Controller:
    def __init__(self, path, host, initial=None):
        self.path, self.host = Path(path), host
        self.lock = threading.RLock()
        self.worker = None
        self.wake = threading.Event()
        self.state = json.loads(self.path.read_text()) if self.path.exists() else copy.deepcopy(initial)
        if not self.state:
            raise Rejected('需要先由运维初始化蓝绿实例清单')
        self.state.setdefault('revision', 0)
        self.state.setdefault('history', [])
        self.state.setdefault('requests', {})
        self.state.setdefault('job', None)
        self.state.setdefault('candidate', None)
        self.state.setdefault('rollback', None)
        self.state.setdefault('retired', [])
        if self.state['job'] and self.state['job']['status'] in ('queued', 'running'):
            self.state['job'].update(status='interrupted', message='控制器重启，未自动重放操作；请核对当前实例与入口', updated_at=now())
        self.persist()

    def persist(self):
        self.state['revision'] += 1
        atomic_json(self.path, self.state)

    def snapshot(self):
        with self.lock:
            return copy.deepcopy(self.state)

    def status(self):
        state = self.snapshot()
        observed = self.host.observe(state)
        job = state['job']
        return dict(configured=True, revision=state['revision'], observed_at=now(),
                    green_percent=state['green_percent'], slots=observed['slots'], drift=observed['drift'],
                    candidate=state['candidate'], job=self.public_job(job),
                    history=[self.public_job(j) for j in state['history'][-50:][::-1]],
                    can_rollback=bool(state['rollback']) and not state.get('handoff'),
                    can_finalize=bool(state['candidate']) and self.share(state, state['candidate']) == 100)

    @staticmethod
    def public_job(job):
        if not job:
            return None
        return {k: job[k] for k in ('id', 'action', 'status', 'stage', 'message', 'actor_id', 'started_at', 'updated_at')}

    @staticmethod
    def share(state, slot):
        return state['green_percent'] if slot == 'green' else 100 - state['green_percent']

    def submit(self, request):
        allowed = {'action', 'revision', 'request_id', 'tag', 'slot', 'percent', 'observe_seconds', 'actor_id'}
        if not isinstance(request, dict) or set(request) - allowed:
            raise Rejected('无效参数', 400)
        rid, actor = request.get('request_id', ''), request.get('actor_id')
        if not re.fullmatch(r'[a-zA-Z0-9-]{16,80}', rid) or type(actor) is not int or actor <= 0:
            raise Rejected('无效的操作标识或管理员', 400)
        fingerprint = hashlib.sha256(json.dumps(request, sort_keys=True).encode()).hexdigest()
        key = str(actor) + ':' + rid
        with self.lock:
            existing = self.state['requests'].get(key)
            if existing:
                if existing['fingerprint'] != fingerprint:
                    raise Rejected('幂等标识已用于其他操作')
                return existing['result']
            if request.get('revision') != self.state['revision']:
                raise Rejected('状态已变化，请刷新后重新确认')
            action = request.get('action')
            if action not in ('prepare', 'traffic', 'rollout', 'pause', 'resume', 'rollback', 'finalize'):
                raise Rejected('不支持的操作', 400)
            live = bool(self.worker and self.worker.is_alive())
            if action == 'pause':
                if not live or self.state['job']['action'] != 'rollout':
                    raise Rejected('当前没有运行中的灰度任务')
                self.state['job'].update(pause_requested=True)
                self.wake.set()
                self.event('pausing', '正在暂停灰度，当前切流完成后停止推进')
                return self.remember(key, fingerprint, self.public_job(self.state['job']))
            if live:
                raise Rejected('已有发布操作正在执行')
            if action == 'resume':
                job = self.state['job']
                if not job or job['action'] != 'rollout' or job['status'] != 'paused':
                    raise Rejected('没有可继续的灰度任务')
                request = {**job['request'], 'actor_id': actor, 'request_id': rid, 'revision': request['revision']}
                action = 'rollout'
            if self.host.drift(self.state):
                raise Rejected('入口配置发生外部变更，拒绝覆盖；请由运维核对')
            if action == 'prepare':
                if not re.fullmatch(r'v?\d+\.\d+\.\d+', request.get('tag', '')):
                    raise Rejected('只支持正式数字版本', 400)
                if self.state['green_percent'] not in (0, 100) or (self.state['candidate'] and self.share(self.state, self.state['candidate']) != 0):
                    raise Rejected('请先完成当前发布或回退后再准备新版本')
            if action in ('traffic', 'rollout'):
                if request.get('slot') not in ('blue', 'green') or type(request.get('percent')) is not int or not 0 <= request['percent'] <= 100:
                    raise Rejected('流量比例必须为 0 至 100 的整数', 400)
                candidate = self.state['candidate']
                if not candidate:
                    raise Rejected('请先准备版本；当前没有可切流的候选实例')
                if request['slot'] != candidate:
                    raise Rejected('目标与本次候选实例不一致，未改变流量；请刷新发布状态')
                if action == 'rollout' and (type(request.get('observe_seconds')) is not int or not 30 <= request['observe_seconds'] <= 1800):
                    raise Rejected('观察时间必须为 30 至 1800 秒', 400)
                if self.state.get('handoff'):
                    raise Rejected('后台任务交接尚未完成，请继续完成发布')
            if action == 'rollback' and (not self.state['rollback'] or self.state.get('handoff')):
                raise Rejected('当前没有可直接回退的切流')
            if action == 'finalize' and (not self.state['candidate'] or self.share(self.state, self.state['candidate']) != 100):
                raise Rejected('候选实例需要先接收 100% 新流量')
            stamp = now()
            if self.state['job']:
                self.state['history'].append(self.state['job'])
                self.state['history'] = self.state['history'][-100:]
            self.state['job'] = dict(id=rid, action=action, status='queued', stage='queued',
                                     message='任务已受理', actor_id=actor, started_at=stamp, updated_at=stamp, request=request)
            result = self.remember(key, fingerprint, self.public_job(self.state['job']))
            self.wake.clear()
            self.worker = threading.Thread(target=self.run, args=(request,), daemon=True)
            self.worker.start()
            return result

    def remember(self, key, fingerprint, result):
        self.state['requests'][key] = dict(fingerprint=fingerprint, result=result)
        # Keep accepted identifiers permanently: an old retry must never buy another release operation.
        self.persist()
        return result

    def event(self, stage, message, status='running'):
        with self.lock:
            self.state['job'].update(stage=stage, message=message, status=status, updated_at=now())
            self.persist()

    def save_changes(self, changes):
        with self.lock:
            self.state.update(copy.deepcopy(changes))
            self.persist()

    def route(self, slot, percent):
        state = self.snapshot()
        green = percent if slot == 'green' else 100 - percent
        if not state['rollback']:
            self.save_changes({'rollback': {'green_percent': state['green_percent']}})
        hashes = self.host.route(state, green)
        self.save_changes({'green_percent': green, 'hashes': hashes})
        self.event('traffic', f'新请求流量：蓝 {100-green}% / 绿 {green}%')

    def paused(self):
        if self.snapshot()['job'].get('pause_requested'):
            self.event('paused', '灰度已暂停，保留当前流量比例', 'paused')
            return True
        return False

    def run(self, request):
        try:
            action = request['action']
            self.event('preflight', '正在检查实例和入口')
            if action == 'prepare':
                result = self.host.prepare(self.snapshot(), request['tag'], self.event)
                self.save_changes(result)
            elif action == 'traffic':
                self.route(request['slot'], request['percent'])
            elif action == 'rollback':
                self.save_changes({'drain_source': None})
                self.route('green', self.snapshot()['rollback']['green_percent'])
                self.save_changes({'rollback': None})
            elif action == 'rollout':
                slot = request['slot']
                share = self.share(self.snapshot(), slot)
                stages = [n for n in (5, 25, 50, 100) if n > share]
                # A resumed 100% stage still needs an observation period.
                for percent in stages or [share]:
                    if self.paused(): return
                    self.host.check(self.snapshot(), slot)
                    self.route(slot, percent)
                    self.event('observing', f'{slot} {percent}%：观察 {request["observe_seconds"]} 秒')
                    deadline = time.monotonic() + request['observe_seconds']
                    while time.monotonic() < deadline:
                        if self.paused(): return
                        try:
                            self.host.check(self.snapshot(), slot, errors=True)
                        except Rejected as error:
                            self.event('paused', str(error), 'paused')
                            return
                        self.wake.wait(min(5, max(0, deadline - time.monotonic())))
            elif action == 'finalize':
                self.host.finalize(self.snapshot(), self.event, self.save_changes)
            self.event('complete', '操作完成', 'succeeded')
        except Rejected as error:
            self.event('blocked', str(error), 'failed')
        except Exception:
            # Raw subprocess/HTTP exceptions may contain credentials. Detail stays host-local.
            self.event('failed', '操作未完成，当前实例已保留。请查看宿主机私有发布日志并核对状态', 'failed')


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, code, data):
        body = json.dumps(data, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        self.wfile.write(body)

    def dispatch(self):
        try:
            self.connection.settimeout(15)
            _, uid, _ = struct.unpack('3i', self.connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
            if uid not in (0, self.server.app_uid):
                return self.reply(403, {'message': 'Forbidden'})
            controller = self.server.controller
            if self.command == 'GET' and self.path == '/status':
                return self.reply(200, controller.status())
            if self.command == 'GET' and self.path == '/releases':
                return self.reply(200, {'releases': controller.host.releases()})
            if self.command == 'POST' and self.path == '/actions':
                length = int(self.headers.get('Content-Length', '0'))
                if not 1 <= length <= 4096 or self.headers.get('Transfer-Encoding'):
                    return self.reply(400, {'message': 'Invalid request size'})
                return self.reply(202, controller.submit(json.loads(self.rfile.read(length))))
            self.reply(404, {'message': 'Not found'})
        except Rejected as error:
            self.reply(error.status, {'message': str(error)})
        except (ValueError, UnicodeDecodeError):
            self.reply(400, {'message': 'Invalid request'})
        except Exception:
            self.reply(503, {'message': '发布控制器暂不可用，请刷新状态确认，勿重复创建操作'})

    do_GET = dispatch
    do_POST = dispatch


def main():
    import argparse
    from cag_host import CAGHost
    parser = argparse.ArgumentParser()
    parser.add_argument('--config', required=True)
    args = parser.parse_args()
    os.umask(0o077)
    config = json.loads(Path(args.config).read_text())
    state_dir = Path(config['state_dir'])
    state_dir.mkdir(parents=True, exist_ok=True)
    with (state_dir / 'controller.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        host = CAGHost(config)
        controller = Controller(state_dir / 'state.json', host, config.get('initial'))
        sock = Path(config['socket'])
        sock.parent.mkdir(mode=0o750, parents=True, exist_ok=True)
        os.chown(sock.parent, 0, config.get('app_uid', 1000))
        os.chmod(sock.parent, 0o750)
        sock.unlink(missing_ok=True)
        with Server(str(sock), Handler) as server:
            os.chown(sock, 0, config.get('app_uid', 1000))
            os.chmod(sock, 0o660)
            server.controller, server.app_uid = controller, config.get('app_uid', 1000)
            server.serve_forever()


if __name__ == '__main__':
    main()
