"""Root-owned bounded lifecycle evidence. No process arguments or raw logs."""
import json
import os
from pathlib import Path
import socket
import signal
import stat
import struct
import time

FIELDS = {'version', 'sequence', 'elapsedMs', 'component', 'event', 'reason', 'exitCode', 'signal', 'sender'}
EVENTS = {
    'supervisor': {'started', 'signal', 'poweroff'},
    'listener': {'started', 'stop_requested', 'exited'},
    'launcher': {'started', 'signal', 'parent_exit', 'exited'},
}
REASONS = {'none', 'listener_exit', 'listener_completed', 'listener_signal', 'supervisor_signal', 'lifetime_expiring', 'lifetime_expired', 'unexpected_exit'}
SENDERS = {'unknown', 'listener', 'root', 'kernel'}


def validate(value):
    if isinstance(value, dict) and value.get('version') == 2:
        fields = {'version', 'phase', 'at', 'category', 'kernelOom', 'exitCode', 'signal'}
        if set(value) != fields or type(value['version']) is not int or value['phase'] != 'listener_exit': return False
        if type(value['at']) is not int or not 0 < value['at'] <= 9999999999999: return False
        if not isinstance(value['category'], str) or value['category'] not in {'completed','runner_lost','signal','lifetime','oom','unknown'}: return False
        if value['kernelOom'] is not None and type(value['kernelOom']) is not bool: return False
        for field, limit in [('exitCode',255),('signal',64)]:
            if value[field] is not None and (type(value[field]) is not int or not 0 <= value[field] <= limit): return False
        if value['signal'] == 0 or value['signal'] is not None and value['exitCode'] is not None: return False
        if value['category'] == 'oom' and value['kernelOom'] is not True: return False
        if value['category'] == 'runner_lost' and (value['kernelOom'] is not False or not (value['exitCode'] not in (None,0) or value['signal'] not in (None,1,2,15))): return False
        return True
    if not isinstance(value, dict) or set(value) != FIELDS: return False
    if type(value['version']) is not int or value['version'] != 1: return False
    for field, limit in [('sequence', 64), ('elapsedMs', 86400000)]:
        if type(value[field]) is not int or not 0 <= value[field] <= limit: return False
    if not isinstance(value['component'], str) or value['component'] not in EVENTS: return False
    if not isinstance(value['event'], str) or value['event'] not in EVENTS[value['component']]: return False
    if not isinstance(value['reason'], str) or value['reason'] not in REASONS: return False
    if not isinstance(value['sender'], str) or value['sender'] not in SENDERS: return False
    for field, limit in [('exitCode', 255), ('signal', 64)]:
        if value[field] is not None and (type(value[field]) is not int or not 0 <= value[field] <= limit): return False
    if value['sequence'] == 0 or value['signal'] == 0: return False
    return not (value['exitCode'] is not None and value['signal'] is not None)


class Lifecycle:
    def __init__(self, root=Path('/run/sluicework-spot'), sink=None, journal=None, serial=None):
        self.root, self.sink, self.journal, self.serial = Path(root), sink, journal, serial
        self.start, self.sequence, self.socket = time.monotonic(), 0, None
        self.worker_exit = False
        try:
            meta = self.root.lstat()
            if not stat.S_ISDIR(meta.st_mode) or meta.st_uid != os.getuid() or stat.S_IMODE(meta.st_mode) != 0o700: return
            self.socket = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM | socket.SOCK_NONBLOCK)
            self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
            self.socket.bind(str(self.root/'lifecycle.sock'))
            os.chmod(self.root/'lifecycle.sock', 0o600)
        except (OSError, AttributeError):
            if self.socket is not None: self.socket.close()
            self.socket = None

    def record(self, component, event, reason='none', code=None, sig=None, sender='unknown'):
        if self.sequence >= 64: return
        if component == 'launcher' and self.sequence >= 48: return  # Reserve supervisor stop/exit evidence.
        self.sequence += 1
        if isinstance(sig, signal.Signals): sig = int(sig)
        value = dict(version=1, sequence=self.sequence, elapsedMs=min(86400000, max(0, int((time.monotonic()-self.start)*1000))),
                     component=component, event=event, reason=reason, exitCode=code, signal=sig, sender=sender)
        if not validate(value): return
        self.write(value)

    def write(self, value):
        if not validate(value): return
        data = json.dumps(value, sort_keys=True, separators=(',', ':')).encode()
        # Each destination is independent. Diagnostics never change supervision.
        try:
            fd = os.open(self.root/'lifecycle.jsonl', os.O_WRONLY | os.O_CREAT | os.O_APPEND | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
            try:
                meta = os.fstat(fd)
                if stat.S_ISREG(meta.st_mode) and meta.st_uid == os.getuid() and stat.S_IMODE(meta.st_mode) == 0o600 and meta.st_nlink == 1 and meta.st_size < 32768:
                    os.write(fd, data+b'\n')
            finally: os.close(fd)
        except OSError: pass
        for destination, payload in [(self.sink, value), (self.journal, b'Sluicework runner lifecycle '+data), (self.serial, b'Sluicework runner lifecycle '+data)]:
            if destination is not None:
                try: destination(payload)
                except Exception: pass

    def worker_status(self, result, reason, baseline):
        current = oom_count()
        oom = None if baseline is None or current is None or current < baseline else current > baseline
        category = 'oom' if oom else 'lifetime' if reason in ('lifetime_expired','lifetime_expiring') else 'signal' if reason == 'supervisor_signal' or result in (-1,-2,-15,129,130,143) else 'completed' if result == 0 else 'runner_lost' if result is not None and oom is False else 'unknown'
        self.write(dict(version=2, phase='listener_exit', at=int(time.time()*1000), category=category, kernelOom=oom,
                        exitCode=result if result is not None and 0 <= result <= 255 else None,
                        signal=-result if result is not None and -64 <= result < 0 else None))

    def drain(self):
        if self.socket is None: return
        for _ in range(32):
            try:
                data, credentials, flags, _ = self.socket.recvmsg(129, socket.CMSG_SPACE(struct.calcsize('3i')))
            except OSError: break
            if flags & (socket.MSG_TRUNC | socket.MSG_CTRUNC): continue
            if not any(level == socket.SOL_SOCKET and kind == socket.SCM_CREDENTIALS and len(raw) == struct.calcsize('3i') and struct.unpack('3i', raw)[1] == 0 for level, kind, raw in credentials): continue
            try:
                component, event, code, sig, sender = data.decode('ascii').split(' ')
                code, sig, sender = int(code), int(sig), int(sender)
            except (ValueError, UnicodeError): continue
            if component != 'launcher' or event not in EVENTS['launcher'] or not -1 <= code <= 255 or not 0 <= sig <= 64 or not 0 <= sender <= 3: continue
            if event == 'started' and (code, sig, sender) != (-1, 0, 0): continue
            if event == 'signal' and (code != -1 or sig not in (1, 2, 15)): continue
            if event == 'parent_exit' and (code, sig, sender) != (-1, 15, 1): continue
            if event == 'exited' and (sender != 0 or not ((code >= 0 and sig == 0) or (code == -1 and sig > 0))): continue
            if event == 'exited': self.worker_exit = True
            self.record(component, event, 'listener_exit' if event == 'parent_exit' else 'listener_signal' if event == 'signal' and sender == 1 else 'none',
                        None if code == -1 else code, sig or None, ['unknown','listener','root','kernel'][sender])

    def close(self):
        if self.socket is not None:
            self.socket.close()
            try: (self.root/'lifecycle.sock').unlink()
            except OSError: pass


def oom_count(path=Path('/proc/vmstat')):
    try:
        # Kernel-global within this single-job VM, including rootless daemon
        # cgroups. A root cgroup need not expose memory.events at all.
        fields = dict(line.split() for line in path.read_text()[:65536].splitlines())
        count = int(fields['oom_kill'])
        return count if count >= 0 else None
    except (OSError, ValueError, KeyError): return None
