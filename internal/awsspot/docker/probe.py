#!/usr/bin/python3
"""Called as the job UID with no_new_privs, before the listener goes online."""
import hashlib
import json
import os
from pathlib import Path
import platform
import subprocess
import tempfile


def docker(*args):
    return subprocess.check_output(['/usr/bin/docker', *args], text=True, timeout=60).strip()


def check_info(info, expected):
    if info.get('OSType') != 'linux' or info.get('Architecture') not in ('x86_64', 'amd64'):
        raise ValueError('Docker server must be native Linux x86-64')
    if info.get('ServerVersion') != expected or not any('rootless' in s for s in info.get('SecurityOptions', [])):
        raise ValueError('Expected the pinned rootless Docker server')
    if info.get('DockerRootDir') != '/var/lib/sluicework-docker/data':
        raise ValueError('Docker data is outside its disposable disk')
    if info.get('CgroupDriver') != 'none' or str(info.get('CgroupVersion')) != '2':
        raise ValueError('Expected manually supervised rootless Docker without cgroup enforcement on cgroup v2')
    if info.get('Driver') != 'overlay2':
        raise ValueError('Docker storage differs from the reviewed overlay2 profile')


def write_probe_context(directory, binary):
    # write_bytes creates a fresh non-executable file. Make the IMAGE mode
    # explicit so readiness does not depend on the host's source mode/umask.
    (directory/'probe').write_bytes(binary)
    (directory/'Dockerfile').write_text('FROM scratch\nCOPY --chmod=0555 probe /probe\nENTRYPOINT ["/probe"]\n')


def main():
    assert os.getuid() != 0 and platform.machine() == 'x86_64'
    status = Path('/proc/self/status').read_text()
    assert 'NoNewPrivs:\t1' in status
    assert os.environ['DOCKER_HOST'] == 'unix:///run/sluicework-docker/docker.sock'
    info = json.loads(docker('info', '--format', '{{json .}}'))
    check_info(info, '29.10.1')
    # Neither the host job nor its daemon UID can read listener authentication.
    for secret in ('/run/sluicework-spot/config.json', '/var/lib/sluicework-agent/private-proof',
                   '/opt/sluicework-runner/.credentials', '/opt/sluicework-runner/.credentials_rsaparams'):
        try:
            Path(secret).read_bytes()
        except PermissionError:
            pass
        else:
            raise RuntimeError('Job identity can access a listener/bootstrap credential')
    if Path('/run/docker.sock').exists():
        raise RuntimeError('Rootful Docker socket exists')
    with tempfile.TemporaryDirectory(dir='/home/runner/tmp') as temp:
        directory = Path(temp)
        binary = Path('/usr/local/share/sluicework/docker-probe').read_bytes()
        write_probe_context(directory, binary)
        image, container = 'sluicework-readiness:v1', 'sluicework-readiness'
        try:
            docker('build', '--network=none', '--tag', image, temp)
            assert docker('run', '--rm', '--network=none', '--mount', 'type=bind,src='+temp+',dst=/work', image) == 'sluicework-docker-ready'
            assert (directory/'bind-proof').read_text() == 'workspace bind mount works\n'
            assert docker('run', '--rm', '--mount', 'type=bind,src=/opt,dst=/host-opt,readonly', '--mount', 'type=bind,src=/run,dst=/host-run,readonly', '--mount', 'type=bind,src=/var/lib,dst=/host-var,readonly', image, 'isolation') == 'sluicework-docker-isolated'
            docker('create', '--name', container, image)
            docker('cp', container+':/probe', str(directory/'copy'))
            assert hashlib.sha256((directory/'copy').read_bytes()).digest() == hashlib.sha256(binary).digest()
        finally:
            subprocess.run(['/usr/bin/docker', 'rm', '-f', container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)
            subprocess.run(['/usr/bin/docker', 'image', 'rm', '-f', image], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)
    print(json.dumps({'profile': 'x64-docker', 'capability': 'docker-shell-v1', 'dockerVersion': info['ServerVersion'], 'cgroupDriver': info['CgroupDriver'], 'cgroupVersion': str(info['CgroupVersion']), 'storageDriver': info['Driver'], 'platform': 'linux-x64', 'credentialIsolation': 'separate-uid-v1', 'containerCredentialIsolation': True, 'containerMetadataBlocked': True}))


if __name__ == '__main__':
    main()
