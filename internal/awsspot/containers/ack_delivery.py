#!/usr/bin/python3
"""Opt-in root uploader. No SDK, metadata, proxy, environment or grant refresh.

Version 2 accepts a full-allocation, down-scoped session. Its immutable context
and absolute expiration are checked again after every uploader restart.

All network I/O lives in this expendable process, outside hooks and retirement.
CloudWatch has no idempotency key: envelopes provide allocation/fingerprint
identity for logical deduplication when a successful response is lost.
"""
import datetime
import hashlib
import hmac
import http.client
import json
import os
from pathlib import Path
import re
import signal
import stat
import time

from collect import canonical, priority, sanitize, unique_fields, number, choice
from lifecycle import validate as lifecycle_valid

ROOT = Path('/run/sluicework-spot/hook-outbox')
MAX_FILE = 1024
MAX_ENTRIES = 320  # 256 hook/delivery records plus 64 reserved lifecycle events.
MAX_SEAL = 32768


def report_valid(v):
    fields = {'version', 'replay', 'recordId', 'phase', 'state', 'exitCode', 'journal', 'serial', 'journalAttempts', 'serialAttempts', 'expectedBytes', 'writtenBytes'}
    if not isinstance(v, dict) or set(v) != fields or type(v['version']) is not int or v['version'] != 2:
        return False
    if not isinstance(v['recordId'], str) or not re.fullmatch('[a-f0-9]{64}', v['recordId']): return False
    if not choice(v['phase'], {'load_contract', 'read_input', 'invalid_input', 'prepare_job', 'run_script_step', 'run_container_step', 'cleanup_job'}) or v['state'] != 'finished': return False
    if v['exitCode'] is not None and not number(v['exitCode'], 255): return False
    if not choice(v['journal'], {'pending', 'accepted', 'unavailable'}) or not choice(v['serial'], {'disabled', 'pending', 'accepted', 'partial', 'unavailable'}): return False
    if not number(v['journalAttempts'], 3) or not number(v['serialAttempts'], 3): return False
    if v['journal'] != 'pending' and v['journalAttempts'] == 0: return False
    r = v['replay']
    if not isinstance(r, dict) or set(r) != {'status', 'attempts', 'expectedBytes', 'writtenBytes'}: return False
    if not choice(r['status'], {'not_attempted', 'accepted', 'partial', 'unavailable'}) or not number(r['attempts'], 3): return False
    def result(status, attempts, expected, written):
        if not number(expected, 4096) or not number(written, expected): return False
        if status in ('not_attempted', 'disabled', 'pending'): return attempts == 0 and expected == 0 and written == 0
        if attempts == 0 or expected == 0: return False
        if status == 'accepted': return written == expected
        if status == 'partial': return 0 < written < expected
        return written == 0
    if not result(r['status'], r['attempts'], r['expectedBytes'], r['writtenBytes']): return False
    if r['status'] == 'accepted' and v['serial'] != 'accepted': return False
    if v['serialAttempts'] == 0 and r['attempts'] == 1 and (v['serial'], v['expectedBytes'], v['writtenBytes']) != (r['status'], r['expectedBytes'], r['writtenBytes']): return False
    return v['serialAttempts']+r['attempts'] <= 3 and result(v['serial'], v['serialAttempts']+r['attempts'], v['expectedBytes'], v['writtenBytes'])


class Outbox:
    """Root-only fixed filenames; <=128 hooks +128 latest delivery reports."""
    def __init__(self, root=ROOT):
        self.root, self.keys, self.sealed = Path(root), {}, False
        self.root.mkdir(mode=0o700, exist_ok=True)
        info = self.root.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o700: raise ValueError('Private outbox unavailable')
    def put(self, record, report=None):
        clean = sanitize(record)
        if clean is None: return
        identity = hashlib.sha256(canonical(clean)).hexdigest()
        self._write('hook-'+identity, clean)
        if report is not None and report_valid(report) and report['recordId'] == identity:
            self._write('delivery-'+identity, report)
    def put_lifecycle(self, record):
        if lifecycle_valid(record):
            self._write('lifecycle-'+hashlib.sha256(canonical(record)).hexdigest(), record)
    def _write(self, key, value):
        if self.sealed: return
        try:
            data = canonical(value)
            quota = 64 if key.startswith('lifecycle-') else 256
            same_kind = sum(k.startswith('lifecycle-') == key.startswith('lifecycle-') for k in self.keys)
            if len(data) > MAX_FILE or (key not in self.keys and same_kind >= quota) or self.keys.get(key) == data: return
            temp = self.root/(key+'.tmp')
            fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
            try:
                with os.fdopen(fd, 'wb') as stream: stream.write(data)
                os.replace(temp, self.root/(key+'.json'))
                self.keys[key] = data
            except Exception:
                try: temp.unlink()
                except OSError: pass
        except OSError:
            pass  # Disk failure never becomes a hook/listener failure.

    def seal(self):
        """Freeze the final snapshot before reserving time for its ACKs."""
        self.sealed = True
        keys = sorted(key.split('-',1)[0]+':'+hashlib.sha256(data).hexdigest() for key,data in self.keys.items())
        data = canonical(dict(version=1, keys=keys))
        if not keys or len(data) > MAX_SEAL: return False
        temp = self.root/'sealed.tmp'
        try:
            fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
            with os.fdopen(fd,'wb') as stream: stream.write(data)
            os.replace(temp,self.root/'sealed.json')
            return True
        except OSError:
            try: temp.unlink()
            except OSError: pass
            return False


def sealed_keys(root=ROOT):
    """A root-only bounded fence, not an upload acknowledgment."""
    fd = None
    try:
        meta = Path(root).lstat()
        if not stat.S_ISDIR(meta.st_mode) or meta.st_uid != os.getuid() or stat.S_IMODE(meta.st_mode) != 0o700: return None
        fd = os.open(Path(root)/'sealed.json', os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o600 or info.st_nlink != 1 or info.st_size > MAX_SEAL: return None
        value = json.loads(os.read(fd, MAX_SEAL+1),object_pairs_hook=unique_fields)
        if not isinstance(value,dict) or set(value) != {'version','keys'} or type(value['version']) is not int or value['version'] != 1: return None
        keys = value['keys']
        if not isinstance(keys,list) or not 1 <= len(keys) <= MAX_ENTRIES or any(not isinstance(k,str) or not re.fullmatch(r'(hook|delivery|lifecycle):[a-f0-9]{64}',k) for k in keys): return None
        if len(set(keys)) != len(keys): return None
        return set(keys)
    except (OSError,ValueError,TypeError,RecursionError): return None
    finally:
        if fd is not None: os.close(fd)


def snapshots(root=ROOT):
    """Root-produced files still pass the complete allowlist on consumption."""
    result = []
    try:
        meta = Path(root).lstat()
        if not stat.S_ISDIR(meta.st_mode) or meta.st_uid != os.getuid() or stat.S_IMODE(meta.st_mode) != 0o700: return result
        with os.scandir(root) as files:
            for index, file in enumerate(files):
                if index >= MAX_ENTRIES*2: break
                if not re.fullmatch(r'(hook|delivery|lifecycle)-[a-f0-9]{64}\.json', file.name): continue
                fd = None
                try:
                    fd = os.open(file.path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
                    info = os.fstat(fd)
                    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o600 or info.st_nlink != 1 or info.st_size > MAX_FILE: continue
                    value = json.loads(os.read(fd, MAX_FILE+1), object_pairs_hook=unique_fields)
                    kind, identity = file.name[:-5].split('-', 1)
                    if kind == 'hook':
                        value = sanitize(value)
                        if value is None or hashlib.sha256(canonical(value)).hexdigest() != identity: continue
                    elif kind == 'lifecycle':
                        if not lifecycle_valid(value) or hashlib.sha256(canonical(value)).hexdigest() != identity: continue
                    elif not report_valid(value) or value['recordId'] != identity: continue
                    result.append((file.name, kind, value))
                except (OSError, ValueError, TypeError, RecursionError): pass
                finally:
                    if fd is not None: os.close(fd)
                if len(result) >= MAX_ENTRIES: break
    except OSError: pass
    return result


def accepted_indices(response, count):
    """HTTP 200 may still reject a prefix and/or suffix. Malformed => no ACK."""
    if not isinstance(response, dict) or set(response)-{'nextSequenceToken','rejectedLogEventsInfo','rejectedEntityInfo'}: return set()
    rejected = response.get('rejectedLogEventsInfo', {})
    if not isinstance(rejected, dict) or set(rejected)-{'expiredLogEventEndIndex', 'tooOldLogEventEndIndex', 'tooNewLogEventStartIndex'}: return set()
    if any(not number(v, count-1) for v in rejected.values()): return set()
    end = max(rejected.get('expiredLogEventEndIndex', -1), rejected.get('tooOldLogEventEndIndex', -1))
    start = rejected.get('tooNewLogEventStartIndex', count)
    return {i for i in range(count) if end < i < start}


class Buffer:
    def __init__(self, allocation, send, expires, clock=time.monotonic, wall=time.time):
        self.allocation, self.send, self.expires, self.clock, self.wall = allocation, send, expires, clock, wall
        self.entries, self.sources = {}, {}
    def add(self, source, kind, value):
        if kind == 'hook':
            value = sanitize(value)
            if value is None: return
            rank = priority(value)
        elif kind == 'delivery' and report_valid(value):
            rank = 0 if value['phase'] == 'cleanup_job' else 1 if value['exitCode'] not in (None, 0) else 2
        elif kind == 'lifecycle' and lifecycle_valid(value):
            rank = 0 if value.get('version') == 2 or value.get('event') in ('signal','parent_exit','exited','poweroff') else 2
        else: return
        key = kind+':'+hashlib.sha256(canonical(value)).hexdigest()
        previous = self.sources.get(source)
        if previous == key or key in self.entries: return
        # Supersede unsent versions of one fixed delivery-report source.
        if previous is not None: self.entries.pop(previous, None)
        quota = 64 if kind == 'lifecycle' else 256
        if sum(k.startswith('lifecycle:') == (kind == 'lifecycle') for k in self.entries) >= quota: return
        envelope = dict(version=1, allocationId=self.allocation, recordId=key.split(':')[1], kind=kind, **{'report' if kind == 'delivery' else 'record': value})
        message = canonical(envelope).decode()
        if sum(len(v["message"].encode()) for k,v in self.entries.items() if k.startswith('lifecycle:') == (kind == 'lifecycle'))+len(message.encode()) > quota*1024: return
        self.entries[key] = dict(message=message, rank=rank, attempts=0, accepted=False, next=0)
        self.sources[source] = key
    def pump(self, until):
        if self.clock() >= until or self.wall() >= self.expires: return
        selected = sorted(((k,v) for k,v in self.entries.items() if not v['accepted'] and v['attempts'] < 3 and self.clock() >= v['next']), key=lambda item: (item[1]['rank'], item[0]))[:16]
        if not selected: return
        timestamp = int(self.wall()*1000)
        for _, item in selected:
            item['attempts'] += 1
            item['next'] = self.clock()+min(2, 0.25*2**item['attempts'])
        try:
            response = self.send([dict(timestamp=timestamp, message=v['message']) for _,v in selected], min(0.5, max(0.001, until-self.clock())))
            accepted = accepted_indices(response, len(selected))
        except Exception:
            return  # No credentials, response body or transport errors are logged.
        for index in accepted: selected[index][1]['accepted'] = True


class CloudWatch:
    def __init__(self, grant):
        self.grant = grant
    def __call__(self, events, timeout):
        g = self.grant
        host = 'logs.'+g['region']+'.amazonaws.com'
        data = canonical(dict(logGroupName=g['logGroup'], logStreamName=g['stream'], logEvents=events))
        now = datetime.datetime.now(datetime.timezone.utc)
        stamp, day = now.strftime('%Y%m%dT%H%M%SZ'), now.strftime('%Y%m%d')
        headers = {'content-type':'application/x-amz-json-1.1', 'host':host, 'x-amz-date':stamp,
                   'x-amz-security-token':g['sessionToken'], 'x-amz-target':'Logs_20140328.PutLogEvents'}
        names = ';'.join(sorted(headers))
        canonical_headers = ''.join(k+':'+headers[k].strip()+'\n' for k in sorted(headers))
        request = 'POST\n/\n\n'+canonical_headers+'\n'+names+'\n'+hashlib.sha256(data).hexdigest()
        scope = day+'/'+g['region']+'/logs/aws4_request'
        to_sign = 'AWS4-HMAC-SHA256\n'+stamp+'\n'+scope+'\n'+hashlib.sha256(request.encode()).hexdigest()
        key = ('AWS4'+g['secretKey']).encode()
        for part in (day, g['region'], 'logs', 'aws4_request'): key = hmac.new(key, part.encode(), hashlib.sha256).digest()
        headers['authorization'] = 'AWS4-HMAC-SHA256 Credential='+g['accessKey']+'/'+scope+', SignedHeaders='+names+', Signature='+hmac.new(key,to_sign.encode(),hashlib.sha256).hexdigest()
        conn = http.client.HTTPSConnection(host, timeout=timeout)
        try:
            conn.request('POST', '/', body=data, headers=headers)
            response = conn.getresponse()
            raw = response.read(8193)
            if response.status != 200 or len(raw) > 8192: return None
            return json.loads(raw, object_pairs_hook=unique_fields)
        finally: conn.close()


def private_config(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    try:
        meta = os.fstat(fd)
        if not stat.S_ISREG(meta.st_mode) or meta.st_uid != 0 or stat.S_IMODE(meta.st_mode) != 0o600 or meta.st_nlink != 1 or meta.st_size > 32768: return None
        config = json.loads(os.read(fd, 32769), object_pairs_hook=unique_fields)
    finally: os.close(fd)
    g = config.get('hookGrant')
    base = {'region','logGroup','stream','allocationId','accessKey','secretKey','sessionToken','expires'}
    context = config.get('hookContext')
    if context is None:
        if meta.st_size > 16384: return None
        if not isinstance(g, dict) or set(g) != base: return None
    else:
        if not isinstance(g, dict) or set(g) != base | {'version','binding','issuedAt','boundUntil'}: return None
        if type(g['version']) is not int or g['version'] != 2: return None
        fields = {'version','allocationId','backendId','imageId','imageVersion','nativeRuntimeVersion','nativeLifecycleVersion','profile','expires','allocationExpires'}
        if not isinstance(context,dict) or set(context) != fields: return None
        if type(context['version']) is not int or context['version'] != 2 or type(context['expires']) is not int or context['expires'] != config.get('expires'): return None
        if type(context['nativeRuntimeVersion']) is not int or context['nativeRuntimeVersion'] != 0: return None
        for field in fields-{'version','nativeRuntimeVersion','expires'}:
            if not isinstance(context[field],str): return None
        if context['nativeLifecycleVersion']=='':
            if context['imageVersion'] not in ('ubuntu24.04-docker29.10.1-v11','ubuntu24.04-docker29.10.1-actions-v20'): return None
        elif context['nativeLifecycleVersion'] != 'native-lifecycle-v5' or context['imageVersion'] != '': return None
        if not re.fullmatch(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z', context['allocationExpires']): return None
        if int(datetime.datetime.fromisoformat(context['allocationExpires'].replace('Z','+00:00')).timestamp()) != context['expires']: return None
        if context['imageVersion'] != config.get('imageVersion','') or context['allocationId'] != g['allocationId']: return None
        if not re.fullmatch(r'ami-[a-f0-9]{8,17}',context['imageId']) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,99}',context['backendId']): return None
        if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,99}',context['profile']): return None
        if not isinstance(g['binding'],str) or hashlib.sha256(canonical(context)).hexdigest() != g['binding']: return None
    if any(not isinstance(g[k],str) for k in base): return None
    if not re.fullmatch(r'[a-z]{2}(?:-[a-z]+)+-[0-9]+',g['region']) or not re.fullmatch(r'[a-f0-9]{64}',g['allocationId']): return None
    if not re.fullmatch(r'[A-Za-z0-9_./#-]{1,512}',g['logGroup']) or not re.fullmatch(r'sluicework-hooks/[A-Za-z0-9_.-]{1,100}/'+g['allocationId'],g['stream']): return None
    if not (16 <= len(g['accessKey']) <= 128 and 16 <= len(g['secretKey']) <= 128 and 16 <= len(g['sessionToken']) <= 4096): return None
    expiration = datetime.datetime.fromisoformat(g['expires'].replace('Z','+00:00')).timestamp()
    now = time.time()
    if context is None:
        if not now < expiration <= now+3600 or expiration < config['expires']: return None
    else:
        issued = datetime.datetime.fromisoformat(g['issuedAt'].replace('Z','+00:00')).timestamp()
        bound = datetime.datetime.fromisoformat(g['boundUntil'].replace('Z','+00:00')).timestamp()
        if g['stream'] != 'sluicework-hooks/'+context['backendId']+'/'+g['allocationId']: return None
        if bound != context['expires']+120 or not bound <= expiration <= bound+5: return None
        if not context['expires']-180*60-1 <= issued < context['expires'] or issued > now+120: return None
        if not now < expiration <= now+184*60+5 or expiration-issued > 182*60+5: return None

    return g, expiration, config['expires']


def run(buffer, lifetime, root=ROOT):
    """Exit successfully only after CloudWatch accepts the sealed snapshot."""
    stop = [None]
    def stopping(*_):
        if stop[0] is None: stop[0] = min(time.monotonic()+1, time.monotonic()+max(0,lifetime-time.time()))
    signal.signal(signal.SIGTERM, stopping)
    signal.signal(signal.SIGINT, stopping)
    while time.time() < min(buffer.expires, lifetime):
        until = stop[0] if stop[0] is not None else time.monotonic()+0.5
        if time.monotonic() >= until: break
        for args in snapshots(root): buffer.add(*args)
        buffer.pump(until)
        keys = sealed_keys(root)
        if stop[0] is not None and keys is not None and all(k in buffer.entries and buffer.entries[k]['accepted'] for k in keys):
            return 0
        time.sleep(min(0.1, max(0, until-time.monotonic())))
    return 1


def main():
    if os.getuid() != 0: return 1
    private = private_config('/run/sluicework-spot/config.json')
    if private is None: return 1
    g, expiration, lifetime = private
    return run(Buffer(g['allocationId'], CloudWatch(g), expiration), lifetime)

if __name__ == '__main__':
    try: result = main()
    except Exception: result = 1  # Never print grant-bearing objects or raw records.
    raise SystemExit(result)
