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
import re
import signal
import ssl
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
SERVICE_CODES = {'AccessDenied', 'AccessDeniedException', 'ExpiredToken', 'ExpiredTokenException',
                 'UnrecognizedClientException', 'InvalidClientTokenId', 'InvalidSignatureException',
                 'SignatureDoesNotMatch', 'InvalidParameterException', 'ResourceNotFoundException',
                 'ThrottlingException', 'ServiceUnavailableException'}
PROBE_REASONS = {'not_probed', 'accepted', 'access_denied', 'expired_credentials', 'timeout',
                 'transport_error', 'incomplete_response', 'malformed_response', 'unexpected_http_status',
                 'service_error', 'partial_rejection', 'unexpected_error'}
UNAVAILABLE_REASONS = PROBE_REASONS-{'not_probed', 'accepted', 'access_denied', 'expired_credentials'}


def bound(config, grant):
    job, context = config['job'], config['hookContext']
    q = job['nativeQualification']
    if set(q) != set(FIELDS) or type(q['version']) is not int or q['version'] != 2 or q['mode'] not in ('listener_loss', 'delivery_probe'): return False
    if type(q['parentRunId']) is not int or q['parentRunId'] <= 0 or type(q['afterReadySeconds']) is not int or not 10 <= q['afterReadySeconds'] <= 120: return False
    if q['requestId'] != job['id'] or q['sourceSha'] != job['sourceSha'] or q['workflowSha'] != job['workflowSha']: return False
    if config['platform'] != 'linux-x64' or not job.get('workerEvidence') or context['nativeLifecycleVersion'] != 'native-lifecycle-v6' or context['imageVersion'] != 'ubuntu24.04-native-lifecycle-v6': return False
    identity = context['backendId']+':'+job['id']
    attempt = job.get('capacityAttempt', 0)
    if type(attempt) is not int or attempt < 0: return False
    if attempt: identity += ':capacity-'+str(attempt)
    encoded = json.dumps({key: q[key] for key in FIELDS}, separators=(',', ':'), ensure_ascii=True).encode()
    identity += ':native-qualification-v2:'+hashlib.sha256(encoded).hexdigest()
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


def service_code(body):
    """Only fixed code names escape; namespaces, messages and unknown text do not."""
    values = []
    for key in ('__type', 'code', 'Code'):
        if key not in body: continue
        value = body[key]
        if not isinstance(value, str) or not 1 <= len(value) <= 256: raise ValueError('Malformed error code')
        # AWS JSON errors may prefix the code with a namespace. Never export it.
        if not re.fullmatch(r'(?:[A-Za-z0-9_.-]+#)?[A-Za-z0-9]+', value): raise ValueError('Malformed error code')
        values.append(value.rsplit('#', 1)[-1])
    if not values: return 'none'
    if len(set(values)) != 1: raise ValueError('Ambiguous error code')
    return values[0] if values[0] in SERVICE_CODES else 'unknown'


def ack_shape(body):
    if set(body)-{'nextSequenceToken', 'rejectedLogEventsInfo', 'rejectedEntityInfo'}: return False
    if 'nextSequenceToken' in body and (not isinstance(body['nextSequenceToken'], str) or len(body['nextSequenceToken']) > 1024): return False
    if 'rejectedEntityInfo' in body and not isinstance(body['rejectedEntityInfo'], dict): return False
    rejected = body.get('rejectedLogEventsInfo', {})
    return isinstance(rejected, dict) and not set(rejected)-{'expiredLogEventEndIndex', 'tooOldLogEventEndIndex', 'tooNewLogEventStartIndex'} and all(type(v) is int and v == 0 for v in rejected.values())


class StrictChunkStream:
    """Check chunk boundaries and trailer termination omitted by HTTPResponse."""
    def __init__(self, stream):
        self.stream = stream
        self.payload_left = None
        self.trailers = False
        self.remaining = 8192  # Separate bound on chunk metadata.

    def readline(self, limit):
        line = self.stream.readline(min(limit, self.remaining+1))
        self.remaining -= len(line)
        if self.remaining < 0 or not line.endswith(b'\r\n'):
            raise http.client.IncompleteRead(b'')
        if not self.trailers:
            size = line[:-2].partition(b';')[0]
            if self.payload_left is not None or not re.fullmatch(rb'[0-9a-fA-F]+', size):
                raise http.client.IncompleteRead(b'')
            self.payload_left = int(size, 16)
            self.trailers = self.payload_left == 0
        return line

    def read(self, size):
        if not 0 <= size <= 8193: raise http.client.IncompleteRead(b'')
        # HTTPResponse reads the payload and then discards two bytes. Track
        # the declared size so a two-byte payload is never mistaken for CRLF.
        if self.payload_left is None or self.trailers:
            raise http.client.IncompleteRead(b'')
        if self.payload_left == 0:
            self.remaining -= 2
            if size != 2 or self.remaining < 0 or self.stream.read(2) != b'\r\n':
                raise http.client.IncompleteRead(b'')
            self.payload_left = None
            return b'\r\n'
        if size > self.payload_left:
            raise http.client.IncompleteRead(b'')
        data = self.stream.read(size)
        self.payload_left -= len(data)
        return data

    def flush(self):
        self.stream.flush()

    def close(self):
        self.stream.close()


def framed_read(response, read, limit):
    """Validate framing before inspecting even a syntactically complete JSON prefix."""
    lengths = response.headers.get_all('Content-Length', [])
    encodings = response.headers.get_all('Transfer-Encoding', [])
    if encodings:
        if lengths or len(encodings) != 1 or not response.chunked:
            raise http.client.IncompleteRead(b'')
        # Delegate chunk decoding to http.client, checking every CRLF.
        response.fp = StrictChunkStream(response.fp)
    elif lengths:
        if len(lengths) != 1 or not re.fullmatch(r'[0-9]+', lengths[0]) or response.length is None:
            raise http.client.IncompleteRead(b'')
    # A bounded HTTPResponse.read can return a short body without raising.
    # Close-delimited bodies legitimately have no declared length.
    expected = response.length
    raw = read(limit)
    if len(raw) < limit and ((expected is not None and len(raw) != expected) or (encodings and not response.isclosed())):
        raise http.client.IncompleteRead(b'')
    return raw


def probe(send, event):
    """Observe one real PutLogEvents response in this fixture process only.

    Bodies and headers never escape. A simulator, expired token, transport error
    or HTTP 200 partial rejection cannot establish an actual AccessDenied.
    """
    observed = {'status': 0, 'code': 'none', 'shape': 'missing'}
    def result(reason, status='delivery_unavailable'):
        return status, observed['status'], reason, observed['code']
    # CPython's HTTPSConnection.__init__ looks up HTTPSConnection by
    # module name in super(). Keep the class intact. This dedicated helper
    # sends one synchronous probe and restores the method before replay.
    connection = http.client.HTTPSConnection
    inherited = 'getresponse' not in vars(connection)
    original = connection.getresponse
    def observe(self):
        response = original(self)
        if type(response.status) is int and 100 <= response.status <= 599:
            observed['status'] = response.status
        read = response.read
        def bounded_read(n):
            raw = framed_read(response, read, min(n, 8193))
            observed['shape'] = 'malformed'
            if isinstance(raw, bytes) and len(raw) <= 8192 and observed['status']:
                try:
                    body = json.loads(raw, object_pairs_hook=unique_fields)
                    if isinstance(body, dict):
                        observed['code'] = service_code(body)
                        observed['shape'] = 'json'
                        if observed['status'] == 200 and ack_shape(body):
                            observed['shape'] = 'accepted' if accepted_indices(body, 1) == {0} else 'partial_rejection'
                except (ValueError, TypeError, UnicodeError): pass
            return raw
        response.read = bounded_read
        return response
    try:
        connection.getresponse = observe
        response = send([event], 0.5)
        if observed['shape'] in ('missing', 'malformed'): return result('malformed_response')
        if observed['status'] in (400, 403):
            if observed['code'] in ('AccessDenied', 'AccessDeniedException'): return result('access_denied', 'delivery_denied')
            if observed['code'] in ('ExpiredToken', 'ExpiredTokenException'): return result('expired_credentials', 'delivery_expired')
        if observed['status'] == 200:
            if observed['shape'] == 'accepted' and accepted_indices(response, 1) == {0}: return result('accepted', 'delivery_accepted')
            return result('partial_rejection' if observed['shape'] == 'partial_rejection' else 'malformed_response')
        return result('service_error' if observed['code'] in SERVICE_CODES else 'unexpected_http_status')
    except (http.client.IncompleteRead, EOFError): return result('incomplete_response')
    except TimeoutError: return result('timeout')
    except (OSError, ssl.SSLError, http.client.HTTPException): return result('transport_error')
    except Exception: return result('malformed_response' if observed['shape'] == 'malformed' else 'unexpected_error')
    finally:
        if inherited: del connection.getresponse
        else: connection.getresponse = original


def record(grant, status, http_status=0, probe_reason='not_probed', code='none'):
    if status not in STATUSES or type(http_status) is not int or not (http_status == 0 or 100 <= http_status <= 599) or probe_reason not in PROBE_REASONS or code not in SERVICE_CODES | {'none', 'unknown'}: raise ValueError('Invalid fixture status')
    if status == 'delivery_denied' and not (http_status in (400, 403) and probe_reason == 'access_denied' and code in ('AccessDenied', 'AccessDeniedException')): raise ValueError('Unconfirmed denial')
    if status == 'delivery_expired' and not (http_status in (400, 403) and probe_reason == 'expired_credentials' and code in ('ExpiredToken', 'ExpiredTokenException')): raise ValueError('Unconfirmed expiry')
    if status == 'delivery_accepted' and (http_status != 200 or probe_reason != 'accepted' or code != 'none'): raise ValueError('Unconfirmed acceptance')
    if status == 'delivery_unavailable' and probe_reason not in UNAVAILABLE_REASONS: raise ValueError('Invalid unavailable result')
    if probe_reason == 'incomplete_response' and code != 'none': raise ValueError('Incomplete service response')
    if probe_reason == 'partial_rejection' and (http_status != 200 or code != 'none'): raise ValueError('Invalid partial rejection')
    if http_status == 0 and code != 'none': raise ValueError('Error code without a response')
    if not status.startswith('delivery_') and (http_status != 0 or probe_reason != 'not_probed' or code != 'none'): raise ValueError('Unexpected probe data')
    return dict(version=2, allocationId=grant['allocationId'], at=int(time.time()*1000), status=status, httpStatus=http_status, probeReason=probe_reason, serviceCode=code)


def emit(grant, send, status, http_status=0, observed_at=None, probe_reason='not_probed', code='none'):
    value = record(grant, status, http_status, probe_reason, code)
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
        status, http_status, probe_reason, code = probe(send, event)
        observed_at = int(time.time()*1000)
        # A denied stream cannot ACK its own denial. Preserve the observation
        # while the operator restores only the approved temporary policy.
        # This independent helper never holds up the supervisor or VM teardown.
        replay_end = min(end, time.monotonic()+30)
        while True:
            if emit(grant, send, status, http_status, observed_at, probe_reason, code): return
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
