#!/usr/bin/env python3
"""Non-installing identity-policy checks for a private disposable Ubuntu AMI.

Run from the same reviewed source checkout as the bake/dispatcher. Never launches
AWS resources, changes accounts, rewrites hosts/sudoers, or publishes diagnostics.
"""
import sys
sys.dont_write_bytecode = True
import argparse
import json
import os
from pathlib import Path
import platform
import pwd
import runpy
import socket
import subprocess


def verify_environment():
    if os.geteuid() != 0 or platform.system() != 'Linux' or platform.machine() != 'x86_64':
        raise ValueError('Run as root only on the disposable native Linux x86-64 AMI')
    release = platform.freedesktop_os_release()
    if release.get('ID') != 'ubuntu' or release.get('VERSION_ID') != '24.04':
        raise ValueError('The reviewed image requires stock Ubuntu 24.04')
    # Diagnose the actual AMI environment. Do not hide sudo warnings or repair
    # /etc/hosts here; a network-disabled test container is a different fixture.
    socket.getaddrinfo(socket.gethostname(), None)


def verify_baked_accounts(policy):
    identities = []
    for account, home, shell in [('runner', '/home/runner', '/bin/bash'),
                                 ('sluicework-agent', '/var/lib/sluicework-agent', '/usr/sbin/nologin')]:
        record = pwd.getpwnam(account)
        if record.pw_uid == 0 or record.pw_gid == 0 or record.pw_dir != home or record.pw_shell != shell:
            raise ValueError('Baked account identity/home/shell differs')
        if os.getgrouplist(account, record.pw_gid) != [record.pw_gid]:
            raise ValueError('Baked account retains supplementary groups')
        if any(policy['SUBORDINATE_START'] <= value < policy['SUBORDINATE_START'] + policy['SUBORDINATE_COUNT'] for value in (record.pw_uid, record.pw_gid)):
            raise ValueError('Baked account overlaps subordinate identities')
        identities.append((record.pw_uid, record.pw_gid))
    if identities[0][0] == identities[1][0] or identities[0][1] == identities[1][1]:
        raise ValueError('Listener and job identities are not distinct')
    policy['validate_subordinate_ids']()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('mode', choices=('preflight', 'after-bake'))
    args = parser.parse_args()
    verify_environment()
    source = Path(__file__).resolve().parents[2]/'internal/awsspot/docker/prepare.py'
    policy = runpy.run_path(str(source))
    try:
        if args.mode == 'preflight':
            # Accounts need not exist yet; inspect the real stock toolchain.
            identity = policy['sudo_identity']()
        else:
            manifest = Path('/etc/sluicework/docker-image.json')
            policy['protected'](manifest)
            expected = json.loads(manifest.read_text())
            verify_baked_accounts(policy)
            identity = policy['validate_no_sudo'](expected)
        print(json.dumps({'mode': args.mode, 'platform': 'linux-x64', 'ubuntu': '24.04',
                          **identity, 'policyVerified': args.mode == 'after-bake'}))
        return 0
    except policy['PolicyCommandError'] as error:
        # Keep this output private: a real AMI may report private hostnames or
        # policy paths. No credentials or JIT grants are passed to these calls.
        print(json.dumps({'stage': 'sudo-policy', **error.diagnostics}), file=sys.stderr)
        return 1


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        print(json.dumps({'stage': 'identity-verification', 'error': str(error)}), file=sys.stderr)
        raise SystemExit(1)
