"""Shared one-job supervisor. Root-only diagnostics cannot decide job outcomes."""
import json
import os
from pathlib import Path
import pwd
import signal
import subprocess
import time

from collect import Delivery, collect, journal_write, serial_write
from lifecycle import Lifecycle, oom_count


def flush_diagnostics(emit, uploader, deadline, seal=None):
    """Collect, seal, then reserve upload time within one fixed budget."""
    start = time.monotonic()
    until = min(start+1, deadline if deadline is not None else start)
    collect_until = until if uploader is None else start+max(0, until-start)/4
    finished = sealed = False
    result = None

    def drain(final=False):
        try: emit(final=final)
        except Exception: pass

    try:
        drain(final=True)
        while time.monotonic() < collect_until:
            drain()
            remaining = collect_until-time.monotonic()
            if remaining > 0: time.sleep(min(0.02, remaining))
        # This is the last publishable batch. Do not stage a new batch at the
        # end of the upload window, when it cannot possibly be acknowledged.
        drain(final=True)
        if seal is not None:
            try: sealed = seal() is True
            except Exception: pass
        if uploader is not None:
            try: uploader.terminate()
            except Exception: pass
        while uploader is not None and not finished and time.monotonic() < until:
            # The sealed outbox rejects new writes; subsequent observations
            # remain VM-local/best-effort console records, outside the fence.
            drain()
            remaining = until-time.monotonic()
            if remaining > 0:
                try:
                    result = uploader.wait(timeout=min(0.02, remaining))
                    finished = True
                except Exception: pass
            remaining = until-time.monotonic()
            if not finished and remaining > 0: time.sleep(min(0.02, remaining))
        return sealed and finished and result == 0
    finally:
        drain()
        if uploader is not None and not finished:
            try: uploader.kill()
            except Exception: pass


def main(hooks=False):
    assets = Path('/usr/local/libexec/sluicework-docker')
    child = uploader = outbox = None
    delivery, seen = Delivery(), set()
    lifecycle = Lifecycle(journal=journal_write)
    baseline_oom, final_result = oom_count(), None
    stop = {'reason': None, 'signal': None, 'at': None}
    deadline = None
    uid = pwd.getpwnam('runner').pw_uid

    def request_stop(sig, _):
        # First observed initiating event is immutable. A guest signal is not
        # proof of GitHub cancellation or AWS interruption; correlate the run
        # and authenticated EC2 state rather than inventing that provenance.
        if stop['reason'] is None:
            stop.update(reason='supervisor_signal', signal=sig, at=time.monotonic())

    def emit(final=False):
        try: lifecycle.drain()
        except Exception: pass
        if hooks:
            try: delivery.pump(collect('/home/runner/tmp/.sluicework-hook-diagnostics', uid, seen), final=final, deadline=deadline)
            except Exception: pass

    def note(*args, **kwargs):
        try: lifecycle.record(*args, **kwargs)
        except Exception: pass

    signal.signal(signal.SIGTERM, request_stop)
    signal.signal(signal.SIGINT, request_stop)
    signal.signal(signal.SIGHUP, request_stop)
    note('supervisor', 'started')
    try:
        config = json.loads(Path('/run/sluicework-spot/config.json').read_text())
        deadline = time.monotonic()+max(0, config['expires']-time.time())
        delivery.enabled = config.get('hookDiagnosticsConsole') is True
        if delivery.enabled: lifecycle.serial = serial_write
        if config.get('hookGrant') is not None:
            try:
                from ack_delivery import Outbox
                outbox = Outbox()
                lifecycle.sink = outbox.put_lifecycle
                delivery.sink = outbox.put
                uploader = subprocess.Popen(['/usr/bin/python3', str(assets/'ack_delivery.py')], env={'PATH':'/usr/bin:/bin'},
                                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, close_fds=True)
                note('supervisor', 'started')  # Also retained by the opt-in sink.
            except Exception:
                delivery.sink = lifecycle.sink = None
        if time.monotonic() >= deadline:
            stop.update(reason='lifetime_expired', at=time.monotonic())
        else:
            child = subprocess.Popen(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/env', '-i',
                'HOME=/var/lib/sluicework-agent', 'TMPDIR=/var/lib/sluicework-agent/tmp',
                'PATH=/usr/local/bin:/usr/bin:/bin', '/opt/sluicework-runner/run.sh'], cwd='/opt/sluicework-runner', start_new_session=True, close_fds=True)
            note('listener', 'started')
        signalled = False
        while child is not None:
            emit()
            result = child.poll()
            if result is not None:
                final_result = result
                # The worker may have queued its last event between drain and
                # poll. Classify only after receiving that final observation.
                emit()
                reason = 'listener_completed' if result == 0 and lifecycle.worker_exit else 'unexpected_exit'
                if stop['reason'] is None: stop.update(reason=reason, at=time.monotonic())
                note('listener', 'exited', reason, code=result if result >= 0 else None, sig=-result if result < 0 else None)
                break
            # Reserve two seconds inside the maximum lifetime for shutdown and
            # evidence delivery. The independent hard deadline is unchanged.
            if stop['reason'] is None and time.monotonic() >= deadline-2:
                stop.update(reason='lifetime_expiring', at=time.monotonic())
            if stop['reason'] is not None:
                if not signalled:
                    note('supervisor', 'signal', stop['reason'], sig=stop['signal'] or signal.SIGTERM)
                    try: os.killpg(child.pid, signal.SIGTERM)
                    except OSError: pass
                    signalled = True
                if time.monotonic() >= min(deadline, stop['at']+5):
                    note('listener', 'stop_requested', stop['reason'], sig=signal.SIGKILL)
                    try: os.killpg(child.pid, signal.SIGKILL)
                    except OSError: pass
                    try:
                        result = child.wait(timeout=0.2)
                        final_result = result
                        note('listener', 'exited', stop['reason'], code=result if result >= 0 else None, sig=-result if result < 0 else None)
                    except subprocess.TimeoutExpired: pass
                    emit()
                    break
            try: child.wait(timeout=0.1)
            except subprocess.TimeoutExpired: pass
    except Exception:
        if stop['reason'] is None: stop.update(reason='unexpected_exit', at=time.monotonic())
        if child is not None and child.poll() is None:
            try: os.killpg(child.pid, signal.SIGKILL)
            except OSError: pass
    finally:
        try: lifecycle.worker_status(final_result, stop['reason'], baseline_oom)
        except Exception: pass
        note('supervisor', 'poweroff', stop['reason'] or 'unexpected_exit', sig=stop['signal'])
        flush_diagnostics(emit, uploader, deadline, outbox.seal if outbox is not None else None)
        try: lifecycle.close()
        except Exception: pass
        subprocess.run(['/usr/bin/systemctl', 'poweroff', '--no-block'], check=False, timeout=2)
