"""Default-off root fixture. No retry evidence, arbitrary commands or PID input.

Shipped only for a bound synthetic request; never installed into normal images.
The unchanged native supervisor observes the real listener wait status.
"""
import hashlib
import http.client
import json
import os
from pathlib import Path
import pwd
import signal
import stat
import sys
import time

sys.path.insert(0, '/usr/local/libexec/sluicework-native')
from ack_delivery import CloudWatch, accepted_indices, private_config
from collect import canonical, unique_fields

ROOT = Path('/run/sluicework-spot')
MARKER = Path('/opt/sluicework-runner/_work/_temp/sluicework-native-qualification-ready.json')
LISTENER = '/opt/sluicework-runner/bin/Runner.Listener'
FIELDS = ('version', 'mode', 'requestId', 'parentRunId', 'sourceSha', 'workflowSha', 'until', 'afterReadySeconds')
STATUSES = {'armed', 'ready', 'listener_stopped', 'deadline', 'already_claimed', 'unavailable',
            'delivery_denied', 'delivery_accepted', 'delivery_expired', 'delivery_unavailable'}


def bound(config, grant):
    job, context = config['job'], config['hookContext']
    q = job['nativeQualification']
    if set(q) != set(FIELDS) or type(q['version']) is not int or q['version'] != 1 or q['mode'] not in ('listener_loss', 'delivery_probe'): return False
    if type(q['parentRunId']) is not int or q['parentRunId'] <= 0 or type(q['afterReadySeconds']) is not int or not 10 <= q['afterReadySeconds'] <= 120: return False
    if q['requestId'] != job['id'] or q['sourceSha'] != job['sourceSha'] or q['workflowSha'] != job['workflowSha']: return False
    if config['platform'] != 'linux-x64' or not job.get('workerEvidence') or context['nativeLifecycleVersion'] != 'native-lifecycle-v6' or context['imageVersion'] != 'ubuntu24.04-native-lifecycle-v6': return False
    identity = context['backendId']+':'+job['id']
    attempt = job.get('capacityAttempt', 0)
    if type(attempt) is not int or attempt < 0: return False
    if attempt: identity += ':capacity-'+str(attempt)
    encoded = json.dumps({key: q[key] for key in FIELDS}, separators=(',', ':'), ensure_ascii=True).encode()
    identity += ':native-qualification-v1:'+hashlib.sha256(encoded).hexdigest()
    return hashlib.sha256(identity.encode()).hexdigest() == grant['allocationId']


def ready(job, uid):
    fd = None
    directory = None
    try:
        # O_NOFOLLOW applies to every component, not only the runner-owned leaf.
        directory = os.open('/', os.O_RDONLY | os.O_DIRECTORY)
        for component in MARKER.parts[1:-1]:
            next_directory = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=directory)
            os.close(directory)
            directory = next_directory
        fd = os.open(MARKER.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != uid or info.st_nlink != 1 or info.st_size > 512: return False
        value = json.loads(os.read(fd, 513), object_pairs_hook=unique_fields)
        return value == {key: job[key] for key in ('requestId', 'sourceSha', 'workflowSha')}
    except (OSError, ValueError, TypeError): return False
    finally:
        if fd is not None: os.close(fd)
        if directory is not None: os.close(directory)


def process(pid):
    """Identity without command lines (the listener command contains a JIT grant)."""
    path = Path('/proc')/str(pid)
    info = path.stat()
    fields = (path/'stat').read_text().rsplit(')', 1)[1].split()
    return info.st_uid, int(fields[1]), fields[19], os.readlink(path/'exe')


def stop_listener(parent, parent_start, uid, permitted=lambda: True):
    """pidfd prevents PID reuse; only the supervisor's one direct listener."""
    candidates = []
    with os.scandir('/proc') as entries:
        for index, entry in enumerate(entries):
            if index >= 4096: return False
            if not entry.name.isdecimal(): continue
            try:
                owner, ppid, _, exe = process(int(entry.name))
                if owner == uid and ppid == parent and exe == LISTENER: candidates.append(int(entry.name))
            except (OSError, ValueError, IndexError): pass
    if len(candidates) != 1: return False
    fd = os.pidfd_open(candidates[0])
    try:
        owner, ppid, _, exe = process(candidates[0])
        parent_owner, _, start, _ = process(parent)
        if owner != uid or ppid != parent or exe != LISTENER or parent_owner != 0 or start != parent_start or os.getppid() != parent or not permitted(): return False
        signal.pidfd_send_signal(fd, signal.SIGKILL)
        return True
    finally: os.close(fd)


def probe(send, event):
    """Observe a real PutLogEvents response in this fixture process only.

    Bodies and headers never escape. A simulator, expired token, transport error
    or HTTP 200 partial rejection cannot establish an actual AccessDenied.
    """
    observed = {'status': 0, 'code': ''}
    original = http.client.HTTPSConnection
    class Connection(original):
        def getresponse(self):
            response = super().getresponse()
            observed['status'] = response.status
            read = response.read
            def bounded_read(n):
                raw = read(n)
                if response.status == 403 and len(raw) <= 8192:
                    try:
                        kind = json.loads(raw, object_pairs_hook=unique_fields).get('__type', '').split('#')[-1]
                        if kind in ('AccessDenied', 'AccessDeniedException', 'ExpiredToken', 'ExpiredTokenException'):
                            observed['code'] = kind
                    except (ValueError, TypeError, AttributeError): pass
                return raw
            response.read = bounded_read
            return response
    try:
        http.client.HTTPSConnection = Connection
        response = send([event], 0.5)
        if observed['status'] == 403 and observed['code'] in ('AccessDenied', 'AccessDeniedException'): return 'delivery_denied', 403
        if observed['status'] == 403 and observed['code'] in ('ExpiredToken', 'ExpiredTokenException'): return 'delivery_expired', 403
        if observed['status'] == 200 and accepted_indices(response, 1) == {0}: return 'delivery_accepted', 200
        return 'delivery_unavailable', observed['status'] if observed['status'] in (200, 403) else 0
    except Exception: return 'delivery_unavailable', 0
    finally: http.client.HTTPSConnection = original


def record(grant, status, http_status=0):
    if status not in STATUSES or http_status not in (0, 200, 403): raise ValueError('Invalid fixture status')
    return dict(version=1, allocationId=grant['allocationId'], at=int(time.time()*1000), status=status, httpStatus=http_status)


def emit(grant, send, status, http_status=0, observed_at=None):
    value = record(grant, status, http_status)
    if observed_at is not None:
        if type(observed_at) is not int or observed_at < 0: raise ValueError('Invalid observation timestamp')
        value['at'] = observed_at
    try:
        fd = os.open(ROOT/'native-qualification.jsonl', os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'ab') as file:
            info = os.fstat(file.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or info.st_nlink != 1 or stat.S_IMODE(info.st_mode) != 0o600: return False
            data = canonical(value)+b'\n'
            if info.st_size+len(data) <= 8192: file.write(data)
    except OSError: pass
    try:
        envelope = dict(version=1, allocationId=grant['allocationId'], kind='native_qualification', record=value)
        return accepted_indices(send([dict(timestamp=value['at'], message=canonical(envelope).decode())], 0.5), 1) == {0}
    except Exception: return False


def run(config, grant, send):
    import datetime
    q, job = config['job']['nativeQualification'], config['job']
    until = datetime.datetime.fromisoformat(q['until'].replace('Z', '+00:00')).timestamp()
    # This helper never extends any VM, worker, queue or credential deadline.
    end = time.monotonic()+max(0, min(600, until-time.time(), config['expires']-time.time()-2))
    def permitted(): return time.monotonic() < end and time.time() < min(until, config['expires']-2)
    parent = os.getppid()
    owner, _, parent_start, _ = process(parent)
    if owner != 0 or not hasattr(os, 'pidfd_open') or not hasattr(signal, 'pidfd_send_signal'): return
    uid = pwd.getpwnam('runner').pw_uid
    # Durable one-shot claim survives duplicate helpers, never arms a replacement.
    try:
        fd = os.open(ROOT/'native-qualification.claim', os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o600)
        os.close(fd)
    except FileExistsError:
        emit(grant, send, 'already_claimed'); return
    if not emit(grant, send, 'armed') and q['mode'] == 'listener_loss': return
    while permitted():
        if os.getppid() != parent: return
        if ready(job, uid): break
        time.sleep(min(0.1, max(0, end-time.monotonic())))
    else:
        emit(grant, send, 'deadline'); return
    if q['mode'] == 'delivery_probe':
        event = dict(timestamp=int(time.time()*1000), message=canonical(dict(version=1, kind='native_qualification_probe', allocationId=grant['allocationId'])).decode())
        status, code = probe(send, event)
        observed_at = int(time.time()*1000)
        # A denied stream cannot ACK its own denial. Preserve the observation
        # while the operator restores only the approved temporary policy.
        # This independent helper never holds up the supervisor or VM teardown.
        replay_end = min(end, time.monotonic()+30)
        while True:
            if emit(grant, send, status, code, observed_at): return
            if not permitted() or time.monotonic() >= replay_end or os.getppid() != parent: return
            time.sleep(min(0.5, max(0, replay_end-time.monotonic())))
    if not emit(grant, send, 'ready'): return
    fire = time.monotonic()+q['afterReadySeconds']
    while permitted() and time.monotonic() < fire:
        if os.getppid() != parent: return
        time.sleep(min(0.1, max(0, min(end, fire)-time.monotonic())))
    if not permitted():
        emit(grant, send, 'deadline'); return
    emit(grant, send, 'listener_stopped' if stop_listener(parent, parent_start, uid, permitted) else 'unavailable')


def main():
    if os.getuid() != 0: return
    private = private_config(ROOT/'config.json')
    if private is None: return
    config = json.loads((ROOT/'config.json').read_text(), object_pairs_hook=unique_fields)
    grant = private[0]
    if bound(config, grant): run(config, grant, CloudWatch(grant))


if __name__ == '__main__':
    try: main()
    except Exception: pass  # No raw exception can expose credentials or inputs.
