import path from 'node:path'
import { realpath, lstat, mkdir } from 'node:fs/promises'

export const modes = ['docker-job-v1', 'docker-service-v1', 'docker-action-v1']
export const work = '/home/runner/work'
export const externals = '/opt/sluicework-worker/externals'
const inside = (p, root) => p === root || p.startsWith(`${root}/`)
export function requireThat(ok, message) { if (!ok) throw new Error(message) }
export function text(value, name, max = 32768) {
  requireThat(typeof value === 'string' && value.length <= max && !value.includes('\0'), `Invalid ${name}`)
  return value
}
export function strings(value = []) {
  requireThat(Array.isArray(value) && value.length <= 256, 'Invalid argument list')
  return value.map(v => text(v, 'argument'))
}
export function environment(value = {}) {
  requireThat(value && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).length <= 1024, 'Invalid environment')
  return Object.entries(value).flatMap(([k, v]) => {
    // The pinned runner preserves '-' in uppercased action input IDs. These
    // travel as Docker argv entries, not shell assignments; never rename them.
    const ordinary = /^[A-Za-z_][A-Za-z0-9_]*$/.test(k)
    const input = /^INPUT_[A-Z_][A-Z0-9_-]*$/.test(k)
    // Keep both accepted forms within the ASCII name alphabet, rejecting
    // controls, line separators and '=' without rewriting the key.
    requireThat((ordinary || input) && !/[^A-Za-z0-9_-]/.test(k), 'Invalid environment key')
    return ['--env', `${k}=${text(v, 'environment value')}`]
  })
}
export function pinnedImage(image) {
  requireThat(typeof image === 'string' && /^(?:[a-z0-9][a-z0-9.:-]*\/)?[a-z0-9][a-z0-9_./:-]*@sha256:[a-f0-9]{64}$/.test(image), 'Container images must be digest-pinned')
  return image
}
// No shell is involved. This small tokenizer accepts quoted health commands,
// then rejects every flag except bounded health-check settings.
export function options(input = '') {
  text(input, 'container options', 4096)
  const tokens = []; let token = '', quote = '', active = false
  for (const ch of input) {
    if (quote) { if (ch === quote) quote = ''; else token += ch; active = true }
    else if (ch === '"' || ch === "'") { quote = ch; active = true }
    else if (/\s/.test(ch)) { if (active) tokens.push(token); token = ''; active = false }
    else { requireThat(ch !== '\\', 'Backslash escapes in container options are unsupported'); token += ch; active = true }
  }
  requireThat(!quote, 'Unterminated quote in container options')
  if (active) tokens.push(token)
  const result = []; const seen = new Set()
  for (let i = 0; i < tokens.length; i++) {
    const pair = tokens[i].split(/=(.*)/s); const key = pair[0]
    const value = pair.length > 1 ? pair[1] : tokens[++i]
    requireThat(!seen.has(key), 'Duplicate container option'); seen.add(key)
    if (key === '--health-cmd') text(value, 'health command', 1024)
    else if (['--health-interval', '--health-timeout', '--health-start-period'].includes(key)) requireThat(typeof value === 'string' && /^(?:[1-9]|[1-5][0-9]|60)s$/.test(value), 'Health durations must be 1–60s')
    else if (key === '--health-retries') requireThat(typeof value === 'string' && /^(?:[1-9]|[12][0-9]|30)$/.test(value), 'Health retries must be 1–30')
    else throw new Error(`Unsupported container option: ${key}; privileged flags, custom networking and host mounts are forbidden`)
    result.push(key, value)
  }
  return result
}
export function ports(input = []) {
  // v2.338.2 sends a string array, not the map shown in the hook documentation.
  return strings(input).map(port => {
    const match = /^(?:(\d{1,5}):)?(\d{1,5})(?:\/(tcp|udp))?$/.exec(port)
    requireThat(match && Number(match[2]) > 0 && Number(match[2]) <= 65535 && (!match[1] || Number(match[1]) > 0 && Number(match[1]) <= 65535), 'Use a container port or host:container port; explicit listen addresses are forbidden')
    return { publish: `127.0.0.1:${match[1] || ''}:${match[2]}/${match[3] || 'tcp'}`, key: match[2], protocol: match[3] || 'tcp' }
  })
}
export async function safePath(value, root, mustExist = true) {
  text(value, 'path', 4096)
  requireThat(path.isAbsolute(value) && path.normalize(value) === value && inside(value, root) && !/[,:\n\r]/.test(value), 'Path is outside the allowed workspace')
  const resolved = await realpath(mustExist ? value : path.dirname(value))
  requireThat(inside(resolved, root) && resolved === (mustExist ? value : path.dirname(value)), 'Symlink paths are unsupported')
  if (mustExist) requireThat(!(await lstat(value)).isSymbolicLink(), 'Symlink paths are unsupported')
  return value
}
// Path.Combine in the pinned runner preserves the './' in local action refs.
// Remove only standalone dots: never resolve '..' or weaken safePath for mounts.
export async function dockerfilePath(value, root = work) {
  text(value, 'Dockerfile path', 4096)
  requireThat(path.isAbsolute(value) && !value.split('/').includes('..'), 'Dockerfile path must be absolute without parent traversal')
  const canonical = value.split('/').filter(component => component !== '.').join('/')
  await safePath(canonical, root)
  requireThat((await lstat(canonical)).isFile(), 'Dockerfile must be a regular file')
  return canonical
}
// Create only the runner's fixed workspace directories. Validate each existing
// parent before mkdir; never create externals, arbitrary binds or follow links.
async function prepareSystemDirectory(source, workspace) {
  await safePath(workspace, workspace)
  requireThat((await lstat(workspace)).isDirectory(), 'Workspace must be a directory')
  let current = workspace
  for (const component of path.relative(workspace, source).split('/').filter(Boolean)) {
    current = path.join(current, component)
    await safePath(current, workspace, false)
    try { await mkdir(current, { mode: 0o700 }) } catch (error) { if (error.code !== 'EEXIST') throw error }
    await safePath(current, workspace)
    requireThat((await lstat(current)).isDirectory(), 'GitHub system mount must be a directory')
  }
}
export async function mounts(container, workspace = work, externalRoot = externals, { prepare = false } = {}) {
  const allowed = new Map([
    [workspace, '/__w'], [`${workspace}/_temp`, '/__w/_temp'], [`${workspace}/_actions`, '/__w/_actions'],
    [`${workspace}/_tool`, '/__t'], [`${workspace}/_temp/_github_home`, '/github/home'],
    [`${workspace}/_temp/_github_workflow`, '/github/workflow'], [`${workspace}/_temp/_runner_file_commands`, '/github/file_commands'],
    [externalRoot, '/__e'],
  ])
  const result = [], mappings = [], targets = new Set()
  for (const [system, volumes] of [[true, container.systemMountVolumes || []], [false, container.userMountVolumes || []]]) {
    requireThat(Array.isArray(volumes) && volumes.length <= 32, 'Too many container mounts')
    for (const volume of volumes) {
      const { sourceVolumePath: source, targetVolumePath: target, readOnly } = volume
      // The official runner adds this mount automatically. Never expose it.
      if (system && source === '/var/run/docker.sock' && target === '/var/run/docker.sock') continue
      text(target, 'mount target', 4096)
      requireThat(typeof readOnly === 'boolean' && path.isAbsolute(target) && path.normalize(target) === target && !/[,:\n\r]/.test(target) && !targets.has(target), 'Invalid or duplicate mount target')
      requireThat(target !== '/' && !['/proc', '/sys', '/dev', '/run', '/var/run', '/opt/sluicework-worker', '/etc'].some(root => inside(target, root)), 'Forbidden mount target')
      // Runner 2.338.2 translates work before tools when the cache is inside
      // the workspace. Permit this exact pair alongside the legacy /__t alias.
      const workspaceTools = source === `${workspace}/_tool` && target === '/__w/_tool'
      let validSystem = allowed.get(source) === target || workspaceTools || source === `${workspace}/_temp` && target === '/github/runner_temp'
      if (system && target === '/github/workspace') validSystem = inside(source || '', workspace) && !inside(source, `${workspace}/_temp`) && !inside(source, `${workspace}/_actions`)
      requireThat(!system || validSystem, 'Unsupported GitHub system mount')
      requireThat(system || inside(source || '', workspace) && !['/__w', '/__e', '/__t', '/github'].some(root => inside(target, root)), 'User mounts must be workspace binds outside reserved container paths')
      if (prepare && system && source !== externalRoot && allowed.has(source)) await prepareSystemDirectory(source, workspace)
      await safePath(source, source === externalRoot ? externalRoot : workspace)
      requireThat(source !== externalRoot || readOnly, 'Runner externals must be read-only')
      result.push('--mount', `type=bind,src=${source},dst=${target}${readOnly ? ',readonly' : ''}`)
      mappings.push({ source, target }); targets.add(target)
    }
  }
  return { args: result, mappings }
}
export function translate(value, mappings) {
  text(value, 'container path')
  for (const mapping of [...mappings].sort((a, b) => b.source.length - a.source.length)) if (inside(value, mapping.source)) return mapping.target + value.slice(mapping.source.length)
  return value
}
export function contract(expected) {
  const job = expected?.job
  requireThat(expected?.platform === 'linux-x64' && job?.capability === 'docker-shell-v1' && job?.policy?.profile === 'x64-actions-containers', 'Container hook allocation is not approved')
  const capabilities = (job.containerModes || '').split(',')
  requireThat(capabilities.length > 0 && capabilities.every(c => modes.includes(c)) && new Set(capabilities).size === capabilities.length, 'Invalid accepted container capabilities')
  const names = job.serviceNames ? job.serviceNames.split(',') : []
  requireThat(names.length <= 8 && names.every(n => /^[a-zA-Z][a-zA-Z0-9_-]{0,62}$/.test(n)) && new Set(names).size === names.length, 'Invalid trusted service aliases')
  requireThat(/^[\w.-]{1,180}$/.test(job.requestId), 'Invalid container allocation identity')
  return { capabilities, names, request: job.requestId }
}

// Runner 2.338.2 serializes its command string with Split(' '), retaining the
// quote characters. Reassemble and tokenize without invoking a host shell.
// Its Docker-action serializer already collapses repeated spaces: that upstream
// limitation is documented; exact whitespace-sensitive args are not qualified.
export function runnerArguments(input = []) {
  const source = strings(input).join(' ')
  const result = []; let token = '', quote = '', active = false
  for (let i = 0; i < source.length; i++) {
    const ch = source[i]
    if (ch === '\\' && source[i + 1] === '"') { token += '"'; i++; active = true }
    else if (quote) { if (ch === quote) quote = ''; else token += ch; active = true }
    else if (ch === '"' || ch === "'") { quote = ch; active = true }
    else if (/\s/.test(ch)) { if (active) result.push(token); token = ''; active = false }
    else { token += ch; active = true }
  }
  requireThat(!quote, 'Malformed runner entrypoint arguments')
  if (active) result.push(token)
  return result
}
