import fs from 'node:fs'
import path from 'node:path'
import { execFileSync, spawn } from 'node:child_process'
import { createHash } from 'node:crypto'

const source = process.cwd()
const root = process.argv[2]
const version = process.argv[3] || fs.readFileSync(path.join(source, 'backend/cmd/server/VERSION'), 'utf8').trim()
if (!/^\d+\.\d+\.\d+$/.test(version)) throw new Error('Release version must be numeric major.minor.patch')
if (!root || !path.isAbsolute(root) || fs.existsSync(root)) throw new Error('Provide a new absolute build directory')
fs.mkdirSync(root, { recursive: true })
const git = (...args) => execFileSync('git', args, { cwd: source, maxBuffer: 512 * 1024 * 1024 })
const archive = git('archive', 'HEAD')
execFileSync('tar', ['-x', '-C', root], { input: archive })
const excluded = new Set([
  'frontend/src/views/user/ChannelStatusV3View.vue',
  'frontend/src/views/user/__tests__/ChannelStatusV3View.platformGroups.spec.ts',
])
const files = new Set([...git('diff', '--name-only', '-z').toString().split('\0'),
  ...git('ls-files', '--others', '--exclude-standard', '-z').toString().split('\0')].filter(Boolean))
const manifest = {}
for (const file of files) {
  if (excluded.has(file)) continue
  const dest = path.join(root, file)
  fs.mkdirSync(path.dirname(dest), { recursive: true })
  fs.copyFileSync(path.join(source, file), dest)
  manifest[file] = createHash('sha256').update(fs.readFileSync(dest)).digest('hex')
}
fs.mkdirSync(path.join(root, 'docs/legal'), { recursive: true })
fs.cpSync(path.join(source, 'docs/legal'), path.join(root, 'docs/legal'), { recursive: true })
fs.symlinkSync(path.join(source, 'frontend/node_modules'), path.join(root, 'frontend/node_modules'))
fs.writeFileSync(path.join(root, 'feature-manifest.json'), JSON.stringify(manifest, null, 2))
const fingerprint = createHash('sha256').update(JSON.stringify(manifest)).digest('hex').slice(0, 12)
const revision = git('rev-parse', '--short=12', 'HEAD').toString().trim() + '+ipv6.' + fingerprint
const runtime = '/Users/kevin/.cache/codex-runtimes/codex-primary-runtime/dependencies/node/bin'
const env = { ...process.env, PATH: runtime + ':' + process.env.PATH }
async function run(command, args, cwd, log, extra = {}) {
  const fd = fs.openSync(path.join(root, log), 'w')
  const child = spawn(command, args, { cwd, env: { ...env, ...extra }, stdio: ['ignore', fd, fd] })
  const code = await new Promise((resolve, reject) => { child.on('error', reject); child.on('close', resolve) })
  fs.closeSync(fd)
  if (code !== 0) throw new Error(`${command} failed; see ${path.join(root, log)}`)
}
console.log('Building isolated source', revision)
await run('pnpm', ['run', 'build'], path.join(root, 'frontend'), 'frontend-build.log')
console.log('Frontend build verified')
fs.mkdirSync(path.join(root, 'package'))
await run('go', ['build', '-tags', 'embed', '-trimpath', '-ldflags',
  `-s -w -X main.Version=${version} -X main.Commit=${revision} -X main.Date=${new Date().toISOString()} -X main.BuildType=release`,
  '-o', path.join(root, 'package/sub2api'), './cmd/server'], path.join(root, 'backend'), 'backend-build.log',
{ CGO_ENABLED: '0', GOOS: 'linux', GOARCH: 'amd64' })
fs.cpSync(path.join(root, 'backend/internal/web/dist'), path.join(root, 'package/web'), { recursive: true })
fs.copyFileSync(path.join(root, 'feature-manifest.json'), path.join(root, 'package/feature-manifest.json'))
console.log('Release package ready', path.join(root, 'package'))
