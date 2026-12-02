#!/usr/bin/python3
"""Actions-only root supervisor; collect allowlisted diagnostics before shutdown."""
import json
import os
from pathlib import Path
import pwd
import runpy
import subprocess
import time

assets = Path('/usr/local/libexec/sluicework-docker')
collect = runpy.run_path(str(assets/'collect.py'))['collect']
seen = set()
export_console = False
uid = pwd.getpwnam('runner').pw_uid


def emit():
    try:
        records = collect('/home/runner/tmp/.sluicework-hook-diagnostics', uid, seen)
    except Exception:
        records = []
    for record in records:
        line = 'Sluicework hook lifecycle ' + json.dumps(record, separators=(',', ':')) + '\n'
        # Service stdout is the private system journal, never hook stdout.
        try:
            print(line, end='', flush=True)
        except OSError:
            pass
        # Preserve a bounded summary in EC2 serial output if available. No new
        # cloud sink or credentials; operator IAM controls console retrieval.
        if not export_console:
            continue
        try:
            fd = os.open('/dev/console', os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
            try:
                os.write(fd, line.encode())
            finally:
                os.close(fd)
        except OSError:
            pass


try:
    config = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    export_console = config.get('hookDiagnosticsConsole') is True
    child = subprocess.Popen(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/env', '-i',
                              'HOME=/var/lib/sluicework-agent', 'TMPDIR=/var/lib/sluicework-agent/tmp',
                              'PATH=/usr/local/bin:/usr/bin:/bin', '/opt/sluicework-runner/run.sh'], cwd='/opt/sluicework-runner')
    deadline = time.monotonic() + max(1, config['expires']-int(time.time()))
    while child.poll() is None:
        emit()
        if time.monotonic() >= deadline:
            child.kill()
            child.wait(timeout=5)
            break
        try:
            child.wait(timeout=2)
        except subprocess.TimeoutExpired:
            pass
finally:
    emit()
    subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False)
