#!/usr/bin/python3
"""One-job native listener: root-owned, bounded evidence; no raw output export."""
import json
import os
from pathlib import Path
import signal
import subprocess
import time

from lifecycle import Lifecycle, oom_count


def main():
    c = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    trace, baseline = Lifecycle(), oom_count()
    child = uploader = outbox = None
    result, stop = None, {'reason': None}
    deadline = time.monotonic()+max(0, c['expires']-time.time())
    def stopping(*_):
        if stop['reason'] is None: stop['reason'] = 'supervisor_signal'
    for sig in (signal.SIGTERM,signal.SIGINT,signal.SIGHUP): signal.signal(sig,stopping)
    try:
        if c.get('hookGrant') is not None:
            try:
                from ack_delivery import Outbox
                outbox = Outbox()
                trace.sink = outbox.put_lifecycle
                uploader = subprocess.Popen(['/usr/bin/python3', str(Path(__file__).with_name('ack_delivery.py'))], env={'PATH':'/usr/bin:/bin'}, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, close_fds=True)
            except Exception: trace.sink = None
        threads = str(c['cpus'])
        env = dict(HOME='/home/runner',ACTIONS_RUNNER_HOOK_JOB_STARTED='/usr/local/libexec/sluicework-spot-start.sh',CARGO_BUILD_JOBS=threads,CMAKE_BUILD_PARALLEL_LEVEL=threads,MAKEFLAGS='-j'+threads,NX_PARALLEL=threads,OMP_NUM_THREADS=threads,OPENBLAS_NUM_THREADS=threads)
        trace.record('supervisor','started')
        child = subprocess.Popen(['runuser','-u','runner','--','setpriv','--no-new-privs','--','env',*[k+'='+v for k,v in env.items()],'/opt/sluicework-runner/run.sh','--jitconfig',c['jit']],cwd='/opt/sluicework-runner',start_new_session=True,close_fds=True)
        trace.record('listener','started')
        while child.poll() is None:
            if time.monotonic() >= deadline-2 and stop['reason'] is None: stop['reason'] = 'lifetime_expiring'
            if stop['reason'] is not None:
                try: os.killpg(child.pid, signal.SIGTERM)
                except OSError: pass
                try: child.wait(timeout=max(0,min(1,deadline-time.monotonic())))
                except subprocess.TimeoutExpired:
                    try: os.killpg(child.pid,signal.SIGKILL)
                    except OSError: pass
                break
            try: child.wait(timeout=0.1)
            except subprocess.TimeoutExpired: pass
        result = child.poll()
    except Exception:
        if child is not None and child.poll() is None:
            try: os.killpg(child.pid,signal.SIGKILL)
            except OSError: pass
    finally:
        try: trace.worker_status(result,stop['reason'],baseline)
        except Exception: pass
        if uploader is not None:
            try:
                from supervise import flush_diagnostics
                flush_diagnostics(lambda **_:None,uploader,deadline,outbox.seal)
            except Exception:
                try: uploader.kill()
                except Exception: pass
        try: trace.close()
        except Exception: pass
        subprocess.run(['systemctl','poweroff','--no-block'],check=False,timeout=2)


if __name__ == '__main__': main()
