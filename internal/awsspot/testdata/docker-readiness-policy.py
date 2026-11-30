"""Portable regressions for the shipped readiness helpers; no host daemon changes."""
import json
import contextlib
import io
from pathlib import Path
import runpy
import stat
import subprocess
import sys
import tempfile
import unittest

policy = runpy.run_path(sys.argv.pop(1))
wait = policy['wait_for_docker']
failure = policy['startup_failure']


def private_failure(*args, **kwargs):
    with contextlib.redirect_stderr(io.StringIO()) as output:
        failure(*args, **kwargs)
    return output.getvalue()


class Clock:
    def __init__(self):
        self.now = 0

    def __call__(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class ReadinessTests(unittest.TestCase):
    def test_slow_info_calls_are_transient_then_recover(self):
        clock, calls = Clock(), []

        def execute(args, **kwargs):
            calls.append(kwargs['timeout'])
            self.assertEqual(args, ['job-identity', '/usr/bin/docker', 'info', '--format', '{{json .}}'])
            if len(calls) <= 2:
                clock.now += kwargs['timeout']
                raise subprocess.TimeoutExpired(args, kwargs['timeout'], stderr=b'daemon starting')
            return subprocess.CompletedProcess(args, 0, '{}', '')

        wait(['job-identity'], timeout=30, clock=clock, sleep=clock.sleep, execute=execute)
        self.assertEqual(calls, [5, 5, 5])
        self.assertLess(clock.now, 30)

    def test_per_call_and_sleep_never_exceed_the_overall_deadline(self):
        clock, calls = Clock(), []

        def execute(args, **kwargs):
            calls.append(kwargs['timeout'])
            clock.now += kwargs['timeout']
            raise subprocess.TimeoutExpired(args, kwargs['timeout'], stderr=b'last daemon probe')

        with self.assertRaisesRegex(RuntimeError, 'last daemon probe'):
            wait([], timeout=6.5, clock=clock, sleep=clock.sleep, execute=execute)
        self.assertEqual(calls, [5, .5])
        self.assertEqual(clock.now, 6.5)

    def test_nonzero_info_is_retried_and_retains_the_last_error(self):
        clock, codes = Clock(), []

        def execute(args, **kwargs):
            codes.append(len(codes))
            return subprocess.CompletedProcess(args, 1, '', f'probe failure {len(codes)}')

        with self.assertRaisesRegex(RuntimeError, 'probe failure 3'):
            wait([], timeout=3, clock=clock, sleep=clock.sleep, execute=execute)
        self.assertEqual(clock.now, 3)

    def test_manual_rootless_config_keeps_private_socket_storage_and_nnp(self):
        config = policy['daemon_config'](Path('/var/lib/sluicework-docker/data'))
        self.assertEqual(config['exec-opts'], ['native.cgroupdriver=cgroupfs'])
        self.assertEqual(config['hosts'], ['unix:///run/sluicework-docker/docker.sock'])
        self.assertEqual(config['storage-driver'], 'overlay2')
        self.assertIs(config['no-new-privileges'], True)
        self.assertIs(config['features']['containerd-snapshotter'], False)

    def test_failure_report_is_private_bounded_and_redacts_credentials(self):
        secret = 'synthetic-one-use-grant'

        def execute(args, **kwargs):
            self.assertEqual(args[:3], ['/usr/bin/journalctl', '--unit=sluicework-rootless-docker.service', '--no-pager'])
            self.assertEqual(kwargs['timeout'], 5)
            return subprocess.CompletedProcess(args, 0, 'x'*20000 + '\n' + secret + '\npassword=sensitive\ndaemon failed\n', '')

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)/'failure.json'
            error = subprocess.CalledProcessError(1, ['/usr/bin/docker', 'run'], stderr=b'cgroup probe failed')
            emitted = private_failure('job-identity-container-probe', error, (secret,), path=path, execute=execute)
            report = json.loads(path.read_text())
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
            self.assertIn('cgroup probe failed', report['probeError'])
            self.assertIn('daemon failed', report['daemonLog'])
            self.assertNotIn(secret, path.read_text())
            self.assertNotIn('sensitive', path.read_text())
            self.assertEqual(json.loads(emitted)['dockerStartupFailure'], report)
            self.assertLessEqual(len(report['daemonLog']), 8192)
            self.assertLessEqual(len(report['probeError']), 4096)
            with self.assertRaises(FileExistsError):
                private_failure('retry', error, path=path, execute=execute)

    def test_unavailable_journal_does_not_hide_probe_failure_and_symlinks_are_refused(self):
        def execute(args, **kwargs):
            raise subprocess.TimeoutExpired(args, 5)

        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)/'failure.json'
            private_failure('docker-info', RuntimeError('last probe failed'), path=path, execute=execute)
            report = json.loads(path.read_text())
            self.assertEqual(report['daemonLog'], 'Daemon journal unavailable')
            self.assertIn('last probe failed', report['probeError'])
            link = Path(directory)/'link'
            link.symlink_to(path)
            before = path.read_bytes()
            with self.assertRaises(OSError):
                private_failure('docker-info', RuntimeError('changed'), path=link, execute=execute)
            self.assertEqual(path.read_bytes(), before)


if __name__ == '__main__':
    unittest.main()
