import { readFile, lstat } from 'node:fs/promises'
import path from 'node:path'
import { pathToFileURL } from 'node:url'
export async function verifyPosts(workspace) {
  const file = path.join(workspace, 'smoke-action-post.jsonl')
  const stat = await lstat(file)
  if (!stat.isFile() || stat.isSymbolicLink() || stat.size > 2048) throw new Error('Invalid smoke post evidence')
  const records = (await readFile(file, 'utf8')).trim().split('\n').map(line => JSON.parse(line))
  const ids = records.map(r => { if (r.post !== true || Object.keys(r).sort().join(',') !== 'id,post') throw new Error('Invalid smoke post evidence'); return r.id }).sort()
  if (JSON.stringify(ids) !== JSON.stringify(['dockerfile-failure', 'dockerfile-success', 'image-success'])) throw new Error('Smoke main/post action coverage incomplete')
  console.log('Verified all three Docker-action post entrypoints')
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try { await verifyPosts(process.env.GITHUB_WORKSPACE) } catch { console.error('Smoke action post verification failed'); process.exitCode = 1 }
}
