// Actions-only hook boundary. Raw input and error messages never enter diagnostics.
;(async () => {
  const fs = require('node:fs/promises')
  const { addAbortSignal } = require('node:stream')
  const { Hooks, writeResponse } = await import('./engine.mjs')
  const { requireThat } = await import('./policy.mjs')
  const { openDiagnostics, invokeHook } = await import('./diagnostics.mjs')
  const controller = new AbortController()
  let received = null, code = 1
  const handlers = new Map(['SIGTERM', 'SIGINT', 'SIGHUP'].map(signal => [signal, () => { received ||= signal; controller.abort() }]))
  for (const [signal, handler] of handlers) process.on(signal, handler)
  const journal = await openDiagnostics()
  try {
    code = await invokeHook({ journal, receivedSignal: () => received,
      loadHooks: async () => {
        const file = '/opt/sluicework-worker/expected-job.json'
        const stat = await fs.lstat(file)
        requireThat(stat.isFile() && stat.uid === 0 && !(stat.mode & 0o022), 'Unprotected container allocation contract')
        return new Hooks(JSON.parse(await fs.readFile(file, 'utf8')), { signal: controller.signal })
      },
      readInput: async () => {
        addAbortSignal(controller.signal, process.stdin)
        process.stdin.setEncoding('utf8')
        let input = ''
        for await (const chunk of process.stdin) { input += chunk; requireThat(input.length <= 1048576, 'Container hook input exceeds 1 MiB') }
        return JSON.parse(input)
      }, respond: writeResponse })
  } finally {
    try { await journal.close() } catch { if (!code) code = 1 }
    for (const [signal, handler] of handlers) process.removeListener(signal, handler)
    process.exitCode = code
  }
  if (code) process.stderr.write('Sluicework container hook failed; consult private lifecycle diagnostics\n')
})().catch(() => { process.stderr.write('Sluicework container hook refused invalid input, allocation or diagnostic state\n'); process.exitCode = 1 })
