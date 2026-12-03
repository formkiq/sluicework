// Runs under the actual job UID + no_new_privs before listener connectivity.
// Uses an offline local scratch fixture, never mutable registry tags.
import { mkdtemp, copyFile, writeFile, readFile, rm } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import { Hooks, dockerCommand } from './engine.mjs'
import { work, externals, requireThat } from './policy.mjs'
const encodedArgs = values => values.map(value => JSON.stringify(value)).join(' ').split(' ')
const expected = JSON.parse(await readFile('/opt/sluicework-worker/expected-job.json', 'utf8'))
expected.job.requestId = 'readiness-' + createHash('sha256').update(expected.job.requestId).digest('hex')
if (expected.job.containerModes.split(',').includes('docker-service-v1')) expected.job.serviceNames = 'database'
const directory = await mkdtemp(`${work}/container-readiness-`)
const toolProofName = `${directory.slice(work.length + 1)}-tool-proof`
const toolProof = `${work}/_tool/${toolProofName}`
const fixture = `sluicework-hook-readiness:${process.pid}`
const digest = `example.invalid/readiness@sha256:${'0'.repeat(64)}`
const privateGuard = 'test ! -r /run/sluicework-spot/config.json && test ! -r /host-run/sluicework-spot/config.json && '
const inputProbe = { 'INPUT_PERSIST-CREDENTIALS': 'false', 'INPUT_FETCH-DEPTH': '1' }
let hooks, failed = false
try {
  await copyFile('/usr/local/share/sluicework/container-busybox', `${directory}/busybox`)
  await writeFile(`${directory}/Dockerfile`, 'FROM scratch\nCOPY busybox /bin/sh\nCOPY busybox /bin/sleep\nCOPY busybox /bin/busybox\nCOPY health /health/index.html\n')
  await writeFile(`${directory}/health`, 'ready\n')
  await dockerCommand(['build', '--network=none', '--tag', fixture, directory])
  const docker = async (args, settings) => {
    if (args[0] === 'pull' && args.at(-1) === digest) return ''
    const command = args.map(arg => arg === digest ? fixture : arg)
    if (args[0] === 'exec' && args.at(-2) === '/bin/busybox' && args.at(-1) === 'env') {
      // Invoke env directly: a shell may discard non-shell-identifier keys.
      const output = await dockerCommand(command, { ...settings, stream: false })
      requireThat(Object.entries(inputProbe).every(([key, value]) => output.split('\n').includes(`${key}=${value}`)), 'Hyphenated action inputs did not reach the job container')
      return ''
    }
    return await dockerCommand(command, settings)
  }
  hooks = new Hooks(expected, { docker })
  const selected = hooks.accepted.capabilities
  const hasJob = selected.includes('docker-job-v1'), hasService = selected.includes('docker-service-v1')
  let response
  if (hasJob || hasService) {
    response = await hooks.prepare({
      container: hasJob ? { image: digest, systemMountVolumes: [
        { sourceVolumePath: '/var/run/docker.sock', targetVolumePath: '/var/run/docker.sock', readOnly: false },
        ...[
          [work, '/__w', false], [externals, '/__e', true],
          [`${work}/_temp`, '/__w/_temp', false], [`${work}/_actions`, '/__w/_actions', false],
          [`${work}/_tool`, '/__w/_tool', false], [`${work}/_temp/_github_home`, '/github/home', false],
          [`${work}/_temp/_github_workflow`, '/github/workflow', false],
        ].map(([sourceVolumePath, targetVolumePath, readOnly]) => ({ sourceVolumePath, targetVolumePath, readOnly })),
      ] } : null,
      services: hasService ? [{ image: digest, entryPoint: '/bin/busybox', entryPointArgs: ['httpd', '-f', '-p', '8080', '-h', '/health'], portMappings: hasJob ? [] : ['8080'], createOptions: '--health-cmd "/bin/busybox wget -qO- http://127.0.0.1:8080" --health-interval 1s --health-timeout 1s --health-retries 5' }] : [],
    })
    if (hasJob) {
      await hooks.script({ entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `${privateGuard}printf isolated`]) }, response.state)
      await hooks.script({ entryPoint: '/bin/busybox', entryPointArgs: ['env'], environmentVariables: inputProbe }, response.state)
      // Exercise the real runner's nested tool-cache mount and translated env,
      // not only Docker create. A host-written file must be visible in the job.
      await writeFile(toolProof, 'tool-cache-ready\n')
      await hooks.script({ entryPoint: '/bin/sh', environmentVariables: { RUNNER_TOOL_CACHE: `${work}/_tool` },
        entryPointArgs: encodedArgs(['-c', `test "$RUNNER_TOOL_CACHE" = /__w/_tool && /bin/busybox grep -qx tool-cache-ready "$RUNNER_TOOL_CACHE/${toolProofName}"`]) }, response.state)
      requireThat(await readFile(toolProof, 'utf8') === 'tool-cache-ready\n', 'Tool-cache workspace proof changed')
      await hooks.script({ entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', hasService ? '/bin/busybox wget -qO- http://database:8080' : 'printf ready']) }, response.state)
    } else if (hasService) {
      const port = response.context.services[0].ports['8080']
      const health = await fetch(`http://127.0.0.1:${port}`, { signal: AbortSignal.timeout(5000) })
      requireThat(await health.text() === 'ready\n', 'Host service loopback probe failed')
    }
  }
  if (selected.includes('docker-action-v1')) {
    const systemMountVolumes = [{ sourceVolumePath: work, targetVolumePath: '/github/workspace', readOnly: false }]
    const name = directory.slice(work.length)
    await hooks.action({ image: digest, environmentVariables: inputProbe, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `${privateGuard}printf image > /github/workspace${name}/image-result`]), systemMountVolumes }, response?.state)
    await hooks.action({ dockerfile: `${directory}/./Dockerfile`, environmentVariables: inputProbe, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `${privateGuard}printf dockerfile > /github/workspace${name}/dockerfile-result`]), systemMountVolumes }, response?.state)
    // Rebuild the same Dockerfile for a post action while the job/services remain.
    await hooks.action({ dockerfile: `${directory}/./Dockerfile`, environmentVariables: inputProbe, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `${privateGuard}printf post > /github/workspace${name}/post-result`]), systemMountVolumes }, response?.state)
    requireThat(await readFile(`${directory}/image-result`, 'utf8') === 'image' && await readFile(`${directory}/dockerfile-result`, 'utf8') === 'dockerfile' && await readFile(`${directory}/post-result`, 'utf8') === 'post', 'Container action workspace writes failed')
  }
  console.log('\n' + JSON.stringify({ containerProfile: 'x64-actions-containers', containerModes: selected, hookProtocol: 'runner-2.338.2', ready: true }))
} catch (error) { failed = true; throw error } finally {
 try {
  if (hooks) await hooks.cleanup()
  await dockerCommand(['image', 'rm', '--force', fixture]).catch(() => {})
  await rm(toolProof, { force: true })
  await rm(directory, { recursive: true, force: true })
 } catch (error) { if (!failed) throw error }
}
