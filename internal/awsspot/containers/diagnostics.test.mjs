import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, readFile, readdir, realpath, rm, chmod, symlink } from 'node:fs/promises'
import { spawn } from 'node:child_process'
import os from 'node:os'
import path from 'node:path'
import { openDiagnostics, diagnosticRecord, invokeHook } from './diagnostics.mjs'
import { CommandFailure, dockerCommand } from './engine.mjs'

async function directory(t) {
  const root = await realpath(await mkdtemp(path.join(os.tmpdir(), 'sw-private-hook-')))
  t.after(() => rm(root, { recursive: true, force: true }))
  return `${root}/diagnostics`
}
const child = source => (_file, _args, settings) => spawn(process.execPath, ['-e', source], settings)
test('Docker client records exit, signal, timeout, abort and output overflow without copying payload', async () => {
  await assert.rejects(dockerCommand([], { spawnProcess: child('process.exit(7)') }), e => e.code === 7 && e.reason === 'exit')
  await assert.rejects(dockerCommand([], { spawnProcess: child('process.kill(process.pid,"SIGTERM")') }), e => e.signal === 'SIGTERM' && e.reason === 'signal')
  await assert.rejects(dockerCommand([], { timeout: 100, killGraceMs: 20, spawnProcess: child('process.on("SIGTERM",()=>{});setInterval(()=>{},1000)') }), e => e.reason === 'timeout' && ['SIGKILL', 'SIGTERM'].includes(e.signal))
  const controller = new AbortController()
  const pending = dockerCommand([], { signal: controller.signal, killGraceMs: 20, spawnProcess: child('setInterval(()=>{},1000)') })
  setTimeout(() => controller.abort('synthetic-secret-abort-reason'), 50)
  await assert.rejects(pending, e => e.reason === 'aborted' && !e.message.includes('synthetic-secret'))
  await assert.rejects(dockerCommand([], { spawnProcess: child('process.stdout.write("a".repeat(1100000));setInterval(()=>{},1000)') }), e => e.reason === 'overflow')
  await assert.rejects(dockerCommand([], { spawnProcess: () => { throw new Error('synthetic-secret-spawn') } }), e => e.reason === 'spawn' && e.code === 125)
})
test('private records are bounded, owner-only, reject links and strip all unknown/raw fields', async t => {
  const dir = await directory(t)
  for (let i = 0; i < 70; i++) {
    const journal = await openDiagnostics(dir)
    await journal.write({ phase: 'run_script_step', state: 'finished', startedAt: Date.now(), elapsedMs: 10, reason: 'exit', exitCode: 7,
      input: 'synthetic-secret', environment: { TOKEN: 'synthetic-secret' }, message: 'synthetic-secret', cleanup: { status: 'failed', message: 'synthetic-secret' } })
    await journal.close()
  }
  const names = await readdir(dir); assert.equal(names.length, 64)
  for (const name of names) {
    const data = await readFile(`${dir}/${name}`, 'utf8')
    assert.ok(data.length < 2048 && !data.includes('synthetic-secret'))
  }
  await chmod(dir, 0o755)
  await assert.rejects(openDiagnostics(dir), /Unprotected/)
  await chmod(dir, 0o700)
  const linked = `${path.dirname(dir)}/link`; await symlink(dir, linked)
  await assert.rejects(openDiagnostics(linked), /Unprotected/)
  assert.equal(diagnosticRecord({ phase: 'synthetic-secret' }).phase, 'invalid_input')
})
test('invocation records primary failure and cleanup failure separately, including received signal', async () => {
  const records = [], original = new CommandFailure(7)
  const hooks = { cleanupOutcome: { status: 'failed', reason: 'exit', exitCode: 9 },
    async run() { throw original }, async cleanupAfter(action) { try { await action() } catch {} }, async cleanup() { throw new CommandFailure(9) } }
  const code = await invokeHook({ loadHooks: async () => hooks, readInput: async () => ({ command: 'run_container_step', args: { password: 'synthetic-secret' } }),
    respond: async () => {}, journal: { write: async r => records.push(diagnosticRecord(r)) }, receivedSignal: () => 'SIGTERM' })
  assert.equal(code, 7)
  const final = records.at(-1)
  assert.equal(final.phase, 'run_container_step'); assert.equal(final.receivedSignal, 'SIGTERM')
  assert.equal(final.exitCode, 7); assert.equal(final.cleanup.exitCode, 9); assert.equal(final.cleanup.status, 'failed')
  assert.ok(!JSON.stringify(records).includes('synthetic-secret'))
})
test('input/response failures and incomplete starts are recorded without input contents', async () => {
  for (const where of ['read', 'response']) {
    const records = []
    const code = await invokeHook({ loadHooks: async () => ({ run: async () => ({}), cleanupOutcome: { status: 'not_requested' } }),
      readInput: async () => { if (where === 'read') throw new Error('synthetic-secret'); return { command: 'run_script_step' } },
      respond: async () => { if (where === 'response') throw new Error('synthetic-secret') },
      journal: { write: async r => records.push(diagnosticRecord(r)) } })
    assert.equal(code, 1); assert.equal(records[0].state, 'started'); assert.equal(records.at(-1).state, 'finished')
    assert.ok(!JSON.stringify(records).includes('synthetic-secret'))
  }
})

test('diagnostic open, phase writes, final write and close failures never change hook results', async () => {
  for (const failure of ['open', 'initial', 'final', 'close']) for (const exit of [0, 7]) {
    let ran = 0, responded = 0
    const failing = () => { throw Object.assign(new Error('synthetic-secret-disk-full'), { code: 'ENOSPC' }) }
    const journal = {
      write: async record => { if (failure === 'initial' || failure === 'final' && record.state === 'finished') failing() },
      close: async () => { if (failure === 'close') failing() }
    }
    const code = await invokeHook({ openJournal: async () => { if (failure === 'open') failing(); return journal },
      loadHooks: async () => ({ run: async () => { ran++; if (exit) throw new CommandFailure(exit); return {} }, cleanupOutcome: { status: 'not_requested' } }),
      readInput: async () => ({ command: 'run_script_step' }), respond: async () => { responded++ } })
    assert.equal(code, exit, `${failure} changed actual result`)
    assert.equal(ran, 1); assert.equal(responded, exit ? 0 : 1)
  }
})

test('response failure is explicitly diagnosed without raw errors', async () => {
  const records = []
  const code = await invokeHook({ loadHooks: async () => ({ run: async () => ({}) }),
    readInput: async () => ({ command: 'run_container_step' }),
    respond: async () => { throw new Error('synthetic-secret-path') },
    journal: { write: async r => records.push(diagnosticRecord(r)) } })
  assert.equal(code, 1); assert.equal(records.at(-1).operation, 'write_response')
  assert.ok(!JSON.stringify(records).includes('synthetic-secret'))
})
