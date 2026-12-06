"""CAG adapter: pinned paths, fixed Docker arguments and graceful Nginx reloads."""
import copy
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tarfile
import threading
import time
import urllib.request
import uuid

from controller import Rejected, atomic_json

REPO = 'lsmallice/sub2api'
TAG = re.compile(r'v?\d+\.\d+\.\d+')
CLIENT = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def extract_package(archive, target):
    total, seen = 0, set()
    with tarfile.open(archive, 'r:gz') as tar:
        for member in tar:
            name = PurePosixPath(member.name)
            if name.is_absolute() or '..' in name.parts or member.issym() or member.islnk():
                raise Rejected('发布包包含不安全路径')
            if str(name) != 'sub2api' and not (name.parts and name.parts[0] == 'web'):
                continue
            if member.isdir(): continue
            if not member.isfile() or str(name) in seen:
                raise Rejected('发布包包含重复或不支持的文件')
            seen.add(str(name)); total += member.size
            if total > 1024 * 1024 * 1024:
                raise Rejected('发布包超过大小限制')
            path = target / str(name)
            path.parent.mkdir(parents=True, exist_ok=True)
            with tar.extractfile(member) as src, path.open('wb') as dest:
                shutil.copyfileobj(src, dest)
            path.chmod(0o755 if str(name) == 'sub2api' else 0o644)
    if 'sub2api' not in seen or 'web/index.html' not in seen:
        raise Rejected('发布包缺少程序或蓝绿静态资源，请使用支持发布管理的新版本包')


class CAGHost:
    def __init__(self, config):
        self.config = config
        self.root = Path(config['state_dir'])
        self.root.mkdir(parents=True, exist_ok=True)
        self.docker_config = self.root / 'docker-config'
        self.docker_config.mkdir(mode=0o700, exist_ok=True)
        self.log = self.root / 'operations.private.log'
        self.release_cache = None
        self.release_lock = threading.Lock()
        self.observe_lock = threading.Lock()
        self.observe_cache = None
        self.since = time.time()

    def cmd(self, args, timeout=60, output=False, stdin=None):
        with self.log.open('ab') as log:
            result = subprocess.run(args, stdin=stdin, stdout=subprocess.PIPE if output else log,
                                    stderr=log, timeout=timeout, check=True,
                                    env={**os.environ, 'DOCKER_CONFIG': str(self.docker_config)})
        return result.stdout.decode() if output else None

    def inspect(self, name):
        return json.loads(self.cmd(['docker', 'inspect', name], output=True))[0]

    def env(self, name):
        return dict(s.split('=', 1) for s in self.inspect(name)['Config']['Env'] if '=' in s)

    def env_file(self, directory, values):
        if any('\n' in str(v) or '\r' in str(v) for v in values.values()):
            raise Rejected('容器环境包含不支持的多行值')
        path = directory / 'runtime.private.env'
        path.write_text(''.join(k + '=' + str(v) + '\n' for k, v in values.items()))
        path.chmod(0o600)
        return path

    def health(self, port):
        try:
            with CLIENT.open(f'http://127.0.0.1:{int(port)}/readyz', timeout=1.5) as res:
                return res.status == 200
        except Exception:
            return False

    def connections(self, port):
        lines = self.cmd(['ss', '-Htan', f'( sport = :{int(port)} )'], output=True).splitlines()
        return sum(line.split()[0] not in ('LISTEN', 'TIME-WAIT', 'CLOSED') for line in lines)

    def hashes(self):
        return {str(p): digest(p) for p in self.config['paths']}

    def drift(self, state):
        return self.hashes() != state['hashes']

    def metrics(self, since=None):
        result = {slot: {'requests': 0, 'errors': 0} for slot in ('blue', 'green')}
        path = Path(self.config['access_log'])
        if not path.exists(): return result
        with path.open('rb') as log:
            log.seek(0, 2)
            size = log.tell()
            log.seek(max(0, size - 16 * 1024 * 1024))
            if log.tell(): log.readline()
            data = log.read()
        for line in data.splitlines():
            try:
                item = json.loads(line)
                if item.get('at', 0) < max(time.time() - 300, since or 0) or item.get('slot') not in result:
                    continue
                if item.get('kind') in ('asset', 'health'): continue
                slot = result[item['slot']]
                slot['requests'] += 1
                slot['errors'] += int(500 <= int(item['status']) <= 599)
            except (ValueError, KeyError, TypeError):
                continue
        return result

    def observe(self, state):
        with self.observe_lock:
            if self.observe_cache and self.observe_cache[0] == state['revision'] and time.monotonic() - self.observe_cache[1] < 3:
                return self.observe_cache[2]
            metrics = self.metrics()
            slots = {}
            for slot, item in state['slots'].items():
                try:
                    details = self.inspect(item['name'])
                    running = details['State']['Running']
                    healthy = running and details['Image'] == item['image_id'] and self.health(item['port'])
                    connections = self.connections(item['port'])
                except Exception:
                    running, healthy, connections = False, False, None
                slots[slot] = {k: item[k] for k in ('name', 'version', 'port', 'background')}
                slots[slot].update(running=running, healthy=healthy, connections=connections, **metrics[slot])
            result = {'slots': slots, 'drift': self.drift(state)}
            self.observe_cache = (state['revision'], time.monotonic(), result)
            return result

    def check(self, state, slot, errors=False):
        if self.drift(state): raise Rejected('入口配置发生外部变更，灰度已停止推进')
        item = state['slots'][slot]
        details = self.inspect(item['name'])
        if not details['State']['Running'] or details['Image'] != item['image_id'] or not self.health(item['port']):
            raise Rejected(f'{slot} 实例健康检查未通过，保留当前流量比例')
        if errors:
            sample = self.metrics(self.since)[slot]
            if sample['errors'] >= 5 and sample['requests'] >= 20 and sample['errors'] / sample['requests'] > .10:
                raise Rejected('目标实例 5xx 超过 10%（至少 20 次请求、5 次错误），灰度已暂停')

    def render(self, state, green):
        slots = state['slots']
        effective = copy.deepcopy(slots)
        if state.get('drain_source'):
            other = state['drain_source']
            effective[other] = slots['blue' if other == 'green' else 'green']
        files = {str(p): Path(p).read_text() for p in self.config['paths']}
        pool = self.config['pool']
        for slot in ('blue', 'green'):
            name = self.config['pools'][slot]
            files[pool], count = re.subn(r'(upstream ' + re.escape(name) + r' \{ server 127\.0\.0\.1:)\d+(; keepalive 1024; \})',
                                        lambda m: m[1] + str(effective[slot]['port']) + m[2], files[pool])
            if count != 1: raise Rejected('蓝绿 upstream 配置结构变化，拒绝覆盖')
        route = self.config['route']
        split = '* blue;' if green == 0 else ('* green;' if green == 100 else f'{green}% green;\n    * blue;')
        files[route], count = re.subn(r'(split_clients "\$cag_main_identity" \$cag_main_slot \{).*?(\n\})',
                                    lambda m: m[1] + '\n    ' + split + m[2], files[route], flags=re.S)
        if count != 1: raise Rejected('灰度分流配置结构变化，拒绝覆盖')
        for slot in ('blue', 'green'):
            # WebSocket and preview ports must follow the same slot as HTTP/2.
            files[route], count = re.subn(r'(' + slot + r' 127\.0\.0\.1:)\d+;',
                                        lambda m: m[1] + str(effective[slot]['port']) + ';', files[route])
            if count != 1: raise Rejected('WebSocket 分流配置结构变化，拒绝覆盖')
            for p in self.config['slot_paths'][slot]:
                known_ports = set(self.config.get('ports', [])) | {item['port'] for item in slots.values()}
                files[p] = re.sub(r'127\.0\.0\.1:(?:' + '|'.join(str(p) for p in sorted(known_ports)) + r')\b',
                                  '127.0.0.1:' + str(effective[slot]['port']), files[p])
        # The original green preview served a static acceptance index. Follow
        # the actual green binary for HTML, while shared hashed assets stay intact.
        for p in self.config['slot_paths']['green']:
            for location in ('/', '= /index.html'):
                pattern = r'location ' + re.escape(location) + r' \{\n    root /www/sites/green\.2jarvis\.com/acceptance-web;.*?\n\}'
                replacement = ('location ' + location + ' {\n'
                    '    proxy_pass http://' + self.config['pools']['green'] + ';\n'
                    '    proxy_http_version 2;\n    proxy_set_header Connection "";\n'
                    '    proxy_set_header Host $host;\n    proxy_set_header X-Real-IP $remote_addr;\n'
                    '    proxy_set_header X-Forwarded-For $remote_addr;\n    proxy_set_header CF-Connecting-IP $remote_addr;\n'
                    '    proxy_set_header X-Forwarded-Proto $scheme;\n    proxy_buffering off;\n'
                    '    proxy_request_buffering off;\n    proxy_next_upstream off;\n'
                    '    proxy_read_timeout 3600s;\n    add_header Cache-Control "no-store";\n}')
                files[p] = re.sub(pattern, lambda _: replacement, files[p], flags=re.S)
        return files

    def apply(self, state, files):
        if self.drift(state): raise Rejected('入口配置已变化，拒绝覆盖')
        before = {p: Path(p).read_bytes() for p in files}
        journal = self.root / ('routing-' + uuid.uuid4().hex + '.private.json')
        atomic_json(journal, {'before': {p: v.decode() for p, v in before.items()}, 'after': files})
        def write(p, value):
            path = Path(p)
            tmp = path.with_name(path.name + '.deployment-tmp')
            tmp.write_bytes(value)
            tmp.chmod(path.stat().st_mode & 0o777)
            os.replace(tmp, path)
        try:
            for p, value in files.items(): write(p, value.encode())
            self.cmd(['docker', 'exec', self.config['nginx'], 'nginx', '-t'])
            self.cmd(['docker', 'exec', self.config['nginx'], 'nginx', '-s', 'reload'])
        except Exception:
            for p, value in before.items(): write(p, value)
            self.cmd(['docker', 'exec', self.config['nginx'], 'nginx', '-t'])
            self.cmd(['docker', 'exec', self.config['nginx'], 'nginx', '-s', 'reload'])
            raise Rejected('入口配置检查或重载失败，已恢复原配置')
        self.since = time.time()
        return self.hashes()

    def route(self, state, green):
        if green > 0: self.check(state, 'green')
        if green < 100: self.check(state, 'blue')
        return self.apply(state, self.render(state, green))

    def github(self, path):
        req = urllib.request.Request('https://api.github.com/repos/' + REPO + path,
                                     headers={'User-Agent': 'sub2api-bluegreen', 'Accept': 'application/vnd.github+json'})
        with CLIENT.open(req, timeout=8) as res:
            return json.loads(res.read(4 * 1024 * 1024))

    def releases(self):
        with self.release_lock:
            if self.release_cache and time.monotonic() - self.release_cache[0] < 60:
                return self.release_cache[1]
            releases = self.github('/releases?per_page=30')
            result = []
            for release in releases:
                tag = release['tag_name']
                if release['draft'] or release['prerelease'] or not TAG.fullmatch(tag): continue
                assets = {a['name'] for a in release['assets']}
                if f'sub2api_{tag.lstrip("v")}_linux_amd64.tar.gz' not in assets or 'checksums.txt' not in assets: continue
                result.append(dict(tag=tag, published_at=release['published_at'], url=release['html_url']))
            result.sort(key=lambda r: tuple(int(n) for n in r['tag'].lstrip('v').split('.')), reverse=True)
            self.release_cache = (time.monotonic(), result)
            return result

    def download(self, tag, directory):
        release = self.github('/releases/tags/' + tag)
        if release['draft'] or release['prerelease'] or release['tag_name'] != tag:
            raise Rejected('版本尚未正式发布')
        name = 'sub2api_' + tag.lstrip('v') + '_linux_amd64.tar.gz'
        assets = {a['name']: a for a in release['assets']}
        if name not in assets or 'checksums.txt' not in assets: raise Rejected('版本缺少 Linux amd64 发布包或校验文件')
        prefix = f'https://github.com/{REPO}/releases/download/{tag}/'
        for file in ('checksums.txt', name):
            asset = assets[file]
            if asset['browser_download_url'] != prefix + file: raise Rejected('发布资源地址不匹配')
            size_limit = 1024 * 1024 if file == 'checksums.txt' else 512 * 1024 * 1024
            received = 0
            with CLIENT.open(asset['browser_download_url'], timeout=90) as res, (directory / file).open('wb') as out:
                while chunk := res.read(1024 * 1024):
                    received += len(chunk)
                    if received > size_limit: raise Rejected('发布资源超过大小限制')
                    out.write(chunk)
            if received != asset['size']: raise Rejected('发布资源下载不完整')
        expected = [line.split()[0] for line in (directory / 'checksums.txt').read_text().splitlines()
                    if len(line.split()) == 2 and line.split()[1].lstrip('*') == name]
        if len(expected) != 1 or not re.fullmatch(r'[a-f0-9]{64}', expected[0]) or digest(directory / name) != expected[0]:
            raise Rejected('发布包 SHA256 校验失败')
        github_digest = assets[name].get('digest')
        if github_digest and github_digest != 'sha256:' + expected[0]: raise Rejected('GitHub 资源摘要不匹配')
        atomic_json(directory / 'release.json', {'tag': tag, 'release_id': release['id'], 'asset_id': assets[name]['id'], 'sha256': expected[0]})
        package = directory / 'package'; package.mkdir()
        extract_package(directory / name, package)
        return package

    def free_port(self, state):
        excluded = {item['port'] for item in state['slots'].values()}
        for port in self.config['ports']:
            if port in excluded: continue
            if not self.cmd(['ss', '-Htan', f'( sport = :{port} )'], output=True).strip(): return port
        raise Rejected('无空闲发布端口，请排空旧实例后重试')

    def launch(self, image_id, version, port, background, source, directory):
        name = 'cag-main-managed-' + uuid.uuid4().hex[:12]
        # Logical colors overlap during replacement; the reserved listener port
        # owns the persistent capture directory, independently of the source.
        values = {**self.env(source), 'SERVER_HOST': '127.0.0.1', 'SERVER_PORT': str(port),
                  'SUB2API_CAPTURE_INSTANCE': f'cag-main-{port}',
                  'DATABASE_MIGRATION_MODE': 'validate',
                  'SUB2API_DISABLE_BACKGROUND_JOBS': 'false' if background else 'true',
                  'SUB2API_STARTUP_SLOT_CLEANUP': 'disabled', 'UPDATE_STRATEGY': 'disabled',
                  'DEPLOYMENT_CONTROL_SOCKET': '/run/sub2api-deploy/control.sock'}
        args = ['docker', 'run', '-d', '--name', name, '--restart=unless-stopped', '--network=host',
                '--read-only', '--user=1000:1000', '--cap-drop=ALL', '--cap-add=NET_ADMIN',
                '--pids-limit=16384', '--ulimit=nofile=262144:262144', '--stop-timeout=3600',
                '--tmpfs', '/tmp:rw,nosuid,size=512m', '--env-file', str(self.env_file(directory, values)),
                '-v', self.config['data'] + ':/app/data:rw', '-v', self.config['ipv6'] + ':/app/ipv6:rw',
                '-v', str(Path(self.config['socket']).parent) + ':/run/sub2api-deploy:ro',
                '--label', 'sub2api.deployment=main']
        for item in self.inspect(source)['HostConfig'].get('ExtraHosts') or []:
            args += ['--add-host', item]
        args += ['--entrypoint', '/usr/sbin/capsh', image_id, '--inh=cap_net_admin', '--shell=/bin/sh', '--', '-c', 'exec /app/sub2api']
        self.cmd(args)
        atomic_json(directory / (name + '.json'), dict(name=name, port=port, version=version, background=background, image_id=image_id))
        for _ in range(60):
            if self.health(port):
                return dict(name=name, port=port, version=version, background=background, image_id=image_id)
            time.sleep(1)
        raise Rejected('候选实例未通过健康检查，未变更入口；实例记录保留在宿主机')

    def prepare(self, state, tag, event):
        directory = self.root / 'releases' / (tag + '-' + uuid.uuid4().hex[:12])
        directory.mkdir(parents=True)
        event('download', '正在下载自己的 GitHub 正式版本并验证 SHA256')
        package = self.download(tag, directory)
        source_slot = 'green' if state['green_percent'] == 100 else 'blue'
        candidate = 'blue' if source_slot == 'green' else 'green'
        source = state['slots'][source_slot]
        if state['slots'][candidate]['background']: raise Rejected('空闲槽位仍运行后台任务，请先完成上次交接')
        event('image', '正在准备固定版本镜像')
        base = 'smallice/deployment-runtime-base:' + source['image_id'].split(':', 1)[1]
        self.cmd(['docker', 'tag', source['image_id'], base])
        if self.inspect(base)['Id'] != source['image_id']:
            raise Rejected('运行时基础镜像不匹配')
        dockerfile = package / 'Dockerfile'
        dockerfile.write_text('FROM ' + base + '\nUSER root\nCOPY sub2api /app/sub2api\nUSER 1000:1000\nENTRYPOINT ["/app/sub2api"]\nCMD []\n')
        image = 'smallice/sub2api:managed-' + tag.lstrip('v') + '-' + uuid.uuid4().hex[:8]
        self.cmd(['docker', 'build', '-t', image, str(package)], timeout=600)
        image_id = self.inspect(image)['Id']
        version_text = self.cmd(['docker', 'run', '--rm', image_id, '-version'], output=True)
        if not re.search(r'(?<![\d.])' + re.escape(tag.lstrip('v')) + r'(?![\d.])', version_text):
            raise Rejected('发布包版本与标签不一致')
        event('migrations', '正在只读校验数据库迁移兼容性')
        values = {**self.env(source['name']), 'DATABASE_MAX_OPEN_CONNS': '2', 'DATABASE_MAX_IDLE_CONNS': '1',
                  'SUB2API_DISABLE_BACKGROUND_JOBS': 'true'}
        try:
            self.cmd(['docker', 'run', '--rm', '--network=host', '--read-only', '--cap-drop=ALL', '--tmpfs', '/tmp',
                      '--env-file', str(self.env_file(directory, values)), image_id, '-check-migrations'], timeout=90)
        except subprocess.CalledProcessError:
            raise Rejected('存在待执行或不兼容的数据库迁移，请先完成迁移演练；主站入口未改变')
        event('candidate', '正在启动零流量候选实例')
        item = self.launch(image_id, tag.lstrip('v'), self.free_port(state), False, source['name'], directory)
        # Keep both releases' content-hashed assets available to already-open browsers.
        event('assets', '正在发布带哈希的静态资源')
        for asset in (package / 'web' / 'assets').rglob('*'):
            if not asset.is_file(): continue
            dest = Path(self.config['assets']) / asset.relative_to(package / 'web')
            dest.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
            if dest.exists() and digest(dest) != digest(asset): raise Rejected('静态资源同名但内容不同，入口未改变')
            tmp = dest.with_suffix(dest.suffix + '.deployment-tmp')
            shutil.copyfile(asset, tmp); tmp.chmod(0o644); os.replace(tmp, dest)
        new_state = copy.deepcopy(state)
        old_item = new_state['slots'][candidate]
        new_state['slots'][candidate] = item
        files = self.render(new_state, state['green_percent'])
        # render must also replace the previous slot's dedicated preview port.
        for path in self.config['slot_paths'][candidate]:
            files[path] = re.sub(r'127\.0\.0\.1:' + str(old_item['port']) + r'\b', '127.0.0.1:' + str(item['port']), files[path])
        hashes = self.apply(state, files)
        return {'slots': new_state['slots'], 'hashes': hashes, 'candidate': candidate,
                'rollback': {'green_percent': state['green_percent']}, 'retired': state['retired'] + [old_item]}

    def drained(self, items, event):
        deadline, consecutive = time.monotonic() + 3600, 0
        while time.monotonic() < deadline:
            counts = {item['name']: self.connections(item['port']) for item in items if self.inspect(item['name'])['State']['Running']}
            total = sum(counts.values())
            event('draining', f'等待旧实例连接完成：{total} 个活动连接')
            consecutive = consecutive + 1 if total == 0 else 0
            if consecutive >= 3: return
            time.sleep(5)
        raise Rejected('旧实例仍有活动连接，已保留运行；可稍后再次完成发布')

    def stop(self, item):
        if not self.inspect(item['name'])['State']['Running']: return
        if self.connections(item['port']) != 0: raise Rejected('检测到旧实例新连接，已取消停机')
        self.cmd(['docker', 'update', '--restart=no', item['name']])
        self.cmd(['docker', 'kill', '--signal=SIGTERM', item['name']])
        for _ in range(90):
            if not self.inspect(item['name'])['State']['Running']: return
            time.sleep(1)
        raise Rejected('旧实例仍在优雅退出，未强制终止；请稍后继续完成发布')

    def finalize(self, state, event, save):
        target = state['candidate']; other = 'blue' if target == 'green' else 'green'
        self.check(state, target)
        state['drain_source'] = other
        state['hashes'] = self.apply(state, self.render(state, state['green_percent']))
        save({'drain_source': other, 'hashes': state['hashes']})
        old = state['slots'][other]
        self.drained([old, *state['retired']], event)
        # Persist the handoff fence before stopping the sole background owner.
        # Recovery never starts a second owner while the old process is alive.
        state['handoff'] = True; save({'handoff': True})
        for item in [old, *state['retired']]: self.stop(item)
        event('handoff', '旧实例已排空，正在交接后台任务')
        directory = Path(state.get('handoff_dir') or str(self.root / 'handoffs' / uuid.uuid4().hex))
        save({'handoff_dir': str(directory)})
        directory.mkdir(parents=True, exist_ok=True)
        record = directory / 'owner.json'
        candidate = state['slots'][target]
        if record.exists():
            owner = json.loads(record.read_text())
            if owner.get('pending'):
                raise Rejected('上次后台实例启动结果未确认，需运维核对；不会重复启动后台任务')
            if not self.health(owner['port']): raise Rejected('已创建的后台实例不健康，需运维核对；不会重复启动后台任务')
        else:
            # Reserve the record before launch to fence an uncertain Docker outcome.
            atomic_json(record, {'pending': True})
            owner = self.launch(candidate['image_id'], candidate['version'], self.free_port(state), True, candidate['name'], directory)
            atomic_json(record, owner)
        old_port = old['port']
        state['slots'][other] = owner
        state.pop('drain_source', None)
        green = 100 if other == 'green' else 0
        files = self.render(state, green)
        for path in self.config['slot_paths'][other]:
            # During drain these dedicated ports pointed at the candidate.
            files[path] = re.sub(r'127\.0\.0\.1:(?:' + str(old_port) + '|' + str(candidate['port']) + r')\b',
                                '127.0.0.1:' + str(owner['port']), files[path])
        hashes = self.apply(state, files)
        save({'slots': state['slots'], 'hashes': hashes, 'green_percent': green, 'candidate': None,
              'rollback': None, 'handoff': False, 'handoff_dir': None, 'drain_source': None, 'retired': []})
