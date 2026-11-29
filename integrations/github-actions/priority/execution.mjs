// Run as the first build guard. A label or cross-compile target is not a host proof.
import { platform, arch } from 'node:os'
import { pathToFileURL } from 'node:url'
export function verifyExecution(expected, host = { os: platform(), arch: arch() }, env = process.env) {
  const choices = { 'linux-x64': ['linux', 'x64', 'X64'], 'linux-arm64': ['linux', 'arm64', 'ARM64'] }
  const selected = choices[expected]
  if (!selected || host.os !== selected[0] || host.arch !== selected[1] ||
      (env.RUNNER_OS && env.RUNNER_OS !== 'Linux') ||
      (env.RUNNER_ARCH && env.RUNNER_ARCH !== selected[2]))
    throw new Error('Actual runner architecture differs from the accepted execution platform')
  return expected
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try { verifyExecution(process.argv[2] || process.env.EXECUTION_PLATFORM) }
  catch (error) { console.error(error.message); process.exitCode = 1 }
}
