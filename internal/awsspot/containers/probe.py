#!/usr/bin/python3
"""Overlay: preserve v1 isolation probes, then exercise the container hooks."""
import contextlib
import io
import hashlib
import stat
import json
from pathlib import Path
import runpy
import subprocess

assets = Path('/usr/local/libexec/sluicework-docker')
output = io.StringIO()
with contextlib.redirect_stdout(output):
    runpy.run_path(str(assets/'shell-probe.py'), run_name='__main__')
report = json.loads(output.getvalue())
# The runner's bundled Node is pinned with the checksummed official package.
binary = Path('/usr/local/share/sluicework/container-busybox')
meta = binary.lstat()
manifest = json.loads(Path('/etc/sluicework/docker-image.json').read_text())
if not stat.S_ISREG(meta.st_mode) or meta.st_uid != 0 or meta.st_mode & 0o022 or hashlib.sha256(binary.read_bytes()).hexdigest() != manifest.get('containerProbeSHA256'):
    raise RuntimeError('Container readiness binary differs from reviewed image')
result = subprocess.run(['/opt/sluicework-worker/externals/node24/bin/node', str(assets/'preflight.mjs')], check=True, capture_output=True, text=True, timeout=180)
report.update(json.loads(result.stdout.splitlines()[-1]))
report['profile'] = 'x64-actions-containers'
print(json.dumps(report))
