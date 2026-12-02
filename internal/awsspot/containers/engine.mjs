import { spawn } from 'node:child_process'
import { createHash, randomBytes } from 'node:crypto'
import { mkdtemp, rm } from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { failureDetails, operations, signals } from './diagnostics.mjs'
import { contract, dockerfilePath, environment, externals, mounts, options, pinnedImage, ports, requireThat, runnerArguments, safePath, strings, text, translate, work } from './policy.mjs'

const labelKey = 'io.sluicework.container-job'
export class CommandFailure extends Error {
  constructor(code, { reason = 'exit', signal = null, exitCode = code } = {}) {
    super('Container command failed')
    this.code = code || 125; this.exitCode = exitCode; this.reason = reason; this.signal = signal
    this.cleanupOutcome = { status: 'not_requested' }
  }
}
export async function dockerCommand(args, { input, stream = false, timeout = 180000, config, signal, spawnProcess = spawn, killGraceMs = 2000 } = {}) {
  // Do not inherit workflow-controlled Docker endpoints, contexts, auth or helpers.
  const env = { HOME: '/home/runner', PATH: '/usr/bin:/bin', DOCKER_HOST: 'unix:///run/sluicework-docker/docker.sock', DOCKER_CONFIG: config || '/home/runner/.sluicework-no-registry-auth' }
  return await new Promise((resolve, reject) => {
    let child
    try { child = spawnProcess('/usr/bin/docker', args, { env, stdio: ['pipe', 'pipe', 'pipe'], signal }) }
    catch { reject(new CommandFailure(125, { reason: 'spawn', exitCode: null })); return }
    let output = '', reason = null, hardKill
    const terminate = why => {
      if (!reason) reason = why
      child.kill('SIGTERM')
      hardKill ||= setTimeout(() => child.kill('SIGKILL'), killGraceMs)
    }
    child.stdout.on('data', chunk => {
      if (stream) process.stdout.write(chunk)
      else { output += chunk; if (Buffer.byteLength(output) > 1048576) { output = ''; terminate('overflow') } }
    })
    child.stderr.on('data', chunk => { if (stream) process.stderr.write(chunk) })
    const timer = setTimeout(() => terminate('timeout'), timeout)
    child.on('error', error => {
      // Abort emits 'error' before 'close'. Reap the client before cleanup starts.
      if (error.name === 'AbortError') terminate('aborted')
      else { reason ||= 'spawn' }
    })
    child.on('close', (code, sig) => {
      clearTimeout(timer); clearTimeout(hardKill)
      if (reason || code || sig) reject(new CommandFailure(reason === 'aborted' ? 130 : reason === 'spawn' ? 125 : code || (signals[sig] ? 128 + signals[sig] : 125),
        { reason: reason || (sig ? 'signal' : 'exit'), signal: Object.hasOwn(signals, sig) ? sig : null, exitCode: code }))
      else resolve(output.trim())
    })
    child.stdin.on('error', () => {})
    child.stdin.end(input)
  })
}
export class Hooks {
  constructor(expected, { docker = dockerCommand, workspace = work, externalRoot = externals, sleep = ms => new Promise(r => setTimeout(r, ms)), now = () => Date.now(), signal } = {}) {
    this.accepted = contract(expected); this.docker = docker; this.workspace = workspace; this.externalRoot = externalRoot; this.sleep = sleep; this.now = now; this.signal = signal
    this.owner = createHash('sha256').update(this.accepted.request).digest('hex')
    this.network = `sw-${this.owner.slice(0, 24)}`
    this.filter = `${labelKey}=${this.owner}`
  }
  need(mode) { requireThat(this.accepted.capabilities.includes(mode), `Allocation does not grant ${mode}`) }
  remember(error) {
    try { if (error && typeof error === 'object' && !operations.includes(error.operation)) error.operation = this.operation || 'none' } catch {}
    return error
  }
  async call(args, settings = {}) {
    const inferred = args[0] === 'start' && args.includes('--attach') ? 'start_attach' :
      ['pull', 'login'].includes(args[0]) ? 'pull' : ['build', 'create', 'start', 'exec', 'network'].includes(args[0]) ? args[0] :
      args.includes('inspect') ? 'inspect' : 'cleanup'
    const { operation: requested, ...commandSettings } = settings
    const operation = this.cleaning ? 'cleanup' : operations.includes(requested) ? requested : inferred
    this.operation = operation
    try { await this.onOperation?.(operation, !!this.cleaning) } catch {}
    try { return await this.docker(args, { signal: this.signal, ...commandSettings }) }
    catch (error) { throw this.remember(error) }
  }
  async inspect(kind, id, settings = {}) {
    requireThat(/^[a-f0-9]{12,64}$/.test(id), 'Invalid container resource identity')
    const data = JSON.parse(await this.call([kind, 'inspect', id], settings))[0]
    requireThat((kind === 'network' ? data.Labels : data.Config?.Labels)?.[labelKey] === this.owner, 'Container resource belongs to another allocation')
    return data
  }
  async pull(c) {
    if (!c.registry) { await this.call(['pull', '--platform=linux/amd64', c.image]); return }
    const { username, password, serverUrl } = c.registry
    // Single-component and namespace/image references are implicit Docker Hub;
    // their digest colon is not a registry port. The pinned runner sends "".
    const first = c.image.split('/')[0]
    const host = c.image.includes('/') && (first.includes('.') || first.includes(':') || first === 'localhost') ? first : 'docker.io'
    const canonical = host => ['docker.io', 'index.docker.io'].includes(host) ? 'docker.io' : host
    const registry = canonical(serverUrl === '' && canonical(host) === 'docker.io' ? 'docker.io' : text(serverUrl, 'registry', 255))
    requireThat(/^[a-z0-9][a-z0-9.:-]*$/.test(registry), 'Registry must be a hostname without a URL path')
    requireThat(registry === canonical(host), 'Registry credentials do not match the pinned image')
    text(username, 'registry username', 512); text(password, 'registry password', 16384)
    const config = await mkdtemp(path.join(os.tmpdir(), 'sw-registry-'))
    let failed = false
    try {
      await this.call(['login', '--username', username, '--password-stdin', registry], { input: `${password}\n`, config })
      await this.call(['pull', '--platform=linux/amd64', c.image], { config })
    } catch (error) { failed = true; throw this.remember(error) } finally { await this.cleanupAfter(() => rm(config, { recursive: true, force: true }), failed) }
  }
  async image(c) {
    if (c.dockerfile) {
      const dockerfile = await dockerfilePath(c.dockerfile, this.workspace)
      requireThat(!c.registry, 'Registry credentials for Dockerfile builds are unsupported; use a pinned image')
      c.image = `sw-action-${this.owner.slice(0, 16)}:${randomBytes(8).toString('hex')}`
      await this.call(['build', '--platform=linux/amd64', '--network=default', '--label', this.filter, '--file', dockerfile, '--tag', c.image, path.dirname(dockerfile)], { stream: true, timeout: 1800000 })
    } else await this.pull(c)
    const data = JSON.parse(await this.call(['image', 'inspect', c.image]))[0]
    requireThat(data.Os === 'linux' && data.Architecture === 'amd64', 'Container image must be native Linux x86-64')
  }
  async validate(c, role) {
    requireThat(c && typeof c === 'object', 'Missing container configuration')
    if (c.dockerfile) { requireThat(role === 'action' && !c.image, 'Dockerfiles are supported only for Docker actions'); c = { ...c, dockerfile: await dockerfilePath(c.dockerfile, this.workspace) } }
    else pinnedImage(c.image)
    const mount = await mounts(c, this.workspace, this.externalRoot, { prepare: true })
    const plan = { c: { ...c }, mount, opts: options(c.createOptions || ''), ports: ports(c.portMappings || []), env: environment(c.environmentVariables || {}), args: runnerArguments(c.entryPointArgs || []) }
    if (c.entryPoint) text(c.entryPoint, 'entrypoint', 4096)
    if (c.workingDirectory) requireThat(path.isAbsolute(c.workingDirectory) && !c.workingDirectory.includes('\0'), 'Invalid container working directory')
    requireThat(role === 'service' || plan.ports.length === 0, 'Only service containers may publish ports')
    return plan
  }
  async create(plan, role, alias, publish) {
    await this.image(plan.c)
    const name = `sw-${this.owner.slice(0, 16)}-${randomBytes(8).toString('hex')}`
    const args = ['create', '--name', name, '--label', this.filter, '--label', `io.sluicework.container-role=${role}`, '--network', this.network, '--security-opt=no-new-privileges', ...plan.opts, ...plan.mount.args, ...plan.env]
    if (alias) args.push('--network-alias', alias)
    if (publish) for (const p of plan.ports) args.push('--publish', p.publish)
    if (plan.c.workingDirectory) args.push('--workdir', plan.c.workingDirectory)
    if (role === 'job') args.push('--entrypoint', '/bin/sh')
    else if (plan.c.entryPoint) args.push('--entrypoint', plan.c.entryPoint)
    args.push(plan.c.image, ...(role === 'job' ? ['-c', 'trap "exit 0" TERM INT; while :; do sleep 3600 & wait $!; done'] : plan.args))
    const id = await this.call(args)
    requireThat(/^[a-f0-9]{64}$/.test(id), 'Docker returned an invalid container ID')
    return id
  }
  async healthy(id) {
    // Global deadline bounds even an image-defined multi-hour HEALTHCHECK.
    const deadline = this.now() + 180000
    while (true) {
      const data = await this.inspect('container', id)
      requireThat(data.State?.Running, 'Service exited before becoming healthy')
      if (!data.State.Health || data.State.Health.Status === 'healthy') return data
      requireThat(data.State.Health.Status !== 'unhealthy', 'Service health check failed')
      requireThat(this.now() < deadline, 'Service health check exceeded 180 seconds')
      await this.sleep(1000)
      requireThat(!this.signal?.aborted, 'Container setup cancelled')
    }
  }
  async prepare(args) {
    requireThat(!(args.container && args.jobContainer), 'Ambiguous job container input')
    const job = args.container || args.jobContainer
    const services = args.services || []
    requireThat(Array.isArray(services) && services.length <= 8, 'Too many service containers')
    if (job) this.need('docker-job-v1')
    if (services.length) { this.need('docker-service-v1'); requireThat(this.accepted.names.length === services.length, 'Trusted serviceNames must match workflow service declaration order') }
    // Validate the complete set before pulling or creating any resource.
    const jobPlan = job ? await this.validate(job, 'job') : null
    const plans = await Promise.all(services.map(s => this.validate(s, 'service')))
    const state = { version: 1, owner: this.owner, network: null, job: null, mappings: jobPlan?.mount.mappings || [] }
    const context = { services: [] }
    try {
      state.network = await this.call(['network', 'create', '--driver=bridge', '--label', this.filter, this.network])
      for (let i = 0; i < plans.length; i++) {
        const id = await this.create(plans[i], 'service', this.accepted.names[i], !job)
        await this.call(['start', id])
        let data
        try { data = await this.healthy(id) } catch (error) { throw new Error(`Service ${this.accepted.names[i]}: ${error.message}`) }
        const mapped = {}
        if (!job) for (const p of plans[i].ports) {
          const bindings = data.NetworkSettings?.Ports?.[`${p.key}/${p.protocol}`]
          requireThat(bindings?.length === 1 && bindings[0].HostIp === '127.0.0.1', 'Service port is not bound exclusively to loopback')
          mapped[p.key] = bindings[0].HostPort
        }
        context.services.push({ id, network: this.network, ports: mapped })
      }
      let isAlpine = false
      if (jobPlan) {
        state.job = await this.create(jobPlan, 'job', null, false)
        await this.call(['start', state.job])
        const running = await this.inspect('container', state.job)
        requireThat(running.State?.Running, 'Job container exited during setup')
        isAlpine = await this.call(['exec', state.job, '/bin/sh', '-c', 'if test -f /etc/alpine-release; then printf true; else printf false; fi']) === 'true'
        context.container = { id: state.job, network: this.network }
      }
      return { state, context, isAlpine }
    } catch (error) { this.remember(error); await this.cleanupAfter(() => this.cleanup(), true); throw error }
  }
  async script(args, state) {
    this.need('docker-job-v1')
    requireThat(state?.version === 1 && state.owner === this.owner && state.job, 'Missing job container state')
    await this.inspect('container', state.job)
    requireThat(Array.isArray(state.mappings) && state.mappings.length <= 32, 'Invalid mount state')
    // Revalidate state supplied back through the runner: no arbitrary host maps.
    for (const m of state.mappings) {
      await safePath(m.source, m.source === this.externalRoot ? this.externalRoot : this.workspace)
      requireThat(typeof m.target === 'string' && path.isAbsolute(m.target), 'Invalid container path mapping')
    }
    const map = value => translate(value, state.mappings)
    const env = Object.fromEntries(Object.entries(args.environmentVariables || {}).map(([k, v]) => [k, map(v)]))
    const prepended = strings(args.prependPath || []).map(map)
    if (prepended.length) {
      const base = env.PATH || await this.call(['exec', state.job, '/bin/sh', '-c', 'printf "%s" "$PATH"'])
      env.PATH = [...prepended, base].join(':')
    }
    const command = ['exec', '-i', ...environment(env)]
    if (args.workingDirectory) command.push('--workdir', map(args.workingDirectory))
    command.push(state.job, map(text(args.entryPoint, 'script entrypoint')), ...runnerArguments(args.entryPointArgs || []).map(map))
    await this.call(command, { stream: true, timeout: 10800000 })
    return { state }
  }
  async action(args, state) {
    this.need('docker-action-v1')
    const plan = await this.validate(args, 'action')
    // Docker-only action jobs do not invoke prepare_job.
    const networks = await this.call(['network', 'ls', '--quiet', '--filter', `label=${this.filter}`])
    if (!networks) await this.call(['network', 'create', '--driver=bridge', '--label', this.filter, this.network])
    let id, failed = false
    try {
      id = await this.create(plan, 'action', null, false)
      await this.call(['start', '--attach', id], { stream: true, timeout: 10800000 })
      const data = await this.inspect('container', id, { operation: 'inspect_exit' })
      if (data.State?.ExitCode !== 0) throw new CommandFailure(data.State?.ExitCode || 1)
      return { state: state || { version: 1, owner: this.owner } }
    } catch (error) { failed = true; throw this.remember(error) } finally {
      await this.cleanupAfter(async () => {
      if (id) { await this.inspect('container', id, { signal: undefined, timeout: 15000 }); await this.call(['rm', '--force', '--volumes', id], { signal: undefined, timeout: 15000 }) }
      // A container-action-only job has no cleanup_job hook. Remove its network.
      if (!state?.network) await this.cleanup()
      }, failed)
    }
  }
  async cleanupAfter(action, preserve = false) {
    this.cleaning = (this.cleaning || 0) + 1
    this.cleanupOutcome = { status: 'running', reason: 'pending', operation: 'cleanup' }
    try { await this.onCleanup?.(this.cleanupOutcome) } catch {}
    try { const result = await action(); this.cleanupOutcome = { status: 'succeeded', reason: 'success', operation: 'cleanup' }; return result }
    catch (error) { this.cleanupOutcome = { status: 'failed', operation: 'cleanup', ...failureDetails(error) }; if (!preserve) { this.remember(error); throw error } }
    finally { this.cleaning--; try { await this.onCleanup?.(this.cleanupOutcome) } catch {} }
  }
  async cleanup() { return await this.cleanupAfter(() => this.removeResources()) }
  async removeResources() {
    // Labels permit cleanup after partial prepare and repeated calls, independent
    // of response state. No global prune and no resources from another job.
    const settings = { signal: undefined, timeout: 15000 }
    const ids = (await this.call(['ps', '--all', '--quiet', '--no-trunc', '--filter', `label=${this.filter}`], settings)).split(/\s+/).filter(Boolean)
    for (const id of ids) {
      const data = await this.inspect('container', id, settings)
      // Lifecycle diagnostics never copy service output or environment values.
      await this.call(['rm', '--force', '--volumes', id], settings)
    }
    const networks = (await this.call(['network', 'ls', '--quiet', '--no-trunc', '--filter', `label=${this.filter}`], settings)).split(/\s+/).filter(Boolean)
    for (const id of networks) { await this.inspect('network', id, settings); await this.call(['network', 'rm', id], settings) }
    // Cached main/post builds can share an image ID under several tags. Untag
    // only this allocation's generated references, without force-removing the
    // shared image or any unrelated tag returned by the image-label filter.
    const images = (await this.call(['image', 'ls', '--filter', `label=${this.filter}`, '--format', '{{.Repository}}:{{.Tag}}'], settings)).split(/\s+/).filter(Boolean)
    const ownedTag = new RegExp(`^sw-action-${this.owner.slice(0, 16)}:[a-f0-9]{16}$`)
    for (const tag of new Set(images)) {
      if (!ownedTag.test(tag)) continue
      const image = JSON.parse(await this.call(['image', 'inspect', tag], settings))[0]
      requireThat(image.Config?.Labels?.[labelKey] === this.owner, 'Action image belongs to another allocation')
      await this.call(['image', 'rm', tag], settings)
    }
    return { state: {} }
  }
  async run(input) {
    requireThat(input && typeof input === 'object', 'Invalid container hook input')
    switch (input.command) {
      case 'prepare_job': return await this.prepare(input.args || {})
      case 'run_script_step': return await this.script(input.args || {}, input.state)
      case 'run_container_step': return await this.action(input.args || {}, input.state)
      case 'cleanup_job': return await this.cleanup()
      default: throw new Error('Unsupported GitHub container hook command')
    }
  }
}
export async function writeResponse(filename, response, workspace = work) {
  if (filename === null || filename === undefined) return
  await safePath(filename, `${workspace}/_temp/_runner_hook_responses`, false)
  // The runner pre-creates this file. Never follow a substituted symlink.
  const { open } = await import('node:fs/promises')
  const { constants } = await import('node:fs')
  const file = await open(filename, constants.O_WRONLY | constants.O_TRUNC | constants.O_NOFOLLOW)
  try { await file.writeFile(JSON.stringify(response)) } finally { await file.close() }
}
