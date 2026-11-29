// Versioned overlay for the actions-container image only. The shell-only image
// retains its original rejecting hook and asset hashes.
;(async () => {
  const fs = require('node:fs/promises')
  const { Hooks, writeResponse } = await import('./engine.mjs')
  const { requireThat } = await import('./policy.mjs')
  const expectedFile = '/opt/sluicework-worker/expected-job.json'
  const stat = await fs.lstat(expectedFile)
  requireThat(stat.isFile() && stat.uid === 0 && !(stat.mode & 0o022), 'Unprotected container allocation contract')
  const hooks = new Hooks(JSON.parse(await fs.readFile(expectedFile, 'utf8')))
  const controller = new AbortController()
  let interrupted = false
  for (const signal of ['SIGTERM', 'SIGINT', 'SIGHUP']) process.on(signal, () => { interrupted = true; controller.abort() })
  hooks.signal = controller.signal
  process.stdin.setEncoding('utf8')
  let input = ''
  for await (const chunk of process.stdin) { input += chunk; requireThat(input.length <= 1048576, 'Container hook input exceeds 1 MiB') }
  const request = JSON.parse(input)
  try {
    const response = await hooks.run(request)
    await writeResponse(request.responseFile, response)
  } catch (error) {
    if (interrupted) { hooks.signal = undefined; await hooks.cleanup(); process.exitCode = 130 }
    else { process.stderr.write(`Sluicework container hook: ${error.message}\n`); process.exitCode = error.code || 1 }
  }
})().catch(() => { process.stderr.write('Sluicework container hook refused invalid input or allocation state\n'); process.exitCode = 1 })
