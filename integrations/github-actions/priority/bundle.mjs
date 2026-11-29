// Small portable artifact contract for repositories without Rust Lambda bundles.
import { createHash } from 'node:crypto'
import { readFileSync, readdirSync, lstatSync, mkdirSync, copyFileSync, writeFileSync } from 'node:fs'
import { resolve, relative, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { verifyExecution } from './execution.mjs'
const hash = (file) => createHash('sha256').update(readFileSync(file)).digest('hex')
function requireThat(v, m) {
  if (!v) throw new Error(m)
}
function files(root) {
  requireThat(
    lstatSync(root).isDirectory() && !lstatSync(root).isSymbolicLink(),
    'Bundle roots must be real directories',
  )
  const found = []
  const visit = (dir) => {
    for (const entry of readdirSync(dir)) {
      const file = join(dir, entry),
        st = lstatSync(file)
      requireThat(!st.isSymbolicLink(), 'Bundle symlinks are forbidden')
      if (st.isDirectory()) visit(file)
      else {
        requireThat(st.isFile(), 'Only regular bundle files are allowed')
        found.push(relative(root, file).split('\\').join('/'))
      }
    }
  }
  visit(root)
  return found.sort()
}
export function bundle(mode, root, config, identity) {
  requireThat(
    /^[a-f0-9]{40}$/.test(identity.sourceSha || '') &&
      /^[1-9][0-9]*$/.test(identity.runId || '') &&
      /^[\w.-]+\/[\w.-]+$/.test(identity.repository || ''),
    'Invalid build identity',
  )
  const allowed = (p) =>
    typeof p === 'string' &&
    !p.startsWith('/') &&
    !p.split('/').some((s) => s === '..' || s === '.' || !s) &&
    config.roots.some((r) => p.startsWith(r + '/'))
  requireThat(
    Array.isArray(config.roots) && config.roots.every((r) => /^[\w.-]+$/.test(r)) && config.roots.length > 0,
    'Invalid bundle roots',
  )
  if (config.executionContract === 1) {
    requireThat(['linux-x64', 'linux-arm64'].includes(identity.executionPlatform), 'Missing trusted execution platform')
    requireThat(typeof identity.artifactTarget === 'string' && identity.artifactTarget === (config.artifactTarget || ''), 'Artifact target differs from trusted configuration')
    if (mode === 'create') verifyExecution(identity.executionPlatform)
  }
  if (mode === 'create') {
    mkdirSync(root, { recursive: true })
    requireThat(files(root).length === 0, 'Bundle output must start empty')
    const selected = config.roots.flatMap((r) => files(r).map((p) => r + '/' + p)).sort()
    requireThat(selected.length > 0 && selected.length < 20000, 'Unexpected build output count')
    const hashes = {}
    for (const path of selected) {
      requireThat(allowed(path), 'Invalid output path')
      const dest = join(root, path)
      mkdirSync(resolve(dest, '..'), { recursive: true })
      copyFileSync(path, dest)
      hashes[path] = hash(dest)
    }
    for (const [file, target] of Object.entries(config.nativeArtifacts || {})) {
      requireThat(selected.includes(file) && target === identity.artifactTarget, 'Native artifact target differs from build contract')
      verifyNativeArtifact(join(root, file), target, identity.executionPlatform)
    }
    writeFileSync(join(root, 'manifest.json'), JSON.stringify({ version: 1, ...identity, files: hashes }))
  } else {
    requireThat(mode === 'verify', 'Unknown bundle operation')
    const manifest = JSON.parse(readFileSync(join(root, 'manifest.json'), 'utf8'))
    requireThat(
      manifest.version === 1 &&
        manifest.sourceSha === identity.sourceSha &&
        manifest.runId === identity.runId &&
        manifest.repository === identity.repository,
      'Artifact belongs to another build',
    )
    if (config.executionContract === 1) requireThat(manifest.executionPlatform === identity.executionPlatform && manifest.artifactTarget === identity.artifactTarget, 'Artifact runner platform or target differs from authenticated receipt')
    const listed = Object.keys(manifest.files || {}).sort(),
      actual = files(root).filter((p) => p !== 'manifest.json')
    requireThat(
      listed.length > 0 && listed.length < 20000 && JSON.stringify(listed) === JSON.stringify(actual),
      'Bundle contains missing or unlisted files',
    )
    for (const path of listed)
      requireThat(allowed(path) && manifest.files[path] === hash(join(root, path)), 'Bundle path or hash differs')
    for (const [file, target] of Object.entries(config.nativeArtifacts || {})) {
      requireThat(listed.includes(file) && target === identity.artifactTarget, 'Native artifact target differs from trusted configuration')
      verifyNativeArtifact(join(root, file), target, identity.executionPlatform)
    }
    for (const required of config.required || [])
      requireThat(listed.includes(required), 'Required build output is missing')
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    bundle(
      process.argv[2],
      process.argv[3] || '.sluicework-bundle',
      JSON.parse(readFileSync('.github/sluicework-bundle.json', 'utf8')),
      {
        repository: process.env.GITHUB_REPOSITORY,
        sourceSha: process.env.SOURCE_SHA,
        runId: process.env.BUILD_RUN_ID || process.env.GITHUB_RUN_ID,
        ...(process.env.EXECUTION_PLATFORM ? { executionPlatform: process.env.EXECUTION_PLATFORM, artifactTarget: process.env.ARTIFACT_TARGET || '' } : {}),
      },
    )
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}

export function verifyNativeArtifact(file, target, runnerPlatform) {
  const data = readFileSync(file)
  const machine = target.startsWith('x86_64-') ? 62 : target.startsWith('aarch64-') ? 183 : 0
  requireThat(machine && target.includes('-linux-') && (target.endsWith('-gnu') || target.endsWith('-musl')) && data.length >= 64 && data.subarray(0, 4).equals(Buffer.from([127,69,76,70])) && data[4] === 2 && data[5] === 1 && [0, 3].includes(data[7]) && [2, 3].includes(data.readUInt16LE(16)), 'Expected a 64-bit little-endian Linux ELF artifact')
  requireThat(data.readUInt16LE(18) === machine, 'ELF machine differs from the artifact target')
  requireThat(['linux-x64', 'linux-arm64'].includes(runnerPlatform), 'Invalid build runner platform')
  const offset = Number(data.readBigUInt64LE(32)), size = data.readUInt16LE(54), count = data.readUInt16LE(56)
  requireThat(Number.isSafeInteger(offset) && size >= 56 && count <= 1024 && offset + size * count <= data.length, 'Invalid ELF program headers')
  let loadable = false
  for (let i = 0; i < count; i++) {
    const start = offset + size * i
    if (data.readUInt32LE(start) === 1) loadable = true
    if (data.readUInt32LE(start) !== 3) continue
    const begin = Number(data.readBigUInt64LE(start + 8)), length = Number(data.readBigUInt64LE(start + 32))
    requireThat(Number.isSafeInteger(begin) && length > 0 && length <= 4096 && begin + length <= data.length, 'Invalid ELF interpreter')
    const interpreter = data.subarray(begin, begin + length).toString().replace(/\0$/, '')
    if (target.endsWith('-musl')) requireThat(interpreter === (machine === 62 ? '/lib/ld-musl-x86_64.so.1' : '/lib/ld-musl-aarch64.so.1'), 'ELF interpreter differs from the musl target')
    else if (target.endsWith('-gnu')) requireThat(interpreter === (machine === 62 ? '/lib64/ld-linux-x86-64.so.2' : '/lib/ld-linux-aarch64.so.1'), 'ELF interpreter differs from the GNU target')
    else throw new Error('Configure an explicit supported native runtime target')
  }
  requireThat(loadable, 'ELF artifact has no loadable segment')
}
