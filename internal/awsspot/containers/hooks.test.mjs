import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, mkdir, writeFile, readFile, symlink, rm, realpath, lstat } from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { Hooks, CommandFailure, writeResponse } from './engine.mjs'
import { contract, modes, options, ports, pinnedImage, mounts, runnerArguments, environment } from './policy.mjs'
const image = `example/image@sha256:${'a'.repeat(64)}`
const expected = (selected = modes) => ({ platform: 'linux-x64', job: { capability: 'docker-shell-v1', policy: { profile: 'x64-actions-containers' }, containerModes: selected.join(','), serviceNames: selected.includes('docker-service-v1') ? 'database' : '', requestId: 'example-request' } })
async function fixture(t, selected = modes) {
  const root = await realpath(await mkdtemp(path.join(os.tmpdir(), 'sw-hooks-'))); t.after(() => rm(root, { recursive: true, force: true }))
  const workspace = `${root}/work`, externalRoot = `${root}/externals`
  for (const dir of [workspace, externalRoot, `${workspace}/_temp/_runner_hook_responses`, `${workspace}/project`, `${workspace}/_actions/test`]) await mkdir(dir, { recursive: true })
  const calls = [], resources = new Map(); let next = 1, tick = 0
  const fake = { health: 'healthy', wrongArch: false, exitCode: 0, broken: null, images: new Map() }
  const docker = async (args, settings) => {
    calls.push({ args, settings })
    if (fake.broken?.(args)) throw new CommandFailure(125)
    if (args[0] === 'build') { fake.images.set(args[args.indexOf('--tag') + 1], { id: `sha256:${'b'.repeat(64)}`, owner: hooks.owner }); return '' }
    if (args[0] === 'login') { await writeFile(`${settings.config}/config.json`, JSON.stringify({ auths: { synthetic: settings.input } })); return '' }
    if (args[0] === 'create' || args.slice(0, 2).join(' ') === 'network create') {
      const id = (next++).toString(16).padStart(64, '0')
      resources.set(id, { kind: args[0] === 'create' ? 'container' : 'network', owner: hooks.owner }); return id
    }
    if (args[1] === 'inspect' && ['container', 'network'].includes(args[0])) {
      const resource = resources.get(args[2]); assert.ok(resource, `Unknown ID ${args[2]}`)
      return JSON.stringify([{ Labels: { 'io.sluicework.container-job': resource.owner }, Config: { Labels: { 'io.sluicework.container-job': resource.owner } }, State: { Running: true, Health: { Status: fake.health }, ExitCode: fake.exitCode }, NetworkSettings: { Ports: { '5432/tcp': [{ HostIp: '127.0.0.1', HostPort: '32768' }] } } }])
    }
    if (args[0] === 'ps') return [...resources].filter(([, r]) => r.kind === 'container').map(([id]) => id).join('\n')
    if (args.slice(0, 2).join(' ') === 'network ls') return [...resources].filter(([, r]) => r.kind === 'network').map(([id]) => id).join('\n')
    if (args[0] === 'rm' || args.slice(0, 2).join(' ') === 'network rm') { resources.delete(args.at(-1)); return '' }
    if (args.slice(0, 2).join(' ') === 'image inspect') return JSON.stringify([{ Os: 'linux', Architecture: fake.wrongArch ? 'arm64' : 'amd64', Config: { Labels: { 'io.sluicework.container-job': fake.images.get(args[2])?.owner } } }])
    if (args.slice(0, 2).join(' ') === 'image ls') return [...fake.images].filter(([, image]) => image.owner === hooks.owner).map(([tag, image]) => args.includes('--format') ? tag : image.id).join('\n')
    if (args.slice(0, 2).join(' ') === 'image rm') {
      const refs = [...fake.images].filter(([tag, image]) => tag === args[2] || image.id === args[2])
      if (refs.length > 1) throw new CommandFailure(1)
      for (const [tag] of refs) fake.images.delete(tag)
      return ''
    }
    if (args[0] === 'exec') return args.at(-1).includes('alpine') ? 'false' : '/usr/local/bin:/usr/bin:/bin'
    return ''
  }
  const hooks = new Hooks(expected(selected), { docker, workspace, externalRoot, now: () => tick, sleep: async ms => { tick += ms } })
  return { hooks, calls, fake, resources, workspace, externalRoot }
}
test('capabilities come from an allocation contract, never hook arguments', async t => {
  assert.throws(() => contract({ ...expected(), platform: 'linux-arm64' }), /not approved/)
  const { hooks, calls } = await fixture(t, ['docker-action-v1'])
  await assert.rejects(hooks.prepare({ container: { image }, capabilities: modes }), /does not grant/)
  assert.equal(calls.length, 0)
})
test('options reject privileges, custom networking, host mounts, quoting tricks and unbounded health checks', () => {
  for (const option of ['--privileged', '--mount=/etc:/etc', '--volume /:/host', '--network host', '--pid=host', '--device /dev/kvm', '--cap-add SYS_ADMIN', '--security-opt seccomp=unconfined', '--health-interval 1h', '--health-retries 1000', '--health-cmd "unterminated']) assert.throws(() => options(option), /Unsupported|Health|Unterminated/)
  assert.deepEqual(options('--health-cmd "pg_isready -U test" --health-timeout=5s'), ['--health-cmd', 'pg_isready -U test', '--health-timeout', '5s'])
  assert.throws(() => pinnedImage('amazonlinux:2023'), /digest-pinned/)
  assert.throws(() => ports(['0.0.0.0:80:80']), /listen addresses/)
  assert.equal(ports(['5432'])[0].publish, '127.0.0.1::5432/tcp')
})
test('mounts allow workspace/state and read-only externals, omit automatic socket, reject secrets and symlink escape', async t => {
  const { workspace, externalRoot } = await fixture(t)
  const systemMountVolumes = [{ sourceVolumePath: workspace, targetVolumePath: '/__w', readOnly: false }, { sourceVolumePath: externalRoot, targetVolumePath: '/__e', readOnly: true }, { sourceVolumePath: '/var/run/docker.sock', targetVolumePath: '/var/run/docker.sock', readOnly: false }]
  const result = await mounts({ systemMountVolumes }, workspace, externalRoot)
  assert.equal(result.mappings.length, 2); assert.ok(!result.args.join(' ').includes('docker.sock'))
  for (const source of ['/etc', '/opt/sluicework-runner', '/var/lib/sluicework-agent']) await assert.rejects(mounts({ userMountVolumes: [{ sourceVolumePath: source, targetVolumePath: '/data', readOnly: true }] }, workspace, externalRoot), /workspace binds/)
  await symlink('/etc', `${workspace}/escape`)
  await assert.rejects(mounts({ userMountVolumes: [{ sourceVolumePath: `${workspace}/escape`, targetVolumePath: '/data', readOnly: true }] }, workspace, externalRoot), /Symlink/)
  await assert.rejects(mounts({ systemMountVolumes: [{ ...systemMountVolumes[1], readOnly: false }] }, workspace, externalRoot), /read-only/)
})
test('environment preserves GitHub hyphenated input names and opaque values while rejecting malformed keys', () => {
  const inputs = { 'INPUT_PERSIST-CREDENTIALS': 'false', 'INPUT_FETCH-DEPTH': '1', 'INPUT_SPARSE-CHECKOUT': 'src\nassets',
    'INPUT_EXAMPLE-VALUE': 'spaces = punctuation $(no-shell) --privileged', GITHUB_WORKSPACE: '/__w/project', _ordinary: '' }
  assert.deepEqual(environment(inputs), Object.entries(inputs).flatMap(([key, value]) => ['--env', `${key}=${value}`]))
  for (const key of ['', '=VALUE', 'INPUT_BAD=VALUE', 'INPUT_BAD\0KEY', 'INPUT_BAD\nKEY', 'INPUT_BAD\rKEY',
    'INPUT_TRAILING\n', 'INPUT_TRAILING\r', 'INPUT_TRAILING\u2028', 'INPUT_TRAILING\u2029', 'INPUT_BAD KEY', 'INPUT_BAD.KEY', '--env', 'OTHER-NAME', 'INPUT_lower-case']) {
    assert.throws(() => environment({ [key]: 'test' }), /Invalid environment key/)
  }
  assert.throws(() => environment({ 'INPUT_EXAMPLE-VALUE': 'bad\0value' }), /environment value/)
  assert.throws(() => environment({ 'INPUT_EXAMPLE-VALUE': 1 }), /environment value/)
})
test('checkout-style JavaScript steps preserve hyphenated inputs through Docker exec', async t => {
  const { hooks, calls, workspace, externalRoot } = await fixture(t, ['docker-job-v1'])
  const response = await hooks.prepare({ container: { image, systemMountVolumes: [
    { sourceVolumePath: workspace, targetVolumePath: '/__w', readOnly: false },
    { sourceVolumePath: externalRoot, targetVolumePath: '/__e', readOnly: true },
  ] } })
  const inputs = { 'INPUT_PERSIST-CREDENTIALS': 'false', 'INPUT_FETCH-DEPTH': '1', 'INPUT_SPARSE-CHECKOUT': 'src\nassets' }
  await hooks.script({ entryPoint: `${externalRoot}/node24/bin/node`, entryPointArgs: [`${workspace}/_actions/test/dist/index.js`],
    environmentVariables: inputs, workingDirectory: `${workspace}/project` }, response.state)
  const exec = calls.filter(c => c.args[0] === 'exec').at(-1)
  assert.ok(exec.args.includes('/__e/node24/bin/node') && exec.args.includes('/__w/_actions/test/dist/index.js'))
  for (const [key, value] of Object.entries(inputs)) assert.ok(exec.args.includes(`${key}=${value}`))
  assert.equal(exec.settings.stream, true)
  const before = calls.filter(c => c.args[0] === 'exec').length
  await assert.rejects(hooks.script({ entryPoint: '/bin/sh', environmentVariables: { 'INPUT_BAD=VALUE': 'test' } }, response.state), /Invalid environment key/)
  assert.equal(calls.filter(c => c.args[0] === 'exec').length, before)
  await hooks.cleanup()
})
test('prepare uses pinned-runner container/services protocol and ordered service context, preserves outputs and PATH', async t => {
  const { hooks, calls, workspace } = await fixture(t)
  const response = await hooks.run({ command: 'prepare_job', args: { container: { image, workingDirectory: '/__w/project', systemMountVolumes: [{ sourceVolumePath: workspace, targetVolumePath: '/__w', readOnly: false }] }, services: [{ image, portMappings: ['5432'] }] } })
  assert.equal(response.isAlpine, false); assert.equal(response.context.services.length, 1)
  const creates = calls.filter(c => c.args[0] === 'create').map(c => c.args)
  assert.ok(creates[0].includes('--network-alias') && creates[0].includes('database'))
  assert.ok(!creates[0].includes('--publish'))
  await hooks.run({ command: 'run_script_step', state: response.state, args: { entryPoint: '/bin/sh', entryPointArgs: ['-e', `${workspace}/_temp/script.sh`], workingDirectory: `${workspace}/project`, prependPath: [`${workspace}/_tool/bin`], environmentVariables: { GITHUB_OUTPUT: `${workspace}/_temp/output` } } })
  const exec = calls.at(-1).args
  assert.ok(exec.includes('GITHUB_OUTPUT=/__w/_temp/output')); assert.ok(exec.includes('/__w/_temp/script.sh')); assert.ok(exec.includes('PATH=/__w/_tool/bin:/usr/local/bin:/usr/bin:/bin'))
  await hooks.cleanup(); await hooks.cleanup()
})
test('host services publish only on loopback and return assigned port strings', async t => {
  const { hooks, calls } = await fixture(t, ['docker-service-v1'])
  const response = await hooks.prepare({ services: [{ image, portMappings: ['5432'] }] })
  assert.equal(response.context.services[0].ports['5432'], '32768')
  assert.ok(calls.find(c => c.args[0] === 'create').args.includes('127.0.0.1::5432/tcp'))
  await hooks.cleanup()
})
test('all options are validated before any pull; unhealthy and stuck services clean partial startup', async t => {
  const f = await fixture(t)
  await assert.rejects(f.hooks.prepare({ services: [{ image, createOptions: '--privileged' }] }), /Unsupported/)
  assert.equal(f.calls.length, 0)
  for (const health of ['unhealthy', 'starting']) {
    f.fake.health = health
    await assert.rejects(f.hooks.prepare({ services: [{ image }] }), /health check/)
    assert.equal(f.resources.size, 0)
  }
})
test('native-image mismatch fails before a container starts and removes partial resources', async t => {
  const { hooks, fake, calls, resources } = await fixture(t)
  fake.wrongArch = true
  await assert.rejects(hooks.prepare({ container: { image } }), /native Linux x86-64/)
  assert.ok(!calls.some(c => c.args[0] === 'start')); assert.equal(resources.size, 0)
})
test('Docker actions preserve input args, logs attachment and nonzero exits; action-only jobs clean their network', async t => {
  const { hooks, calls, fake, resources, workspace } = await fixture(t, ['docker-action-v1'])
  const args = { image, entryPoint: '/entrypoint', entryPointArgs: ['"a', 'value', 'with', 'spaces"'], environmentVariables: { INPUT_NAME: 'test', 'INPUT_PERSIST-CREDENTIALS': 'false' } }
  await hooks.action(args)
  const create = calls.find(c => c.args[0] === 'create').args
  assert.ok(create.includes('a value with spaces') && create.includes('INPUT_NAME=test') && create.includes('INPUT_PERSIST-CREDENTIALS=false'))
  assert.ok(calls.some(c => c.args[0] === 'start' && c.args.includes('--attach') && c.settings.stream))
  assert.equal(resources.size, 0)
  fake.exitCode = 7
  await assert.rejects(hooks.action(args), error => error.code === 7)
  assert.equal(resources.size, 0)
  fake.exitCode = 0
  await writeFile(`${workspace}/_actions/test/Dockerfile`, 'FROM scratch\n')
  await hooks.action({ dockerfile: `${workspace}/_actions/test/Dockerfile`, entryPointArgs: ['test'], environmentVariables: args.environmentVariables })
  assert.ok(calls.filter(c => c.args[0] === 'create').at(-1).args.includes('INPUT_PERSIST-CREDENTIALS=false'))
  assert.ok(calls.some(c => c.args[0] === 'build' && c.args.at(-1) === `${workspace}/_actions/test`))
})
test('pull credentials are scoped to registry and temporary config; never passed in argv or kept for a later command', async t => {
  const { hooks, calls, fake } = await fixture(t, ['docker-action-v1'])
  const password = 'synthetic-password'
  await hooks.action({ image, registry: { serverUrl: 'docker.io', username: 'test', password } })
  const login = calls.find(c => c.args[0] === 'login')
  assert.equal(login.settings.input, `${password}\n`)
  assert.ok(!JSON.stringify(calls.map(c => c.args)).includes(password))
  await assert.rejects(lstat(login.settings.config), /ENOENT/)
  assert.ok(!calls.find(c => c.args[0] === 'create').settings.config)
  await assert.rejects(hooks.action({ image, registry: { serverUrl: 'other.example', username: 'test', password } }), /do not match/)
  fake.broken = args => args[0] === 'pull'
  await assert.rejects(hooks.action({ image, registry: { serverUrl: 'docker.io', username: 'test', password } }), error => error.code === 125)
  const failedLogin = calls.filter(c => c.args[0] === 'login').at(-1)
  await assert.rejects(lstat(failedLogin.settings.config), /ENOENT/)
})
test('cleanup refuses resources belonging to another allocation', async t => {
  const { hooks, resources, calls } = await fixture(t)
  resources.set('a'.repeat(64), { kind: 'container', owner: 'another-job' })
  await assert.rejects(hooks.cleanup(), /another allocation/)
  assert.ok(!calls.some(c => c.args[0] === 'rm'))
})
test('hook response files cannot follow symlinks outside step state', async t => {
  const { workspace } = await fixture(t)
  const filename = `${workspace}/_temp/_runner_hook_responses/example.json`
  await writeFile(filename, ''); await writeResponse(filename, { state: { test: true } }, workspace)
  assert.deepEqual(JSON.parse(await readFile(filename)), { state: { test: true } })
  await rm(filename); await symlink(`${workspace}/project/result`, filename)
  await assert.rejects(writeResponse(filename, {}, workspace))
})

test('pinned runner split-string protocol preserves quoted and empty arguments without shell evaluation', () => {
  assert.deepEqual(runnerArguments(['"two', 'words"', '""', '"$HOME"', '"a\\"b"']), ['two words', '', '$HOME', 'a"b'])
  assert.throws(() => runnerArguments(['"unclosed']), /Malformed/)
})
test('cancellation and daemon failures retain explicit failures and permit repeated cleanup', async t => {
  const { hooks, fake, resources } = await fixture(t)
  const controller = new AbortController(); hooks.signal = controller.signal
  fake.broken = args => args[0] === 'start'
  await assert.rejects(hooks.prepare({ container: { image } }), error => error.code === 125)
  assert.equal(resources.size, 0)
  fake.broken = null
  const response = await hooks.prepare({ container: { image } })
  controller.abort()
  // Cancellation cleanup must not inherit the aborted command signal.
  await hooks.cleanup(); await hooks.cleanup()
  assert.equal(resources.size, 0); assert.ok(response.state.job)
})

test('job preparation and script paths match the pinned runner tool-cache mount and legacy alias', async t => {
  for (const target of ['/__w/_tool', '/__t']) await t.test(target, async t => {
    const { hooks, workspace, externalRoot, calls } = await fixture(t, ['docker-job-v1'])
    await rm(`${workspace}/_actions`, { recursive: true })
    const systemMountVolumes = [
      { sourceVolumePath: '/var/run/docker.sock', targetVolumePath: '/var/run/docker.sock', readOnly: false },
      ...[
        [workspace, '/__w', false], [externalRoot, '/__e', true],
        [`${workspace}/_temp`, '/__w/_temp', false], [`${workspace}/_actions`, '/__w/_actions', false],
        [`${workspace}/_tool`, target, false], [`${workspace}/_temp/_github_home`, '/github/home', false],
        [`${workspace}/_temp/_github_workflow`, '/github/workflow', false],
      ].map(([sourceVolumePath, targetVolumePath, readOnly]) => ({ sourceVolumePath, targetVolumePath, readOnly })),
    ]
    const response = await hooks.prepare({ container: { image, systemMountVolumes }, services: [] })
    for (const mount of systemMountVolumes.slice(1)) assert.ok((await lstat(mount.sourceVolumePath)).isDirectory())
    const create = calls.find(c => c.args[0] === 'create').args
    assert.ok(!create.join(' ').includes('docker.sock'))
    assert.ok(create.includes(`type=bind,src=${workspace}/_tool,dst=${target}`))
    await hooks.script({ entryPoint: '/bin/sh', entryPointArgs: ['-e', `${workspace}/_temp/script.sh`],
      prependPath: [`${workspace}/_tool/bin`], environmentVariables: { RUNNER_TOOL_CACHE: `${workspace}/_tool` } }, response.state)
    const exec = calls.filter(c => c.args[0] === 'exec').at(-1).args
    assert.ok(exec.includes(`RUNNER_TOOL_CACHE=${target}`))
    assert.ok(exec.includes(`PATH=${target}/bin:/usr/local/bin:/usr/bin:/bin`))
    assert.ok(exec.includes('/__w/_temp/script.sh'))
    await hooks.cleanup()
  })
})
test('tool-cache exception rejects other system pairs, user aliases and duplicate targets before Docker calls', async t => {
  const { hooks, workspace, calls } = await fixture(t, ['docker-job-v1'])
  for (const [source, target] of [
    [`${workspace}/_tool`, '/__w/_tool/child'], [`${workspace}/_tool`, '/__w/_tools'],
    [`${workspace}/_tool/child`, '/__w/_tool'], [`${workspace}/project`, '/__w/_tool'],
    ['/opt/sluicework-runner', '/__w/_tool'], ['/var/lib/sluicework-agent', '/__w/_tool'],
  ]) await assert.rejects(hooks.prepare({ container: { image, systemMountVolumes: [{ sourceVolumePath: source, targetVolumePath: target, readOnly: false }] } }), /Unsupported GitHub system mount/)
  const tool = { sourceVolumePath: `${workspace}/_tool`, targetVolumePath: '/__w/_tool', readOnly: false }
  await assert.rejects(hooks.prepare({ container: { image, userMountVolumes: [tool] } }), /workspace binds/)
  await assert.rejects(hooks.prepare({ container: { image, systemMountVolumes: [tool, tool] } }), /duplicate mount/)
  assert.equal(calls.length, 0)
})
test('directory preparation never creates user mounts, follows symlinks or replaces files', async t => {
  const { hooks, workspace, calls } = await fixture(t, ['docker-job-v1'])
  const systemMountVolumes = [{ sourceVolumePath: `${workspace}/_tool`, targetVolumePath: '/__w/_tool', readOnly: false }]
  await symlink('/etc', `${workspace}/_tool`)
  await assert.rejects(hooks.prepare({ container: { image, systemMountVolumes } }), /Symlink/)
  await rm(`${workspace}/_tool`); await writeFile(`${workspace}/_tool`, 'regular file')
  await assert.rejects(hooks.prepare({ container: { image, systemMountVolumes } }), /directory/i)
  await assert.rejects(hooks.prepare({ container: { image, userMountVolumes: [{ sourceVolumePath: `${workspace}/missing`, targetVolumePath: '/data', readOnly: false }] } }), /ENOENT/)
  await assert.rejects(lstat(`${workspace}/missing`), /ENOENT/)
  assert.equal(calls.length, 0)
})
test('implicit and explicit Docker Hub references use the matching canonical login registry', async t => {
  const { hooks, calls } = await fixture(t, ['docker-action-v1'])
  for (const [name, serverUrl, loginHost] of [
    ['ubuntu', '', 'docker.io'], ['library/ubuntu', '', 'docker.io'], ['example/image', '', 'docker.io'],
    ['docker.io/library/ubuntu', 'docker.io', 'docker.io'], ['index.docker.io/library/ubuntu', 'index.docker.io', 'docker.io'],
    ['example/image', 'index.docker.io', 'docker.io'], ['ghcr.io/example/image', 'ghcr.io', 'ghcr.io'],
  ]) {
    await hooks.pull({ image: `${name}@sha256:${'a'.repeat(64)}`, registry: { serverUrl, username: 'test', password: 'synthetic-password' } })
    const login = calls.filter(c => c.args[0] === 'login').at(-1)
    assert.equal(login.args.at(-1), loginHost)
    await assert.rejects(lstat(login.settings.config), /ENOENT/)
  }
  for (const [name, serverUrl] of [['ghcr.io/example/image', ''], ['ghcr.io/example/image', 'docker.io'], ['example/image', 'ghcr.io']]) {
    const before = calls.length
    await assert.rejects(hooks.pull({ image: `${name}@sha256:${'a'.repeat(64)}`, registry: { serverUrl, username: 'test', password: 'synthetic-password' } }), /registry|Registry/)
    assert.equal(calls.length, before, 'Mismatched credentials reached Docker')
  }
})
test('main and post Dockerfile actions sharing an image remove only their allocation tags', async t => {
  for (const topology of ['job', 'service']) await t.test(topology, async t => {
    const { hooks, workspace, fake, resources, calls } = await fixture(t)
    const prepared = await hooks.prepare(topology === 'job' ? { container: { image } } : { services: [{ image }] })
    const context = `${workspace}/repo/repo/.github/actions/example`
    await mkdir(context, { recursive: true })
    const canonical = `${context}/Dockerfile`
    const dockerfile = `${workspace}/repo/repo/./.github/actions/example/Dockerfile`
    await writeFile(canonical, 'FROM scratch\n')
    await hooks.action({ dockerfile, entryPoint: '/entrypoint.sh' }, prepared.state)
    await hooks.action({ dockerfile, entryPoint: '/post.sh' }, prepared.state)
    const builds = calls.filter(c => c.args[0] === 'build')
    assert.equal(builds.length, 2, 'Main and post must both build')
    for (const { args } of builds) {
      assert.equal(args[args.indexOf('--file') + 1], canonical)
      assert.equal(args.at(-1), context)
    }
    const tags = [...fake.images.keys()]
    assert.equal(tags.length, 2)
    assert.equal(new Set([...fake.images.values()].map(image => image.id)).size, 1, 'Fixture must model shared cached image contents')
    fake.images.set('example/retained:reviewed', { ...fake.images.get(tags[0]) })
    await hooks.cleanup(); await hooks.cleanup()
    assert.equal(resources.size, 0)
    assert.deepEqual([...fake.images.keys()], ['example/retained:reviewed'])
    assert.deepEqual(calls.filter(c => c.args[0] === 'image' && c.args[1] === 'rm').map(c => c.args[2]).sort(), tags.sort())
  })
})

test('local Dockerfile actions reject parent traversal, symlinks and paths outside the workspace in both phases', async t => {
  for (const entryPoint of ['/entrypoint.sh', '/post.sh']) await t.test(entryPoint, async t => {
    const { hooks, workspace, calls } = await fixture(t, ['docker-action-v1'])
    const context = `${workspace}/repo/repo/.github/actions/example`
    const outside = `${path.dirname(workspace)}/outside`
    await mkdir(context, { recursive: true }); await mkdir(outside)
    await writeFile(`${context}/Dockerfile`, 'FROM scratch\n')
    await writeFile(`${outside}/Dockerfile`, 'FROM scratch\n')
    await symlink(outside, `${workspace}/outside-link`)
    await symlink(context, `${workspace}/inside-link`)
    await symlink(`${context}/Dockerfile`, `${context}/linked-Dockerfile`)
    for (const dockerfile of [
      `${workspace}/repo/repo/../repo/.github/actions/example/Dockerfile`,
      `${workspace}/repo/repo/./../repo/.github/actions/example/Dockerfile`,
      `${workspace}/outside-link/./Dockerfile`, `${workspace}/inside-link/./Dockerfile`,
      `${context}/./linked-Dockerfile`, `${outside}/./Dockerfile`,
      `${workspace}-sibling/./Dockerfile`, './.github/actions/example/Dockerfile',
    ]) await assert.rejects(hooks.action({ dockerfile, entryPoint }), /workspace|Symlink|parent traversal/)
    assert.equal(calls.length, 0, 'Invalid Dockerfile paths must not reach Docker')
  })
})

test('action cleanup cannot mask the original nonzero exit; cleanup-only failure still fails', async t => {
  const f = await fixture(t, ['docker-action-v1'])
  f.fake.exitCode = 7
  f.fake.broken = args => args[0] === 'rm'
  await assert.rejects(f.hooks.action({ image, entryPoint: '/main' }), e => e.code === 7)
  assert.equal(f.hooks.cleanupOutcome.status, 'failed')
  assert.equal(f.hooks.cleanupOutcome.exitCode, 125)
  f.fake.exitCode = 0
  await assert.rejects(f.hooks.action({ image, entryPoint: '/main' }), e => e.code === 125)
})
test('failed preparation preserves the service failure when cleanup also fails', async t => {
  const f = await fixture(t, ['docker-service-v1'])
  f.fake.health = 'unhealthy'; f.fake.broken = args => args[0] === 'ps'
  await assert.rejects(f.hooks.prepare({ services: [{ image }] }), /health check failed/)
  assert.equal(f.hooks.cleanupOutcome.status, 'failed')
})

test('successful main followed by inspect failure records the primary operation separately from cleanup', async t => {
  const f = await fixture(t, ['docker-action-v1'])
  let mainSucceeded = false
  const original = f.hooks.docker
  f.hooks.docker = async (args, settings) => {
    if (args[0] === 'start' && args.includes('--attach')) mainSucceeded = true
    if (mainSucceeded && args[0] === 'container' && args[1] === 'inspect' && settings.timeout !== 15000) throw new CommandFailure(125)
    return original(args, settings)
  }
  const { invokeHook, diagnosticRecord } = await import('./diagnostics.mjs')
  const records = []
  const code = await invokeHook({ loadHooks: async () => f.hooks,
    readInput: async () => ({ command: 'run_container_step', args: { image } }), respond: async () => {},
    journal: { write: async r => records.push(diagnosticRecord(r)) } })
  assert.equal(mainSucceeded, true); assert.equal(code, 125)
  assert.equal(records.at(-1).operation, 'inspect_exit')
  assert.equal(records.at(-1).cleanup.operation, 'cleanup')
  assert.equal(records.at(-1).cleanup.status, 'succeeded')
})
test('exact exit seven survives a real hook cleanup failure with separate operation results', async t => {
  const f = await fixture(t, ['docker-action-v1'])
  f.fake.exitCode = 7; f.fake.broken = args => args[0] === 'rm'
  const { invokeHook, diagnosticRecord } = await import('./diagnostics.mjs')
  const records = []
  const code = await invokeHook({ loadHooks: async () => f.hooks,
    readInput: async () => ({ command: 'run_container_step', args: { image } }), respond: async () => {},
    journal: { write: async r => records.push(diagnosticRecord(r)) } })
  const last = records.at(-1)
  assert.equal(code, 7); assert.equal(last.exitCode, 7); assert.equal(last.operation, 'inspect_exit')
  assert.equal(last.cleanup.exitCode, 125); assert.equal(last.cleanup.operation, 'cleanup')
  assert.equal(last.cleanup.status, 'failed')
})
