import { constants } from 'node:fs'
import { lstat, mkdir, open, readdir, realpath, unlink } from 'node:fs/promises'
import { randomBytes } from 'node:crypto'

export const diagnosticDirectory = '/home/runner/tmp/.sluicework-hook-diagnostics'
export const phases = ['load_contract', 'read_input', 'invalid_input', 'prepare_job', 'run_script_step', 'run_container_step', 'cleanup_job']
export const operations = ['none', 'pull', 'build', 'create', 'start', 'start_attach', 'inspect', 'inspect_exit', 'exec', 'network', 'cleanup', 'write_response']
export const signals = { SIGHUP: 1, SIGINT: 2, SIGQUIT: 3, SIGILL: 4, SIGABRT: 6, SIGBUS: 7, SIGFPE: 8, SIGKILL: 9, SIGUSR1: 10, SIGSEGV: 11, SIGUSR2: 12, SIGPIPE: 13, SIGALRM: 14, SIGTERM: 15, SIGXCPU: 24, SIGXFSZ: 25, SIGSYS: 31 }
const reasons = ['pending', 'success', 'exit', 'signal', 'aborted', 'timeout', 'overflow', 'spawn', 'validation_or_internal']
const integer = (value, max) => Number.isInteger(value) && value >= 0 && value <= max ? value : null
export function failureDetails(error) {
  return { reason: error?.name === 'AbortError' ? 'aborted' : reasons.includes(error?.reason) ? error.reason : 'validation_or_internal',
    exitCode: integer(error?.exitCode ?? error?.code ?? (error?.name === 'AbortError' ? 130 : null), 255), signal: Object.hasOwn(signals, error?.signal) ? error.signal : null }
}
export function diagnosticRecord(value) {
  const cleanup = value.cleanup || {}
  return { version: 2, operation: operations.includes(value.operation) ? value.operation : 'none', phase: phases.includes(value.phase) ? value.phase : 'invalid_input',
    state: value.state === 'finished' ? 'finished' : 'started', startedAt: integer(value.startedAt, 9999999999999),
    elapsedMs: integer(value.elapsedMs, 86400000), reason: reasons.includes(value.reason) ? value.reason : 'validation_or_internal',
    exitCode: integer(value.exitCode, 255), signal: Object.hasOwn(signals, value.signal) ? value.signal : null,
    receivedSignal: Object.hasOwn(signals, value.receivedSignal) ? value.receivedSignal : null,
    cleanup: { operation: operations.includes(cleanup.operation) ? cleanup.operation : 'none', status: ['not_requested', 'running', 'succeeded', 'failed'].includes(cleanup.status) ? cleanup.status : 'not_requested',
      ...failureDetails(cleanup) } }
}
// No caller-controlled names, append streams or links. At most 64 records of
// <= 2 KiB survive in the job-private directory; the VM is still single-job.
export async function openDiagnostics(directory = diagnosticDirectory) {
  try { await mkdir(directory, { mode: 0o700 }) } catch (error) { if (error.code !== 'EEXIST') throw error }
  const info = await lstat(directory)
  if (!info.isDirectory() || info.isSymbolicLink() || info.uid !== process.getuid() || (info.mode & 0o7777) !== 0o700 || await realpath(directory) !== directory) throw new Error('Unprotected hook diagnostic directory')
  const names = await readdir(directory)
  if (names.length > 128) throw new Error('Hook diagnostic directory exceeds limit')
  const pattern = /^\d{13}-\d+-[a-f0-9]{16}\.json$/
  const records = names.filter(name => pattern.test(name)).sort()
  for (const name of records.slice(0, Math.max(0, records.length - 63))) {
    const file = await lstat(`${directory}/${name}`)
    if (!file.isFile() || file.isSymbolicLink() || file.uid !== process.getuid() || file.nlink !== 1) throw new Error('Unprotected hook diagnostic file')
    await unlink(`${directory}/${name}`)
  }
  const name = `${Date.now()}-${process.pid}-${randomBytes(8).toString('hex')}.json`
  const file = await open(`${directory}/${name}`, constants.O_CREAT | constants.O_EXCL | constants.O_WRONLY | constants.O_NOFOLLOW, 0o600)
  return { async write(value) {
    const data = JSON.stringify(diagnosticRecord(value)) + '\n'
    if (Buffer.byteLength(data) > 2048) throw new Error('Hook diagnostic record exceeds limit')
    await file.write(data, 0, 'utf8'); await file.truncate(Buffer.byteLength(data)); await file.sync()
  }, async close() { await file.close() } }
}

// All failures, including input/response errors, pass through this boundary.
// A cleanup error is recorded separately and never replaces the primary error.
export async function invokeHook({ loadHooks, readInput, respond, journal, openJournal = openDiagnostics, receivedSignal = () => null, now = () => performance.now() }) {
  const startedAt = Date.now(), start = now()
  let phase = 'load_contract', operation = 'none', hooks, primary, failed = false
  // Diagnostics are optional telemetry, including unsafe/unavailable storage.
  // Refusing a destination must not prevent or change a valid hook execution.
  try { journal ||= await openJournal() } catch { journal = null }
  let writable = true
  const write = async (state, extra = {}) => {
    if (!writable) return
    try { await journal?.write({ phase, operation, state, startedAt, reason: 'pending', elapsedMs: Math.min(86400000, Math.max(0, Math.floor(now() - start))), ...extra }) }
    catch { writable = false }
  }
  try {
    try {
      await write('started'); hooks = await loadHooks()
      hooks.onOperation = async (value, cleaning) => { if (!cleaning) operation = value; await write('started', { cleanup: hooks.cleanupOutcome }) }
      hooks.onCleanup = async outcome => { try { await write('started', { cleanup: outcome, receivedSignal: receivedSignal() }) } catch {} }
      phase = 'read_input'; await write('started')
      const input = await readInput()
      phase = phases.slice(3).includes(input?.command) ? input.command : 'invalid_input'
      await write('started')
      const response = await hooks.run(input)
      if (receivedSignal()) throw Object.assign(new Error('Hook interrupted'), { code: 128 + signals[receivedSignal()], reason: 'aborted', signal: receivedSignal() })
      operation = 'write_response'; await write('started', { cleanup: hooks.cleanupOutcome })
      await respond(input.responseFile, response)
    } catch (error) { primary = error; failed = true }
    if (receivedSignal() && hooks) {
      hooks.signal = undefined
      try { await hooks.cleanupAfter(() => hooks.cleanup(), true) } catch (error) { hooks.cleanupOutcome = { status: 'failed', ...failureDetails(error) } }
    }
    const interrupted = receivedSignal()
    const cause = failed ? failureDetails(primary) : interrupted ? { reason: 'aborted', exitCode: 128 + signals[interrupted], signal: null } : { reason: 'success', exitCode: 0, signal: null }
    const code = failed ? (cause.exitCode || 1) : interrupted ? 128 + signals[interrupted] : 0
    if (interrupted && cause.reason === 'aborted') cause.exitCode = 128 + signals[interrupted]
    await write('finished', { ...cause, operation: operations.includes(primary?.operation) ? primary.operation : operation, exitCode: interrupted && cause.reason === 'aborted' ? cause.exitCode : code,
      receivedSignal: interrupted, cleanup: hooks?.cleanupOutcome })
    return interrupted && cause.reason === 'aborted' ? cause.exitCode : code
  } finally { try { await journal?.close?.() } catch {} }
}
