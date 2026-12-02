// Render only reviewed fixture files; no Docker, registry, AWS or GitHub calls.
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
const source = path.join(path.dirname(fileURLToPath(import.meta.url)), 'smoke')
export async function prepareSmoke(image, output) {
  if (typeof image !== 'string' || !/^[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}$/.test(image) || /[\r\n]/.test(image)) throw new Error('Reviewed digest-pinned smoke image required')
  if (!path.isAbsolute(output)) throw new Error('Absolute new output directory required')
  await mkdir(output, { mode: 0o700 }) // EEXIST prevents overwriting a checkout.
  for (const name of ['worker.fragment.yml', 'coordinator.example.yml', 'infrastructure.fragment.json', 'stack-parameters.fragment.json', 'completion.fragment.yml', 'image.Dockerfile',
    'dockerfile-action/Dockerfile', 'dockerfile-action/action.yml', 'dockerfile-action/entrypoint.sh', 'dockerfile-action/post.sh',
    'image-action/action.yml', 'post-check/action.yml', 'post-check/main.mjs', 'post-check/verify.mjs']) {
    await mkdir(path.dirname(path.join(output, name)), { recursive: true })
    const text = (await readFile(path.join(source, name), 'utf8')).replaceAll('REVIEWED_SMOKE_IMAGE', image)
    await writeFile(path.join(output, name), text, { mode: name.endsWith('.sh') ? 0o755 : 0o644, flag: 'wx' })
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try { await prepareSmoke(process.argv[2], process.argv[3]) } catch { console.error('Smoke fixture rendering failed; provide a reviewed image digest and a new absolute output directory'); process.exitCode = 1 }
}
