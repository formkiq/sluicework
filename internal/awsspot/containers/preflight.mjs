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
const fixture = `sluicework-hook-readiness:${process.pid}`
const digest = `example.invalid/readiness@sha256:${'0'.repeat(64)}`
let hooks
try {
  await copyFile('/usr/local/share/sluicework/container-busybox', `${directory}/busybox`)
  await writeFile(`${directory}/Dockerfile`, 'FROM scratch\nCOPY busybox /bin/sh\nCOPY busybox /bin/sleep\nCOPY busybox /bin/busybox\nCOPY health /health/index.html\n')
  await writeFile(`${directory}/health`, 'ready\n')
  await dockerCommand(['build', '--network=none', '--tag', fixture, directory])
  const docker = async (args, settings) => {
    if (args[0] === 'pull' && args.at(-1) === digest) return ''
    return await dockerCommand(args.map(arg => arg === digest ? fixture : arg), settings)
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
          [`${work}/_tool`, '/__t', false], [`${work}/_temp/_github_home`, '/github/home', false],
          [`${work}/_temp/_github_workflow`, '/github/workflow', false],
        ].map(([sourceVolumePath, targetVolumePath, readOnly]) => ({ sourceVolumePath, targetVolumePath, readOnly })),
      ] } : null,
      services: hasService ? [{ image: digest, entryPoint: '/bin/busybox', entryPointArgs: ['httpd', '-f', '-p', '8080', '-h', '/health'], portMappings: hasJob ? [] : ['8080'], createOptions: '--health-cmd "/bin/busybox wget -qO- http://127.0.0.1:8080" --health-interval 1s --health-timeout 1s --health-retries 5' }] : [],
    })
    if (hasJob) {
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
    await hooks.action({ image: digest, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `printf image > /github/workspace${name}/image-result`]), systemMountVolumes }, response?.state)
    await hooks.action({ dockerfile: `${directory}/Dockerfile`, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `printf dockerfile > /github/workspace${name}/dockerfile-result`]), systemMountVolumes }, response?.state)
    // Rebuild the same Dockerfile for a post action while the job/services remain.
    await hooks.action({ dockerfile: `${directory}/Dockerfile`, entryPoint: '/bin/sh', entryPointArgs: encodedArgs(['-c', `printf post > /github/workspace${name}/post-result`]), systemMountVolumes }, response?.state)
    requireThat(await readFile(`${directory}/image-result`, 'utf8') === 'image' && await readFile(`${directory}/dockerfile-result`, 'utf8') === 'dockerfile' && await readFile(`${directory}/post-result`, 'utf8') === 'post', 'Container action workspace writes failed')
  }
  console.log('\n' + JSON.stringify({ containerProfile: 'x64-actions-containers', containerModes: selected, hookProtocol: 'runner-2.338.2', ready: true }))
} finally {
  if (hooks) await hooks.cleanup()
  await dockerCommand(['image', 'rm', '--force', fixture]).catch(() => {})
  await rm(directory, { recursive: true, force: true })
}
