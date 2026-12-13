"""Synthetic filesystem fixture; never runs a listener or uses AWS credentials."""
import hashlib
import json
from pathlib import Path
from types import SimpleNamespace
import stat
import sys
import tempfile
import importlib.util
import os
import datetime
from unittest.mock import patch

value = json.load(sys.stdin)
assets = value['bundle']['assets']
config = value['config']
source = value['verification'].split("python3 - <<'PY'\n", 1)[1].rsplit('\nPY\n', 1)[0]
root = '/usr/local/libexec/sluicework-native'
job = '/usr/local/libexec/sluicework-spot-start.py'
mode = ['valid']


class File:
    def __init__(self, path): self.path = str(path)
    def __truediv__(self, name): return File(self.path+'/'+name)
    def read_text(self): return json.dumps(config)
    def read_bytes(self):
        name = 'job-start.py' if self.path == job else self.path.rsplit('/', 1)[-1]
        return (assets[name]+('tampered' if mode[0] == 'hash' else '')).encode()
    def lstat(self):
        permissions = 0o700 if self.path == root else 0o555 if self.path == job else 0o500
        kind = stat.S_IFDIR if self.path == root else stat.S_IFREG
        if mode[0] == 'symlink': kind = stat.S_IFLNK
        if mode[0] == 'writable': permissions |= 0o020
        return SimpleNamespace(st_mode=kind|permissions, st_uid=1 if mode[0] == 'owner' else 0, st_nlink=2 if mode[0] == 'hardlink' else 1)


for scenario in ('valid', 'hash', 'symlink', 'writable', 'owner', 'hardlink', 'missing'):
    mode[0] = scenario
    selected = config['nativeAssets']
    config['nativeAssets'] = dict(selected)
    if scenario == 'missing': config['nativeAssets'].pop('ack_delivery.py')
    rejected = False
    with patch('pathlib.Path', File):
        try: exec(compile(source, '<native image verification>', 'exec'), {})
        except SystemExit: rejected = True
    assert rejected == (scenario != 'valid'), scenario
    config['nativeAssets'] = selected

# Shared root grant validation remains present, including the new runtime bind.
assert "native-lifecycle-v6" in assets['ack_delivery.py']
assert "meta.st_uid != 0" in assets['ack_delivery.py']
assert "stat.S_IMODE(meta.st_mode) != 0o600" in assets['ack_delivery.py']
assert "hashlib.sha256(canonical(context)).hexdigest() != g['binding']" in assets['ack_delivery.py']

with tempfile.TemporaryDirectory() as temp:
    directory = Path(temp)
    for name, text in assets.items(): (directory/name).write_text(text)
    sys.path.insert(0, temp)
    spec = importlib.util.spec_from_file_location('native_ack', directory/'ack_delivery.py')
    ack = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(ack)
    private = directory/'private.json'
    private.write_text(json.dumps(config))
    private.chmod(0o600)
    fstat = os.fstat
    def root_stat(fd):
        original = fstat(fd)
        return SimpleNamespace(st_uid=0, st_mode=original.st_mode, st_nlink=original.st_nlink, st_size=original.st_size)
    now = datetime.datetime.fromisoformat(config['hookGrant']['issuedAt'].replace('Z', '+00:00')).timestamp()+1
    with patch.object(ack.os, 'fstat', root_stat), patch.object(ack.time, 'time', lambda: now):
        assert ack.private_config(private) is not None, 'matching image/grant rejected'
        private.chmod(0o644)
        assert ack.private_config(private) is None, 'readable grant accepted'
        private.chmod(0o600)
        config['hookContext']['profile'] = 'different'
        private.write_text(json.dumps(config))
        assert ack.private_config(private) is None, 'allocation binding weakened'
