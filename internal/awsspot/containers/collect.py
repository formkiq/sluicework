"""Root-only reader of untrusted job records. Emit only this fixed scalar schema."""
import json
import os
from pathlib import Path
import re
import stat

PHASES = {'load_contract', 'read_input', 'invalid_input', 'prepare_job', 'run_script_step', 'run_container_step', 'cleanup_job'}
REASONS = {'pending', 'success', 'exit', 'signal', 'aborted', 'timeout', 'overflow', 'spawn', 'validation_or_internal'}
SIGNALS = {'SIGHUP', 'SIGINT', 'SIGQUIT', 'SIGILL', 'SIGABRT', 'SIGBUS', 'SIGFPE', 'SIGKILL', 'SIGUSR1', 'SIGSEGV', 'SIGUSR2', 'SIGPIPE', 'SIGALRM', 'SIGTERM', 'SIGXCPU', 'SIGXFSZ', 'SIGSYS'}


def number(value, maximum):
    return value if type(value) is int and 0 <= value <= maximum else None


def choice(value, allowed, fallback=None):
    return value if type(value) is str and value in allowed else fallback


def sanitize(data):
    if not isinstance(data, dict) or type(data.get('version')) is not int or data.get('version') != 1 or choice(data.get('phase'), PHASES) is None or choice(data.get('state'), {'started', 'finished'}) is None:
        return None
    cleanup = data.get('cleanup')
    if not isinstance(cleanup, dict):
        return None
    return {'version': 1, 'phase': data['phase'], 'state': data['state'],
            'startedAt': number(data.get('startedAt'), 9999999999999), 'elapsedMs': number(data.get('elapsedMs'), 86400000),
            'reason': choice(data.get('reason'), REASONS, 'validation_or_internal'),
            'exitCode': number(data.get('exitCode'), 255), 'signal': choice(data.get('signal'), SIGNALS),
            'receivedSignal': choice(data.get('receivedSignal'), SIGNALS),
            'cleanup': {'status': choice(cleanup.get('status'), {'not_requested', 'running', 'succeeded', 'failed'}, 'not_requested'),
                        'reason': choice(cleanup.get('reason'), REASONS, 'validation_or_internal'),
                        'exitCode': number(cleanup.get('exitCode'), 255), 'signal': choice(cleanup.get('signal'), SIGNALS)}}


def collect(directory, uid, seen):
    """Read <=128 entries and <=2KiB/file; emit <=128 fixed-schema summaries/VM."""
    results, fd = [], None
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
                    record = sanitize(json.loads(os.read(handle, 2049)))
                    if record is None:
                        continue
                    key = (name, record['phase'], record['state'], record['cleanup']['status'])
                    if key not in seen:
                        seen.add(key)
                        results.append(record)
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
    return results
