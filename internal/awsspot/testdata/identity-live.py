"""Run only inside the disposable Linux fixture, never on a workstation."""
from pathlib import Path
import os
import json
import pwd
import runpy
import subprocess

assert os.getuid() == 0
policy = runpy.run_path('/fixture/prepare.py')
def verify_policy(expected=None):
    try:
        return policy['validate_no_sudo'](expected)
    except policy['PolicyCommandError'] as error:
        print('Sudo fixture diagnostics: ' + json.dumps(error.diagnostics), flush=True)
        raise

# Emulate the stock image's ordinary user if its container variant omits one.
try:
    pwd.getpwnam('ubuntu')
except KeyError:
    subprocess.run(['useradd', '--create-home', 'ubuntu'], check=True)
files = [Path('/etc/subuid'), Path('/etc/subgid')]
for file in files:
    file.touch(exist_ok=True)
before = [file.read_bytes() for file in files]
# Exercise the actual bake account commands, without installing Docker or
# executing the recipe against a host. No mocked useradd behavior here.
source = Path('/fixture/bake.sh').read_text()
start = source.index('for user in runner sluicework-agent; do')
end = source.index('# A fixed disjoint range', start)
subprocess.run(['/bin/bash', '-Eeuo', 'pipefail', '-c', source[start:end]], check=True)
assert before == [file.read_bytes() for file in files], 'System accounts allocated subordinate ranges automatically'
for account, home, shell in [('runner', '/home/runner', '/bin/bash'), ('sluicework-agent', '/var/lib/sluicework-agent', '/usr/sbin/nologin')]:
    record = pwd.getpwnam(account)
    assert 0 < record.pw_uid < 1000 and 0 < record.pw_gid < 1000
    assert record.pw_dir == home and record.pw_shell == shell
    assert Path(home).is_dir()
    groups = subprocess.check_output(['id', '-Gn', account], text=True).split()
    assert groups == [account]
policy['reserve_subordinate_ids']()
policy['validate_subordinate_ids']()
identity = verify_policy()
verify_policy(identity)
# Run real sudo listing/policy validation for both limited and broad grants,
# malformed configuration, and grants to either runtime identity.
rule = Path('/etc/sudoers.d/sluicework-fixture')
for content in ['runner ALL=(root) NOPASSWD: /usr/bin/true\n',
                'runner ALL=(ALL:ALL) NOPASSWD: ALL\n',
                'sluicework-agent ALL=(root) NOPASSWD: /usr/bin/true\n',
                'this is an invalid sudoers rule (\n']:
    rule.write_text(content)
    rule.chmod(0o440)
    try:
        policy['validate_no_sudo'](identity)
    except ValueError:
        pass
    else:
        raise AssertionError('Sudo policy check accepted a grant or invalid policy')
    finally:
        rule.unlink()
verify_policy(identity)
# Demonstrate startup rejects new overlaps, including numeric owner spellings.
for file in files:
    original = file.read_text()
    file.write_text(original + '1234:296607:1\n')
    try:
        policy['validate_subordinate_ids']()
    except ValueError:
        pass
    else:
        raise AssertionError('Startup accepted an overlapping subordinate mapping')
    finally:
        file.write_text(original)
policy['validate_subordinate_ids']()
print('PASS stock Ubuntu system accounts, exclusive subordinate IDs, real sudo denials/grants and invalid policy rejection')
