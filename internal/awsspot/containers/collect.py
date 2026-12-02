"""Root-only reader of untrusted job records. Emit only this fixed scalar schema."""
import json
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
                    record = sanitize(json.loads(os.read(handle, 2049), object_pairs_hook=unique_fields))
                    if record is None:
                        continue
                    key = (name, record['phase'], record['state'], record['operation'], record['reason'], record['exitCode'], record['signal'],
                           record['cleanup']['status'], record['cleanup']['operation'], record['cleanup']['reason'], record['cleanup']['exitCode'], record['cleanup']['signal'])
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
