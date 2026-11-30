"""Portable policy tests: execute the shipped helpers, never host sudo/useradd."""
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

policy = runpy.run_path(sys.argv.pop(1))
reserve = policy['reserve_subordinate_ids']
validate = policy['validate_subordinate_ids']
no_sudo = policy['validate_no_sudo']
PACKAGE = '1.9.15p5-3ubuntu5.24.04.1'


class IdentityPolicyTests(unittest.TestCase):
    def files(self, directory, uid='', gid=''):
        for name, content in [('subuid', uid), ('subgid', gid)]:
            (directory/name).write_text(content)

    def test_reserves_both_files_without_reassigning_base_accounts(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            self.files(directory, 'ubuntu:100000:65536\n', 'ubuntu:100000:65536\n')
            reserve(directory)
            validate(directory)
            for name in ('subuid', 'subgid'):
                self.assertEqual((directory/name).read_text(), 'ubuntu:100000:65536\nrunner:231072:65536\n')

    def test_absent_files_are_initialized_and_symlinks_are_refused(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            reserve(directory)
            validate(directory)
            outside = directory/'original'
            (directory/'subuid').rename(outside)
            (directory/'subuid').symlink_to(outside)
            for operation in (reserve, validate):
                with self.assertRaises(ValueError):
                    operation(directory)
            self.assertEqual(outside.read_text(), 'runner:231072:65536\n')

    def test_checks_both_files_before_writing_and_keeps_overlap_owner(self):
        for name in ('subuid', 'subgid'):
            for conflict in ['listener:231072:65536\n', '1001:296607:1\n', 'runner:100000:65536\n']:
                with self.subTest(name=name, conflict=conflict), tempfile.TemporaryDirectory() as temp:
                    directory = Path(temp)
                    self.files(directory)
                    (directory/name).write_text(conflict)
                    before = {p: p.read_bytes() for p in directory.iterdir()}
                    with self.assertRaises(ValueError):
                        reserve(directory)
                    self.assertEqual(before, {p: p.read_bytes() for p in directory.iterdir()})

    def test_startup_checks_every_owner_and_mapping_extent(self):
        base = 'runner:231072:65536\n'
        invalid = ['', base + base, 'runner:231072:1\n', base + 'listener:231071:2\n',
                   base + '998:296607:1\n', base + 'other:0:4294967296\n',
                   base + 'other:1:0\n', base + 'malformed\n', base + 'other:-1:2\n']
        for name in ('subuid', 'subgid'):
            for content in invalid:
                with self.subTest(name=name, content=content), tempfile.TemporaryDirectory() as temp:
                    directory = Path(temp)
                    self.files(directory, base, base)
                    (directory/name).write_text(content)
                    with self.assertRaises(ValueError):
                        validate(directory)
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            valid = 'before:165536:65536\n' + base + 'after:296608:65536\n'
            self.files(directory, valid, valid)
            validate(directory)

    def query(self, args, **kwargs):
        self.assertEqual(kwargs['env']['LC_ALL'], 'C')
        self.assertEqual(kwargs['env']['LANG'], 'C')
        self.assertTrue(kwargs['capture_output'])
        self.assertTrue(kwargs['text'])
        self.assertEqual(kwargs['timeout'], 10)
        if args == ['/usr/bin/sudo', '--version']:
            return subprocess.CompletedProcess(args, 0, 'Sudo version 1.9.15p5\nSudoers policy plugin version 1.9.15p5\n', '')
        if args == ['/usr/bin/dpkg-query', '-W', '-f=${Version}', 'sudo']:
            return subprocess.CompletedProcess(args, 0, PACKAGE, '')
        if args == ['/usr/sbin/visudo', '-c']:
            return subprocess.CompletedProcess(args, 0, '/etc/sudoers: parsed OK\n', '')
        self.assertIn(args, [['/usr/bin/sudo', '-n', '-l', '-U', account] for account in ('runner', 'sluicework-agent')])
        return subprocess.CompletedProcess(args, 0, f'User {args[-1]} is not allowed to run sudo on fixture-host.\n', '')

    def test_exit_zero_explicit_denial_is_accepted_for_both_accounts(self):
        with patch.object(subprocess, 'run', side_effect=self.query) as query:
            result = no_sudo()
            self.assertEqual(result, {'sudoVersion': '1.9.15p5', 'sudoPackageVersion': PACKAGE})
            self.assertEqual(query.call_count, 5)
            no_sudo(result)

    def test_limited_broad_mixed_and_unrecognized_listings_fail_closed(self):
        invalid = [
            'User runner may run the following commands on fixture-host:\n    (root) NOPASSWD: /usr/bin/true\n',
            'User runner may run the following commands on fixture-host:\n    (ALL : ALL) ALL\n',
            '', 'permission denied\n',
            'User another-account is not allowed to run sudo on fixture-host.\n',
            'User runner is not allowed to run sudo on fixture-host.\n    (root) /bin/sh\n',
            'User runner is not allowed to run sudo on fixture-host.\n\n',
        ]
        for account in ('runner', 'sluicework-agent'):
            for output in invalid:
                def reply(args, **kwargs):
                    result = self.query(args, **kwargs)
                    if args == ['/usr/bin/sudo', '-n', '-l', '-U', account]:
                        result.stdout = output.replace('runner', account)
                    return result
                with self.subTest(account=account, output=output), patch.object(subprocess, 'run', side_effect=reply), self.assertRaises(ValueError):
                    no_sudo()

    def test_query_errors_nonzero_denials_and_stderr_fail_closed(self):
        for account in ('runner', 'sluicework-agent'):
            for code, error in [(1, ''), (-9, ''), (0, 'sudo: unable to resolve host\n'), (0, ' '), (2, 'sudoers parse error\n')]:
                def reply(args, **kwargs):
                    result = self.query(args, **kwargs)
                    if args == ['/usr/bin/sudo', '-n', '-l', '-U', account]:
                        result.returncode, result.stderr = code, error
                    return result
                with self.subTest(account=account, code=code, error=error), patch.object(subprocess, 'run', side_effect=reply), self.assertRaises(ValueError):
                    no_sudo()

    def test_failed_command_preserves_diagnostics_without_logging_policy_data(self):
        result = subprocess.CompletedProcess(['/usr/bin/sudo', '--version'], 0, 'version output', 'synthetic failure')
        with patch.object(subprocess, 'run', return_value=result):
            with self.assertRaises(policy['PolicyCommandError']) as caught:
                no_sudo()
        self.assertEqual(caught.exception.diagnostics['returncode'], 0)
        self.assertEqual(caught.exception.diagnostics['stderr'], 'synthetic failure')
        self.assertNotIn('synthetic failure', str(caught.exception))

    def test_invalid_sudoers_stops_before_any_account_listing(self):
        def reply(args, **kwargs):
            result = self.query(args, **kwargs)
            if args == ['/usr/sbin/visudo', '-c']:
                result.returncode, result.stderr = 1, 'syntax error\n'
            return result
        with patch.object(subprocess, 'run', side_effect=reply) as query, self.assertRaises(ValueError):
            no_sudo()
        self.assertEqual(query.call_count, 3)

    def test_timeouts_and_missing_binaries_never_establish_denial(self):
        for failure in [subprocess.TimeoutExpired('sudo', 10), FileNotFoundError('sudo')]:
            with self.subTest(failure=type(failure).__name__), patch.object(subprocess, 'run', side_effect=failure), self.assertRaises((subprocess.TimeoutExpired, FileNotFoundError)):
                no_sudo()

    def test_unqualified_or_changed_package_is_rejected(self):
        for expected in [{}, {'sudoVersion': '1.9.15p5', 'sudoPackageVersion': '1.9.15p5-previous'}, {'sudoVersion': 'different', 'sudoPackageVersion': PACKAGE}]:
            with self.subTest(expected=expected), patch.object(subprocess, 'run', side_effect=self.query), self.assertRaises(ValueError):
                no_sudo(expected)
        for target, value in [('version', 'Sudo version 1.9.16\n'), ('package', 'unrecognized')]:
            def reply(args, **kwargs):
                result = self.query(args, **kwargs)
                if target == 'version' and args[1] == '--version' or target == 'package' and args[0] == '/usr/bin/dpkg-query':
                    result.stdout = value
                return result
            with self.subTest(target=target), patch.object(subprocess, 'run', side_effect=reply), self.assertRaises(ValueError):
                no_sudo()


if __name__ == '__main__':
    unittest.main()
