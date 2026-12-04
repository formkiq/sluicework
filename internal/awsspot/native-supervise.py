"""Root supervisor for an ordinary one-job runner; observations are not results."""
import json
import os
from pathlib import Path
import signal
import subprocess
import time

from lifecycle import Lifecycle
from flush import flush_diagnostics


def main():
    child = uploader = outbox = None
    deadline = None
    stop = {'reason': None, 'signal': None, 'at': None}
    trace = Lifecycle()

    def note(*args, **kwargs):
        try: trace.record(*args, **kwargs)
        except Exception: pass

    def stopping(sig, _):
        if stop['reason'] is None:
            stop.update(reason='supervisor_signal', signal=sig, at=time.monotonic())

    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(sig, stopping)
    try:
        config = json.loads(Path('/run/sluicework-spot/config.json').read_text())
        deadline = time.monotonic()+max(0, config['expires']-time.time())
        if config.get('hookGrant') is not None:
            try:
                from ack_delivery import Outbox
                outbox = Outbox()
                trace.sink = outbox.put_lifecycle
                uploader = subprocess.Popen(['/usr/bin/python3', str(Path(__file__).with_name('ack_delivery.py'))],
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                    env={'PATH': '/usr/bin:/bin'}, close_fds=True)
            except Exception:
                trace.sink = None
        note('supervisor', 'started')
        if time.monotonic() >= deadline:
            if stop['reason'] is None:
                stop.update(reason='lifetime_expired', at=time.monotonic())
        elif stop['reason'] is None:
            threads = str(config['cpus'])
            env = dict(HOME='/home/runner', USER='runner', LOGNAME='runner', SHELL='/bin/bash', LANG='C.UTF-8',
                PATH='/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin', ACTIONS_RUNNER_HOOK_JOB_STARTED='/usr/local/libexec/sluicework-spot-start.sh',
                CARGO_BUILD_JOBS=threads, CMAKE_BUILD_PARALLEL_LEVEL=threads, MAKEFLAGS='-j'+threads,
                NX_PARALLEL=threads, OMP_NUM_THREADS=threads, OPENBLAS_NUM_THREADS=threads)
            # setpriv and env exec in place: this parent waits on the actual
            # listener, not runuser or run.sh (both fold signal/exit status).
            # No PAM session is required for this systemd-owned one-job VM.
            child = subprocess.Popen(['/usr/bin/setpriv', '--no-new-privs', '--reuid=runner', '--regid=runner', '--init-groups', '--',
                '/usr/bin/env', '-i', *[key+'='+value for key, value in env.items()],
                '/opt/sluicework-runner/bin/Runner.Listener', 'run', '--jitconfig', config['jit']],
                cwd='/opt/sluicework-runner', start_new_session=True, close_fds=True)
            note('listener', 'started')
        signalled = False
        while child is not None:
            # Record a stop observed by this supervisor before touching the
            # child. It proves neither who sent the signal nor GitHub cancel.
            if stop['reason'] is not None and not signalled:
                note('supervisor', 'signal', stop['reason'], sig=stop['signal'] or signal.SIGTERM)
                try: os.killpg(child.pid, signal.SIGTERM)
                except OSError: pass
                signalled = True
            result = child.poll()
            if result is not None:
                if stop['signal'] is not None and not signalled:
                    note('supervisor', 'signal', stop['reason'], sig=stop['signal'])
                    signalled = True
                reason = 'listener_completed' if result == 0 else 'unexpected_exit'
                if stop['reason'] is None:
                    stop.update(reason=reason, at=time.monotonic())
                # A shell's 143 is an exit code, not proof of SIGTERM's source.
                note('listener', 'exited', stop['reason'], code=result if result >= 0 else None,
                    sig=-result if result < 0 else None)
                break
            # Only opt-in delivery reserves a flush interval inside the same
            # original expiry. VM-local mode keeps the full execution window.
            lead = 2 if config.get('hookGrant') is not None else 0
            if stop['reason'] is None and time.monotonic() >= deadline-lead:
                stop.update(reason='lifetime_expiring' if lead else 'lifetime_expired', at=time.monotonic())
            kill_at = min(deadline-(1 if config.get('hookGrant') is not None else 0), (stop['at'] or 0)+5)
            if signalled and time.monotonic() >= kill_at:
                note('listener', 'stop_requested', stop['reason'], sig=signal.SIGKILL)
                try: os.killpg(child.pid, signal.SIGKILL)
                except OSError: pass
                try:
                    result = child.wait(timeout=0.1)
                    note('listener', 'exited', stop['reason'], code=result if result >= 0 else None,
                        sig=-result if result < 0 else None)
                except subprocess.TimeoutExpired: pass
                break
            try: child.wait(timeout=0.1)
            except subprocess.TimeoutExpired: pass
    except Exception:
        if stop['reason'] is None:
            stop.update(reason='unexpected_exit', at=time.monotonic())
        if child is not None:
            try:
                if child.poll() is None: os.killpg(child.pid, signal.SIGKILL)
            except OSError: pass
    finally:
        if child is None and stop['signal'] is not None:
            note('supervisor', 'signal', stop['reason'], sig=stop['signal'])
        note('supervisor', 'poweroff', stop['reason'] or 'unexpected_exit', sig=stop['signal'])
        try:
            flush_diagnostics(lambda final=False: None, uploader, deadline, outbox.seal if outbox else None)
        except Exception: pass
        try: trace.close()
        except Exception: pass
        subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False, timeout=2)


if __name__ == '__main__':
    main()
