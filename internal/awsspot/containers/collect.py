"""Root-only reader of untrusted job records. Emit only this fixed scalar schema."""
import json
import hashlib
import socket
import time
import os
from pathlib import Path
import re
import stat

PHASES = {'load_contract', 'read_input', 'invalid_input', 'prepare_job', 'run_script_step', 'run_container_step', 'cleanup_job'}
REASONS = {'pending', 'success', 'exit', 'signal', 'aborted', 'timeout', 'overflow', 'spawn', 'validation_or_internal'}
SIGNALS = {'SIGHUP', 'SIGINT', 'SIGQUIT', 'SIGILL', 'SIGABRT', 'SIGBUS', 'SIGFPE', 'SIGKILL', 'SIGUSR1', 'SIGSEGV', 'SIGUSR2', 'SIGPIPE', 'SIGALRM', 'SIGTERM', 'SIGXCPU', 'SIGXFSZ', 'SIGSYS'}


OPERATIONS = {'none', 'pull', 'build', 'create', 'start', 'start_attach', 'inspect', 'inspect_exit', 'exec', 'network', 'cleanup', 'write_response'}
FIELDS = {'operation', 'version', 'phase', 'state', 'startedAt', 'elapsedMs', 'reason', 'exitCode', 'signal', 'receivedSignal', 'cleanup'}
CLEANUP_FIELDS = {'operation', 'status', 'reason', 'exitCode', 'signal'}


def unique_fields(pairs):
    result, seen = {}, set()
    for key, value in pairs:
        if key.casefold() in seen:
            raise ValueError('Duplicate diagnostic field')
        seen.add(key.casefold())
        result[key] = value
    return result


def number(value, maximum):
    return type(value) is int and 0 <= value <= maximum


def choice(value, allowed):
    return type(value) is str and value in allowed


def sanitize(data):
    # Validate the complete canonical schema before exposing any record. Never
    # repair invalid enums/numbers into a different, valid-looking event.
    if not isinstance(data, dict) or set(data) != FIELDS or type(data['version']) is not int or data['version'] != 2:
        return None
    cleanup = data['cleanup']
    if not isinstance(cleanup, dict) or set(cleanup) != CLEANUP_FIELDS:
        return None
    if not choice(data['operation'], OPERATIONS) or not choice(cleanup['operation'], OPERATIONS):
        return None
    if not choice(data['phase'], PHASES) or not choice(data['state'], {'started', 'finished'}) or not choice(data['reason'], REASONS):
        return None
    if not number(data['startedAt'], 9999999999999) or not number(data['elapsedMs'], 86400000):
        return None
    if not choice(cleanup['status'], {'not_requested', 'running', 'succeeded', 'failed'}) or not choice(cleanup['reason'], REASONS):
        return None
    for owner in (data, cleanup):
        if owner['exitCode'] is not None and not number(owner['exitCode'], 255):
            return None
        if owner['signal'] is not None and not choice(owner['signal'], SIGNALS):
            return None
    if data['receivedSignal'] is not None and not choice(data['receivedSignal'], SIGNALS):
        return None
    return {key: (dict(cleanup) if key == 'cleanup' else data[key]) for key in FIELDS}


def collect(directory, uid, seen):
    """Read <=128 entries and <=2KiB/file; emit <=128 fixed-schema summaries/VM."""
    results, candidates, fd = [], [], None
    if len(seen) >= 128:
        return results
    try:
        directory = Path(directory)
        if not directory.is_absolute():
            return results
        fd = os.open('/', os.O_RDONLY | os.O_DIRECTORY)
        for component in directory.parts[1:]:
            next_fd = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = next_fd
        current = os.fstat(fd)
        if current.st_uid != uid or stat.S_IMODE(current.st_mode) != 0o700:
            return results
        with os.scandir(fd) as entries:
            for index, entry in enumerate(entries):
                if index >= 128 or len(seen) >= 128:
                    break
                name = entry.name
                if not re.fullmatch(r'\d{13}-\d+-[a-f0-9]{16}\.json', name):
                    continue
                handle = None
                try:
                    handle = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
                    info = os.fstat(handle)
                    if not stat.S_ISREG(info.st_mode) or info.st_uid != uid or stat.S_IMODE(info.st_mode) != 0o600 or info.st_nlink != 1 or info.st_size > 2048:
                        continue
                    record = sanitize(json.loads(os.read(handle, 2049), object_pairs_hook=unique_fields))
                    if record is None:
                        continue
                    category = priority(record)
                    key = (category, name, record['phase'], record['state'], record['operation'], record['reason'], record['exitCode'], record['signal'],
                           record['cleanup']['status'], record['cleanup']['operation'], record['cleanup']['reason'], record['cleanup']['exitCode'], record['cleanup']['signal'])
                    if key not in seen:
                        candidates.append((category, key, record))
                except (OSError, ValueError, TypeError, RecursionError):
                    pass
                finally:
                    if handle is not None:
                        os.close(handle)
    except OSError:
        pass
    finally:
        if fd is not None:
            os.close(fd)
    quotas = {0: 8, 1: 24, 2: 64, 3: 32}
    used = {k: sum(isinstance(v, tuple) and v[0] == k for v in seen) for k in quotas}
    for category, key, record in sorted(candidates, key=lambda v: (v[0], v[1])):
        if key in seen or used[category] >= quotas[category] or len(seen) >= 128:
            continue
        seen.add(key); used[category] += 1; results.append(record)
    return results



def priority(record):
    if record['state'] == 'finished':
        if record['phase'] == 'cleanup_job':
            return 0
        if record['exitCode'] not in (None, 0) or record['cleanup']['status'] == 'failed':
            return 1
        return 2
    return 3


def canonical(record):
    return json.dumps(record, sort_keys=True, separators=(',', ':')).encode()


def journal_write(line):
    # Use a separate nonblocking native-journal socket. Never change the inherited
    # stdout flags used by the GitHub listener, or wait for a journal ACK.
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as client:
            client.setblocking(False)
            client.connect('/run/systemd/journal/socket')
            payload = b'PRIORITY=6\nSYSLOG_IDENTIFIER=sluicework-hooks\nMESSAGE=' + line.rstrip(b'\n') + b'\n'
            return client.send(payload) == len(payload)
    except OSError:
        return False


def serial_write(line):
    # A fresh delimiter makes a retried complete frame parseable after a partial
    # earlier write. All syscalls are nonblocking and the loop count is bounded.
    payload, sent, fd = b'\n' + line, 0, None
    try:
        fd = os.open('/dev/console', os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
        for _ in range(4):
            n = os.write(fd, payload[sent:])
            if n <= 0:
                break
            sent += n
            if sent == len(payload):
                break
    except OSError:
        pass
    finally:
        if fd is not None:
            try: os.close(fd)
            except OSError: pass
    return len(payload), sent


class Delivery:
    """Root-private bounded retry state; no workflow credentials or network calls."""
    def __init__(self, enabled=False, journal=journal_write, serial=serial_write, clock=time.monotonic, sink=None):
        self.sink = sink
        self.enabled, self.journal, self.serial, self.clock = enabled, journal, serial, clock
        self.pending = {}

    def _send(self, entry, replay=False):
        record, line = entry['record'], entry['line']
        if entry['journal'] != 'accepted' and entry['ja'] < 3:
            entry['ja'] += 1
            try: accepted = self.journal(line)
            except Exception: accepted = False
            entry['journal'] = 'accepted' if accepted else 'unavailable'
        if self.enabled and record['state'] == 'finished' and entry['sa'] + entry['replay']['attempts'] < 3 and (entry['serial'] != 'accepted' or replay):
            if replay: entry['replay']['attempts'] += 1
            else: entry['sa'] += 1
            try: wanted, sent = self.serial(line)
            except Exception: wanted, sent = len(line)+1, 0
            status = 'accepted' if sent == wanted else 'partial' if sent > 0 else 'unavailable'
            if replay:
                entry['replay'].update(status=status, expectedBytes=wanted, writtenBytes=sent)
            # Historical acceptance and its successful byte counts are monotonic.
            if entry['serial'] != 'accepted' or status == 'accepted':
                entry['wanted'], entry['sent'], entry['serial'] = wanted, sent, status
        if record['state'] != 'finished':
            return
        trace = dict(version=2, replay=dict(entry['replay']), recordId=entry['id'], phase=record['phase'], state='finished', exitCode=record['exitCode'],
                     journal=entry['journal'], serial=entry['serial'], journalAttempts=entry['ja'], serialAttempts=entry['sa'],
                     expectedBytes=entry['wanted'], writtenBytes=entry['sent'])
        if trace == entry.get('trace') and not replay:
            return
        entry['trace'] = trace
        if self.sink is not None:
            try: self.sink(record, trace)
            except Exception: pass
        stamp = b'Sluicework hook delivery ' + canonical(trace) + b'\n'
        try: self.journal(stamp)
        except Exception: pass
        if self.enabled:
            try: self.serial(stamp)
            except Exception: pass

    def pump(self, records, final=False, deadline=None):
        until = self.clock() + 0.02
        if deadline is not None:
            until = min(until, deadline)
        for record in records:
            clean = sanitize(record)
            if clean is None: continue
            data = canonical(clean); key = hashlib.sha256(data).hexdigest()
            if key not in self.pending and len(self.pending) < 128:
                self.pending[key] = dict(id=key, record=clean, line=b'Sluicework hook lifecycle '+data+b'\n',
                                         journal='pending', serial='pending' if self.enabled else 'disabled', ja=0, sa=0, wanted=0, sent=0,
                                         replay=dict(status='not_attempted',attempts=0,expectedBytes=0,writtenBytes=0))
        if self.sink is not None:
            for record in records:
                try: self.sink(record)
                except Exception: pass
        entries = sorted(self.pending.values(), key=lambda e: priority(e['record']))
        first_pass = until - 0.01 if final else until
        for entry in entries:
            if self.clock() >= first_pass: break
            self._send(entry)
        if final:
            # Repeat critical finished frames at the tail, without sleeping or
            # extending the VM lifetime. This is not an EC2 durability ACK.
            for entry in entries:
                if priority(entry['record']) >= 2: continue
                if self.clock() >= until: return
                self._send(entry, replay=True)
