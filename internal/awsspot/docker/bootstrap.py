#!/usr/bin/python3
"""Reviewed AMI entry point. Never runs a listener before readiness succeeds."""
import hashlib
import json
import os
from pathlib import Path
import platform
import pwd
import shutil
import stat
import subprocess


def main():
    if os.getuid() != 0 or platform.system() != 'Linux' or platform.machine() != 'x86_64':
        raise ValueError('Docker bootstrap requires native Linux x86-64')
    c = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    if c['capability'] != 'docker-shell-v1' or c['platform'] != 'linux-x64':
        raise ValueError('Docker capability differs from accepted allocation')
    assets = Path('/usr/local/libexec/sluicework-docker')
    for name, digest in c['dockerAssets'].items():
        file = assets/name
        meta = file.lstat()
        if not stat.S_ISREG(meta.st_mode) or meta.st_uid != 0 or meta.st_mode & 0o022 or hashlib.sha256(file.read_bytes()).hexdigest() != digest:
            raise ValueError('Docker runtime asset differs from reviewed release')
    job, agent = pwd.getpwnam('runner'), pwd.getpwnam('sluicework-agent')
    if not job.pw_uid or not agent.pw_uid or job.pw_uid == agent.pw_uid:
        raise ValueError('Docker identities are not separate')
    root = Path('/opt/sluicework-runner')
    root.mkdir(mode=0o755, exist_ok=False)
    archive = Path('/run/sluicework-spot/runner.tar.gz')
    subprocess.run(['/usr/bin/curl', '--fail', '--silent', '--show-error', '--location', '--proto', '=https', '--tlsv1.2', '--retry', '3', '--connect-timeout', '10', '--max-time', '180', c['package']['url'], '--output', str(archive)], check=True, timeout=240)
    if hashlib.sha256(archive.read_bytes()).hexdigest() != c['package']['sha256']:
        raise ValueError('Official runner package checksum differs')
    subprocess.run(['/usr/bin/tar', '-xzf', str(archive), '-C', str(root)], check=True, timeout=60)
    expected = root/'expected-job.json'
    expected.write_text(json.dumps({key: c[key] for key in ('job', 'label', 'platform')}))
    expected.chmod(0o644)
    shutil.copyfile(assets/'job-start.py', '/usr/local/libexec/sluicework-spot-start.py')
    os.chmod('/usr/local/libexec/sluicework-spot-start.py', 0o555)
    hook = Path('/usr/local/libexec/sluicework-spot-start.sh')
    hook.write_text('#!/bin/bash\nexec /usr/bin/python3 /usr/local/libexec/sluicework-spot-start.py\n')
    hook.chmod(0o555)
    subprocess.run(['/usr/bin/python3', str(assets/'prepare.py')], check=True, timeout=360)
    service = Path('/etc/systemd/system/sluicework-spot.service')
    service.write_text('[Unit]\nDescription=Sluicework isolated Docker job listener\nAfter=network-online.target\nWants=network-online.target\n[Service]\nType=simple\nExecStart=/usr/bin/python3 /usr/local/libexec/sluicework-docker/listen.py\nWorkingDirectory=/opt/sluicework-runner\nRestart=no\nNoNewPrivileges=no\nLimitCORE=0\nUMask=0077\n[Install]\nWantedBy=multi-user.target\n')
    subprocess.run(['/usr/bin/systemctl', 'daemon-reload'], check=True)
    subprocess.run(['/usr/bin/systemctl', 'enable', '--now', 'sluicework-spot.service'], check=True)


if __name__ == '__main__':
    main()
