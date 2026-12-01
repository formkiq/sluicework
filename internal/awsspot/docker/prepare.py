#!/usr/bin/python3
"""Root-only, one-VM bootstrap. Must finish before the listener connects."""
import base64
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import shutil
import stat
import subprocess
import sys
import time

ASSETS = Path('/usr/local/libexec/sluicework-docker')
LISTENER = Path('/opt/sluicework-runner')
WORKER = Path('/opt/sluicework-worker')


def run(*args, **kwargs):
    return subprocess.run(args, check=True, timeout=kwargs.pop('timeout', 90), **kwargs)


def protected(file):
    info = file.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
        raise ValueError('Docker image assets must be root-owned regular files')


def unique_json_fields(pairs):
    result, seen = {}, set()
    for key, value in pairs:
        # The runner's settings reader is case-insensitive. Reject ambiguous
        # duplicates before validating/overriding any protected setting.
        if key.casefold() in seen:
            raise ValueError('Ambiguous pinned runner JSON fields')
        seen.add(key.casefold())
        result[key] = value
    return result


def decode_jit(value, expected_name):
    raw = json.loads(base64.b64decode(value, validate=True), object_pairs_hook=unique_json_fields)
    if not isinstance(raw, dict) or set(raw) != {'.runner', '.credentials', '.credentials_rsaparams'} or any(not isinstance(content, str) for content in raw.values()):
        raise ValueError('Unsupported pinned runner JIT schema')
    decoded = {key: base64.b64decode(content, validate=True) for key, content in raw.items()}
    settings = json.loads(decoded['.runner'], object_pairs_hook=unique_json_fields)
    if not isinstance(settings, dict):
        raise ValueError('Unsupported pinned runner settings schema')
    protected_names = {'Ephemeral', 'AgentName', 'DisableUpdate', 'WorkFolder'}
    if any(key.casefold() in {name.casefold() for name in protected_names} and key not in protected_names for key in settings):
        raise ValueError('Unsupported protected runner field casing')
    # GitHub JIT grants encode the canonical Ephemeral field as the string
    # "True". The pinned RunnerSettings also accepts its native JSON boolean.
    # Do not use truthiness: "False", nonempty strings and numbers are unsafe.
    ephemeral = settings.get('Ephemeral')
    if not (ephemeral is True or (type(ephemeral) is str and ephemeral.casefold() == 'true')):
        raise ValueError('Docker runner must be ephemeral')
    if type(expected_name) is not str or not expected_name or settings.get('AgentName') != expected_name:
        raise ValueError('Listener JIT identity differs from its allocation')
    settings['Ephemeral'] = True
    settings['DisableUpdate'] = True
    settings['WorkFolder'] = '/home/runner/work'
    decoded['.runner'] = json.dumps(settings).encode()
    return decoded


SUBORDINATE_START = 231072
SUBORDINATE_COUNT = 65536
SUDO_VERSION = '1.9.15p5'


def subordinate_entries(content):
    entries = []
    for line in content.splitlines():
        if not line or line.startswith('#'):
            continue
        fields = line.split(':')
        if len(fields) != 3 or not re.fullmatch(r'[A-Za-z0-9_][A-Za-z0-9_.-]*\$?', fields[0]) or not all(re.fullmatch(r'[0-9]+', value) for value in fields[1:]):
            raise ValueError('Malformed subordinate identity mapping')
        owner, start, count = fields[0], int(fields[1]), int(fields[2])
        if count <= 0 or start + count > 2**32 - 1:
            raise ValueError('Invalid subordinate identity extent')
        entries.append((owner, start, count))
    return entries


def overlaps_runner(start, count):
    return max(start, SUBORDINATE_START) < min(start + count, SUBORDINATE_START + SUBORDINATE_COUNT)


def subordinate_content(file, allow_missing=False):
    if file.is_symlink():
        raise ValueError('Subordinate identity files must not be symlinks')
    try:
        return file.read_text(encoding='ascii')
    except FileNotFoundError:
        if allow_missing:
            return ''
        raise ValueError('Missing subordinate identity mapping')


def reserve_subordinate_ids(directory=Path('/etc')):
    # Inspect BOTH files before changing either. Existing ownership, including
    # a stale runner entry on a supposedly clean builder, must not be erased.
    contents = {directory/name: subordinate_content(directory/name, allow_missing=True) for name in ('subuid', 'subgid')}
    for content in contents.values():
        for owner, start, count in subordinate_entries(content):
            if owner == 'runner' or overlaps_runner(start, count):
                raise ValueError('Subordinate identity range is already assigned')
    for file, content in contents.items():
        file.write_text(content.rstrip('\n') + ('\n' if content else '') + f'runner:{SUBORDINATE_START}:{SUBORDINATE_COUNT}\n', encoding='ascii')


def validate_subordinate_ids(directory=Path('/etc')):
    for name in ('subuid', 'subgid'):
        entries = subordinate_entries(subordinate_content(directory/name))
        if [entry for entry in entries if entry[0] == 'runner'] != [('runner', SUBORDINATE_START, SUBORDINATE_COUNT)]:
            raise ValueError('Unexpected rootless UID/GID mapping')
        if any(owner != 'runner' and overlaps_runner(start, count) for owner, start, count in entries):
            raise ValueError('Another account overlaps the rootless UID/GID mapping')


class PolicyCommandError(ValueError):
    def __init__(self, args, result):
        # Production errors stay generic. The synthetic fixture can explicitly
        # print bounded diagnostics without discarding the underlying failure.
        super().__init__('Cannot verify local sudo policy')
        self.diagnostics = {'command': args, 'returncode': result.returncode,
                            'stdout': result.stdout[:8192], 'stderr': result.stderr[:8192]}


def policy_command(args):
    # Never inherit locale, sudo configuration overrides or loader variables.
    result = subprocess.run(args, capture_output=True, text=True, timeout=10,
                            env={'LC_ALL': 'C', 'LANG': 'C', 'HOME': '/root', 'PATH': '/usr/sbin:/usr/bin:/sbin:/bin'})
    if result.returncode != 0 or result.stderr:
        raise PolicyCommandError(args, result)
    return result.stdout


def sudo_identity():
    version = policy_command(['/usr/bin/sudo', '--version']).splitlines()
    package = policy_command(['/usr/bin/dpkg-query', '-W', '-f=${Version}', 'sudo'])
    if not version or version[0] != 'Sudo version ' + SUDO_VERSION or not re.fullmatch(r'(?:[0-9]+:)?1\.9\.15p5-[A-Za-z0-9.+~]+', package):
        raise ValueError('Unqualified sudo version or Ubuntu package revision')
    return {'sudoVersion': SUDO_VERSION, 'sudoPackageVersion': package}


def validate_no_sudo(expected=None):
    identity = sudo_identity()
    if expected is not None and any(expected.get(key) != value for key, value in identity.items()):
        raise ValueError('Sudo package differs from the reviewed image manifest')
    policy_command(['/usr/sbin/visudo', '-c'])
    for account in ('runner', 'sluicework-agent'):
        output = policy_command(['/usr/bin/sudo', '-n', '-l', '-U', account])
        # A successful listing can explicitly deny access and return zero.
        # Require that one complete C-locale line for the queried account;
        # grants, mixed output, errors and unknown formats all fail closed.
        denial = r'User ' + re.escape(account) + r' is not allowed to run sudo on [A-Za-z0-9][A-Za-z0-9_.-]{0,252}\.\n'
        if not re.fullmatch(denial, output):
            raise ValueError('Account lacks an explicit recognized sudo denial')
    return identity


def daemon_config(data):
    # The daemon is manually supervised, without a job-accessible user bus.
    # Explicit cgroupfs selects Docker's rootless "none" cgroup driver instead
    # of auto-selecting systemd and looking for an absent user slice. Container
    # cgroup limits remain unsupported; VM sizing bounds host resources.
    return {'hosts': ['unix:///run/sluicework-docker/docker.sock'], 'data-root': str(data),
            'exec-opts': ['native.cgroupdriver=cgroupfs'], 'storage-driver': 'overlay2',
            'features': {'containerd-snapshotter': False}, 'no-new-privileges': True,
            'log-driver': 'local', 'log-opts': {'max-size': '10m', 'max-file': '3'}}


def diagnostic_excerpt(value, limit=4096, secrets=()):
    if isinstance(value, bytes):
        value = value.decode('utf-8', errors='replace')
    value = str(value or '')
    for secret in secrets:
        if secret:
            value = value.replace(secret, '[redacted]')
    value = re.sub(r'[^\x20-\x7e\n\t]', '?', value)
    lines = ['[redacted diagnostic line]' if re.search(
        r'(?i)authorization|bearer|password|token|secret|credential|\bjit\b|private.?key', line)
        else line for line in value.splitlines()]
    return '\n'.join(lines)[-limit:]


def wait_for_docker(command, timeout=90, *, clock=time.monotonic, sleep=time.sleep, execute=subprocess.run):
    deadline = clock() + timeout
    last_error = 'Docker info has not succeeded'
    while (remaining := deadline - clock()) > 0:
        try:
            result = execute(command + ['/usr/bin/docker', 'info', '--format', '{{json .}}'],
                             capture_output=True, text=True, timeout=min(5, remaining))
            if result.returncode == 0 and clock() < deadline:
                return
            last_error = f'Docker info exited {result.returncode}: ' + diagnostic_excerpt(result.stderr or result.stdout)
        except subprocess.TimeoutExpired as error:
            last_error = 'Docker info call timed out: ' + diagnostic_excerpt(error.stderr or error.stdout)
        remaining = deadline - clock()
        if remaining > 0:
            sleep(min(1, remaining))
    raise RuntimeError('Rootless Docker readiness deadline expired; last probe: ' + last_error)


def startup_failure(stage, error, secrets=(), *, path=Path('/var/log/sluicework-docker-startup-failure.json'), execute=subprocess.run):
    # Retain a private report and emit only the bounded/redacted form into the
    # private boot log before shutdown. Never include listener configuration,
    # unfiltered journal output or any of this report in public queue receipts.
    detail = str(error)
    if isinstance(error, subprocess.CalledProcessError):
        detail += '\n' + diagnostic_excerpt(error.stderr or error.stdout, secrets=secrets)
    elif isinstance(error, subprocess.TimeoutExpired):
        detail += '\n' + diagnostic_excerpt(error.stderr or error.stdout, secrets=secrets)
    try:
        journal = execute(['/usr/bin/journalctl', '--unit=sluicework-rootless-docker.service',
                           '--no-pager', '--output=cat', '--lines=80'],
                          capture_output=True, text=True, timeout=5)
        logs = journal.stdout if journal.returncode == 0 else journal.stderr
    except (OSError, subprocess.SubprocessError):
        logs = 'Daemon journal unavailable'
    report = {'stage': stage, 'probeError': diagnostic_excerpt(detail, secrets=secrets),
              'daemonLog': diagnostic_excerpt(logs, limit=8192, secrets=secrets)}
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as output:
        json.dump(report, output, ensure_ascii=True)
    print(json.dumps({'dockerStartupFailure': report}, ensure_ascii=True), file=sys.stderr, flush=True)


def configure_workspace_access():
    # The pinned listener enumerates every workspace parent, not just traverses
    # it. Grant only this named identity read/execute on the job home. Do not
    # grant home writes, recursive/default home access or shared group membership.
    Path('/home/runner').chmod(0o711)
    run('/usr/bin/setfacl', '-m', 'u:sluicework-agent:r-x', '/home/runner')
    run('/usr/bin/setfacl', '-m', 'u:sluicework-agent:rwx,d:u:sluicework-agent:rwx', '/home/runner/work')
    # Probe the effective permissions as the listener before it can connect.
    # No output, secret paths, user services or privilege elevation are needed.
    code = '''import os,sys
from pathlib import Path
directory=Path(sys.argv[1])
while True:
    with os.scandir(directory) as entries:
        next(entries,None)
    if directory.parent==directory:
        break
    directory=directory.parent
'''
    run('/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/setpriv', '--no-new-privs',
        '--', '/usr/bin/python3', '-I', '-c', code, '/home/runner/work')


def main():
    assert os.getuid() == 0
    c = json.loads(Path('/run/sluicework-spot/config.json').read_text())
    manifest_path = Path('/etc/sluicework/docker-image.json')
    protected(manifest_path)
    manifest = json.loads(manifest_path.read_text())
    if manifest.get('version') != c['imageVersion'] or manifest.get('dockerVersion') != '29.10.1' or manifest.get('runnerVersion') != '2.338.2':
        raise ValueError('Docker image manifest differs from accepted profile')
    for name, digest in c['dockerAssets'].items():
        file = ASSETS/name
        protected(file)
        if hashlib.sha256(file.read_bytes()).hexdigest() != digest:
            raise ValueError('Docker image asset differs from reviewed dispatcher release')
    helper = ASSETS/'worker-launch'
    protected(helper)
    if hashlib.sha256(helper.read_bytes()).hexdigest() != manifest.get('workerLaunchSHA256'):
        raise ValueError('Worker isolation helper differs from baked manifest')
    protected(Path('/usr/local/share/sluicework/docker-probe'))
    if hashlib.sha256(Path('/usr/local/share/sluicework/docker-probe').read_bytes()).hexdigest() != manifest.get('probeSHA256'):
        raise ValueError('Docker readiness probe differs from baked manifest')
    job, agent = pwd.getpwnam('runner'), pwd.getpwnam('sluicework-agent')
    if not job.pw_uid or not agent.pw_uid or job.pw_uid == agent.pw_uid or not job.pw_gid or not agent.pw_gid or job.pw_gid == agent.pw_gid or any(SUBORDINATE_START <= value < SUBORDINATE_START + SUBORDINATE_COUNT for value in (job.pw_uid, job.pw_gid, agent.pw_uid, agent.pw_gid)) or helper.stat().st_gid != agent.pw_gid or stat.S_IMODE(helper.stat().st_mode) != 0o4750:
        raise ValueError('Invalid listener/job isolation identities or helper permissions')
    # No UID that can start processes outside NNP may have a sudo policy.
    validate_no_sudo(manifest)
    validate_subordinate_ids()
    for service in ('docker.service', 'docker.socket', 'containerd.service'):
        run('/usr/bin/systemctl', 'mask', '--now', service)
    if Path('/run/docker.sock').exists():
        raise ValueError('Rootful Docker socket still exists')
    # All egress owners, including subordinate UIDs, are denied both IMDS paths.
    for binary, address in (('/usr/sbin/iptables', '169.254.169.254'), ('/usr/sbin/ip6tables', 'fd00:ec2::254')):
        for chain in ('OUTPUT', 'FORWARD'):
            run(binary, '-I', chain, '-d', address, '-j', 'REJECT')
    if WORKER.exists():
        raise ValueError('Refusing to reuse an earlier job runtime')
    shutil.copytree(LISTENER, WORKER, ignore=shutil.ignore_patterns('.credentials*', '.runner', '_diag', '_work'))
    for path in [WORKER, *WORKER.rglob('*')]:
        if path.is_symlink():
            raise ValueError('Runner runtime must not contain symlinks')
        os.chown(path, 0, 0)
        os.chmod(path, 0o755 if path.is_dir() or path.stat().st_mode & 0o111 else 0o644)
    decoded = decode_jit(c['jit'], c['label'])
    for name, content in decoded.items():
        file = LISTENER/name
        file.write_bytes(content)
        os.chown(file, agent.pw_uid, agent.pw_gid)
        file.chmod(0o600)
    (WORKER/'.runner').write_bytes(decoded['.runner'])
    (WORKER/'.runner').chmod(0o644)
    for root, user in ((LISTENER, agent),):
        for path in [root, *root.rglob('*')]:
            os.chown(path, user.pw_uid, user.pw_gid)
    LISTENER.chmod(0o700)
    (LISTENER/'bin/Runner.Worker').unlink()
    (LISTENER/'bin/Runner.Worker').symlink_to(helper)
    for directory in (WORKER/'_diag', Path('/home/runner/tmp'), Path('/home/runner/work'), Path('/run/sluicework-docker')):
        directory.mkdir(mode=0o700, parents=True, exist_ok=False)
        os.chown(directory, job.pw_uid, job.pw_gid)
    configure_workspace_access()
    private = Path('/var/lib/sluicework-agent')
    private.mkdir(mode=0o700, exist_ok=True)
    os.chown(private, agent.pw_uid, agent.pw_gid)
    private.chmod(0o700)
    (private/'tmp').mkdir(mode=0o700, exist_ok=True)
    os.chown(private/'tmp', agent.pw_uid, agent.pw_gid)
    (private/'private-proof').write_text('listener-only readiness proof\n')
    os.chown(private/'private-proof', agent.pw_uid, agent.pw_gid)
    (private/'private-proof').chmod(0o600)
    # A separate 20 GiB filesystem bounds layers, images, volumes and build cache.
    disk = Path('/var/lib/sluicework-docker.img')
    data = Path('/var/lib/sluicework-docker/data')
    if disk.exists() or data.exists():
        raise ValueError('Refusing to reuse earlier Docker storage')
    data.parent.mkdir(mode=0o755, exist_ok=False)
    data.parent.chmod(0o755)
    data.mkdir()
    if shutil.disk_usage('/var/lib').free < 22 * 1024**3:
        raise ValueError('Insufficient disposable Docker disk space')
    run('/usr/bin/fallocate', '-l', '20G', str(disk))
    disk.chmod(0o600)
    run('/usr/sbin/mkfs.ext4', '-q', '-m', '0', str(disk))
    run('/usr/bin/mount', '-o', 'loop,nodev,nosuid,noatime', str(disk), str(data))
    os.chown(data, job.pw_uid, job.pw_gid)
    data.chmod(0o700)
    config = Path('/etc/sluicework/docker-daemon.json')
    config.write_text(json.dumps(daemon_config(data)))
    config.chmod(0o644)
    service = Path('/etc/systemd/system/sluicework-rootless-docker.service')
    service.write_text('[Unit]\nDescription=Sluicework private rootless Docker supervisor\n[Service]\nType=simple\nExecStart=/usr/local/libexec/sluicework-docker/daemon.sh\nRestart=no\nKillMode=control-group\nTimeoutStopSec=15\nLimitCORE=0\nUMask=0077\n')
    run('/usr/bin/systemctl', 'daemon-reload')
    command = ['/usr/sbin/runuser', '-u', 'runner', '--', '/usr/bin/setpriv', '--no-new-privs', '--', '/usr/bin/env', '-i', 'HOME=/home/runner', 'PATH=/usr/local/bin:/usr/bin:/bin', 'DOCKER_HOST=unix:///run/sluicework-docker/docker.sock']
    stage = 'daemon-start'
    try:
        run('/usr/bin/systemctl', 'start', 'sluicework-rootless-docker.service')
        stage = 'docker-info'
        wait_for_docker(command)
        stage = 'job-identity-container-probe'
        result = run(*command, '/usr/bin/python3', str(ASSETS/'probe.py'), capture_output=True, text=True, timeout=180)
        report = json.loads(result.stdout)
    except (OSError, subprocess.SubprocessError, ValueError, RuntimeError) as error:
        startup_failure(stage, error, secrets=(c['jit'],))
        raise RuntimeError('Rootless Docker startup failed; inspect root-only /var/log/sluicework-docker-startup-failure.json') from None
    report['imageVersion'] = c['imageVersion']
    report.update({key: manifest[key] for key in ('sudoVersion', 'sudoPackageVersion')})
    Path('/var/log/sluicework-docker-readiness.json').write_text(json.dumps(report))
    print(json.dumps(report), flush=True)
    # The listener starts from private files; no JIT secret in argv/environment.
    del c['jit']
    Path('/run/sluicework-spot/config.json').write_text(json.dumps(c))


if __name__ == '__main__':
    main()
