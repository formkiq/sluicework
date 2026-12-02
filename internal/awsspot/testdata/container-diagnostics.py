"""Portable root-collector policy test. No root, Docker, AWS or console access."""
import json
import os
from pathlib import Path
import runpy
import tempfile
import unittest
from unittest import mock
from types import SimpleNamespace

module = runpy.run_path(str(Path(__file__).resolve().parents[1]/'containers/collect.py'))
collect, sanitize = module['collect'], module['sanitize']
record = dict(version=2, operation='exec', phase='run_script_step', state='finished', startedAt=1234567890000, elapsedMs=1234,
              reason='aborted', exitCode=143, signal='SIGTERM', receivedSignal='SIGTERM',
              cleanup=dict(operation='cleanup', status='failed', reason='exit', exitCode=9, signal=None))

class Policy(unittest.TestCase):
    def test_fixed_schema_discards_inputs_and_messages(self):
        value = dict(record, input='synthetic-secret', error='synthetic-secret', argv=['synthetic-secret'])
        value['cleanup'] = dict(record['cleanup'], message='synthetic-secret')
        self.assertIsNone(sanitize(value))
        for field in ['phase', 'state', 'version']:
            self.assertIsNone(sanitize(dict(record, **{field: ['synthetic-secret']})))
    def test_malformed_records_are_rejected_not_repaired(self):
        for field, invalid in [('operation', 'synthetic-secret'), ('reason', 'unknown'), ('exitCode', 999), ('signal', 'SIGSECRET'),
                               ('receivedSignal', ['SIGTERM']), ('elapsedMs', True), ('startedAt', None)]:
            self.assertIsNone(sanitize(dict(record, **{field: invalid})))
        for field, invalid in [('operation', 'synthetic-secret'), ('status', 'unknown'), ('reason', 'unknown'), ('exitCode', -1), ('signal', 15)]:
            self.assertIsNone(sanitize(dict(record, cleanup=dict(record['cleanup'], **{field: invalid}))))
        self.assertIsNone(sanitize(dict(record, state='unknown')))
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve(); root.chmod(0o700)
            file = root/'1234567890000-1-aaaaaaaaaaaaaaaa.json'
            for raw in [json.dumps(record).replace('"version": 2', '"version": 2, "version": 1'),
                        json.dumps(record).replace('"status": "failed"', '"status": "failed", "status": "succeeded"'),
                        json.dumps(dict(record, reason='unknown'))]:
                file.write_text(raw); file.chmod(0o600)
                self.assertEqual(collect(root, os.getuid(), set()), [])
    def test_secure_read_and_dedup(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve(); root.chmod(0o700)
            file = root/'1234567890000-1-aaaaaaaaaaaaaaaa.json'
            file.write_text(json.dumps(record)); file.chmod(0o600)
            seen = set()
            self.assertEqual(collect(root, os.getuid(), seen), [record])
            self.assertEqual(collect(root, os.getuid(), seen), [])
            file.chmod(0o644)
            self.assertEqual(collect(root, os.getuid(), set()), [])
            file.chmod(0o600)
            file.unlink(); file.symlink_to(root/'missing')
            self.assertEqual(collect(root, os.getuid(), set()), [])
    def test_operation_changes_are_retained_without_repeating_elapsed_updates(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve(); root.chmod(0o700)
            file = root/'1234567890000-1-aaaaaaaaaaaaaaaa.json'
            seen = set()
            for operation, elapsed, expected in [('exec', 1, 1), ('exec', 2, 0), ('inspect_exit', 3, 1)]:
                file.write_text(json.dumps(dict(record, operation=operation, elapsedMs=elapsed))); file.chmod(0o600)
                self.assertEqual(len(collect(root, os.getuid(), seen)), expected)
    def test_limits_and_no_parent_symlinks(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve(); private = root/'private'; private.mkdir(mode=0o700)
            file = private/'1234567890000-1-aaaaaaaaaaaaaaaa.json'
            file.write_text('a'*2049); file.chmod(0o600)
            self.assertEqual(collect(private, os.getuid(), set()), [])
            link = root/'link'; link.symlink_to(private)
            self.assertEqual(collect(link, os.getuid(), set()), [])
            self.assertEqual(collect(private, os.getuid(), set(range(128))), [])

class Supervisor(unittest.TestCase):
    def test_console_export_is_explicit_and_metadata_only(self):
        source = (Path(__file__).resolve().parents[1]/'containers/listen.py').read_text()
        for enabled in [False, True]:
            cfg = json.dumps({'expires': 0, 'hookDiagnosticsConsole': enabled})
            private = sanitize(record)
            child = mock.Mock(); child.poll.return_value = 0
            with mock.patch('pathlib.Path.read_text', return_value=cfg), mock.patch('pwd.getpwnam', return_value=SimpleNamespace(pw_uid=os.getuid())), \
                 mock.patch('runpy.run_path', return_value={'collect': lambda *_: [private]}), \
                 mock.patch('subprocess.Popen', return_value=child), mock.patch('subprocess.run') as poweroff, \
                 mock.patch('os.open', return_value=91) as opened, mock.patch('os.write') as written, mock.patch('os.close'), mock.patch('builtins.print'):
                exec(compile(source, 'supervisor', 'exec'), {})
                self.assertTrue(poweroff.called)
                if enabled:
                    self.assertEqual(opened.call_args.args[0], '/dev/console')
                    self.assertNotIn(b'synthetic-secret', written.call_args.args[1])
                else:
                    opened.assert_not_called()
                    written.assert_not_called()

unittest.main()
