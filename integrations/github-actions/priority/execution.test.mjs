import test from 'node:test'
import assert from 'node:assert/strict'
import { verifyExecution } from './execution.mjs'
import { authenticateWorkerArtifact } from './queue.mjs'
import { verifyNativeArtifact, bundle } from './bundle.mjs'
import { verifyNativeHandoff } from './handoff.mjs'
import { createHash } from 'node:crypto'
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
test('execution guard checks actual OS/CPU and runner labels before build steps', () => {
  for (const [platform, arch, label] of [['linux-x64', 'x64', 'X64'], ['linux-arm64', 'arm64', 'ARM64']]) {
    assert.equal(verifyExecution(platform, { os: 'linux', arch }, { RUNNER_OS: 'Linux', RUNNER_ARCH: label }), platform)
    assert.throws(() => verifyExecution(platform, { os: 'darwin', arch }, {}))
    assert.throws(() => verifyExecution(platform, { os: 'linux', arch: arch === 'x64' ? 'arm64' : 'x64' }, {}))
    assert.throws(() => verifyExecution(platform, { os: 'linux', arch }, { RUNNER_ARCH: 'wrong' }))
  }
})
function elf(machine) {
  const data = Buffer.alloc(120)
  Buffer.from([127, 69, 76, 70, 2, 1]).copy(data)
  data.writeUInt16LE(2, 16); data.writeUInt16LE(machine, 18); data.writeBigUInt64LE(64n, 32); data.writeUInt16LE(56, 54); data.writeUInt16LE(1, 56); data.writeUInt32LE(1, 64)
  return data
}
test('binary target and build runner are verified independently, including allowed cross-compiles', () => {
  const dir = mkdtempSync(join(tmpdir(), 'sw-native-'))
  try {
    const file = join(dir, 'bootstrap')
    writeFileSync(file, elf(62))
    verifyNativeArtifact(file, 'x86_64-unknown-linux-musl', 'linux-x64')
    verifyNativeArtifact(file, 'x86_64-unknown-linux-musl', 'linux-arm64')
    assert.throws(() => verifyNativeArtifact(file, 'aarch64-unknown-linux-musl', 'linux-x64'))
    writeFileSync(file, 'not an ELF'); assert.throws(() => verifyNativeArtifact(file, 'x86_64-unknown-linux-musl', 'linux-x64'))
  } finally { rmSync(dir, { recursive: true, force: true }) }
})
test('wrong artifact target, runner metadata and archive digest fail before deployment', () => {
  const dir = mkdtempSync(join(tmpdir(), 'sw-target-'))
  try {
    mkdirSync(join(dir, 'dist'))
    const data = elf(62), identity = { sourceSha: 'a'.repeat(40), repository: 'example/application', runId: '12', executionPlatform: 'linux-x64', artifactTarget: 'x86_64-unknown-linux-musl' }
    writeFileSync(join(dir, 'dist/bootstrap'), data)
    const digest = createHash('sha256').update(data).digest('hex')
    writeFileSync(join(dir, 'manifest.json'), JSON.stringify({ version: 1, ...identity, files: { 'dist/bootstrap': digest } }))
    const config = { roots: ['dist'], executionContract: 1, artifactTarget: identity.artifactTarget, nativeArtifacts: { 'dist/bootstrap': identity.artifactTarget } }
    bundle('verify', dir, config, identity)
    assert.throws(() => bundle('verify', dir, config, { ...identity, executionPlatform: 'linux-arm64' }))
    assert.throws(() => bundle('verify', dir, config, { ...identity, artifactTarget: 'aarch64-unknown-linux-musl' }))
    const receipt = { repository: identity.repository, sourceSha: identity.sourceSha, execution: { platform: identity.executionPlatform, artifactTarget: identity.artifactTarget }, child: { id: 12, executionPlatform: identity.executionPlatform, artifactTarget: identity.artifactTarget, artifactId: 44, artifactDigest: 'sha256:' + digest } }
    authenticateWorkerArtifact(receipt, data)
    verifyNativeHandoff(receipt, data, dir, config)
    assert.throws(() => verifyNativeHandoff({ ...receipt, sourceSha: 'b'.repeat(40) }, data, dir, config))
    assert.throws(() => authenticateWorkerArtifact(receipt, Buffer.from('changed archive')))
  } finally { rmSync(dir, { recursive: true, force: true }) }
})

test('native ELF target verification rejects a GNU interpreter for musl outputs', () => {
  const dir = mkdtempSync(join(tmpdir(), 'sw-interpreter-'))
  try {
    const path = '/lib64/ld-linux-x86-64.so.2', data = Buffer.alloc(256), file = join(dir, 'bootstrap')
    elf(62).copy(data)
    data.writeUInt16LE(2, 56); data.writeUInt32LE(3, 120); data.writeBigUInt64LE(176n, 128); data.writeBigUInt64LE(BigInt(path.length + 1), 152)
    data.write(path, 176)
    writeFileSync(file, data)
    verifyNativeArtifact(file, 'x86_64-unknown-linux-gnu', 'linux-x64')
    assert.throws(() => verifyNativeArtifact(file, 'x86_64-unknown-linux-musl', 'linux-x64'))
  } finally { rmSync(dir, { recursive: true, force: true }) }
})
