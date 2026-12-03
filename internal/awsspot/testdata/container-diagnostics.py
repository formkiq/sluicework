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

class DeliveryPolicy(unittest.TestCase):
    def test_failed_shutdown_replay_preserves_prior_serial_acceptance(self):
        for later in ('unavailable','partial'):
            with self.subTest(replay=later):
                journals=[];writes=[]
                def serial(line):
                    if line.startswith(b'Sluicework hook lifecycle '):
                        writes.append(line)
                        if len(writes)>1:return len(line)+1,0 if later=='unavailable' else 3
                    return len(line)+1,len(line)+1
                def journal(line):journals.append(line);return True
                value=dict(record,phase='run_container_step',exitCode=7)
                delivery=module['Delivery'](True,journal,serial)
                delivery.pump([value]);delivery.pump([],final=True)
                entry=next(iter(delivery.pending.values()))
                self.assertEqual(entry['serial'],'accepted')
                trace=json.loads([v for v in journals if v.startswith(b'Sluicework hook delivery ')][-1].split(b'Sluicework hook delivery ',1)[1])
                self.assertEqual(trace['serial'],'accepted')
                self.assertEqual(trace['exitCode'],7)
                self.assertEqual(trace['version'],2)
                self.assertEqual(trace['replay']['status'],later)
                self.assertEqual(trace['replay']['attempts'],1)
                self.assertEqual(trace['serialAttempts'],1)
                self.assertEqual(trace['expectedBytes'],trace['writtenBytes'])
                self.assertGreater(trace['expectedBytes'],0)
                self.assertLess(trace['replay']['writtenBytes'],trace['replay']['expectedBytes'])

    def test_canonical_identity_and_nonblocking_native_journal_protocol(self):
        value=dict(record,phase='run_container_step',operation='inspect_exit',exitCode=7,reason='exit',signal=None,receivedSignal=None,elapsedMs=15)
        self.assertEqual(module['hashlib'].sha256(module['canonical'](value)).hexdigest(),'0f0c091d3ef480865afb35334300acda6a6a054b1e89b42ad9526c70a3dd9e16')
        client=mock.MagicMock();client.send.side_effect=lambda data:len(data)
        with mock.patch.object(module['socket'],'socket') as factory:
            factory.return_value.__enter__.return_value=client
            self.assertTrue(module['journal_write'](b'Sluicework hook lifecycle {}\n'))
        client.setblocking.assert_called_once_with(False)
        client.connect.assert_called_once_with('/run/systemd/journal/socket')
        self.assertIn(b'SYSLOG_IDENTIFIER=sluicework-hooks\nMESSAGE=Sluicework hook lifecycle {}\n',client.send.call_args.args[0])

    def test_reserved_critical_quota_survives_progress_and_success_chatter(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve(); root.chmod(0o700); seen = set()
            for n in range(64):
                file=root/f'1234567890000-{n}-aaaaaaaaaaaaaaaa.json'
                file.write_text(json.dumps(dict(record, state='started', exitCode=None))); file.chmod(0o600)
            self.assertEqual(len(collect(root, os.getuid(), seen)),32)
            for n in range(64):
                value=dict(record,state='finished',exitCode=0,reason='success',cleanup=dict(record['cleanup'],status='succeeded'))
                (root/f'1234567890000-{n}-aaaaaaaaaaaaaaaa.json').write_text(json.dumps(value))
            self.assertEqual(len(collect(root,os.getuid(),seen)),64)
            failure=dict(record, phase='run_container_step', exitCode=7)
            cleanup=dict(record, phase='cleanup_job', exitCode=0)
            for n, value in [(0,failure),(1,cleanup)]:
                (root/f'1234567890000-{n}-aaaaaaaaaaaaaaaa.json').write_text(json.dumps(value))
            found=collect(root,os.getuid(),seen)
            self.assertEqual(len(found),2)
            self.assertEqual({r['phase'] for r in found},{'run_container_step','cleanup_job'})

    def test_journal_and_serial_failures_retry_independently_and_replay_final_critical(self):
        journals, serials = [], []
        def journal(line):
            journals.append(line)
            return not (line.startswith(b'Sluicework hook lifecycle ') and sum(v.startswith(b'Sluicework hook lifecycle ') for v in journals)==1)
        def serial(line):
            serials.append(line)
            attempt=sum(v.startswith(b'Sluicework hook lifecycle ') for v in serials)
            return (len(line)+1, 3 if line.startswith(b'Sluicework hook lifecycle ') and attempt==1 else len(line)+1)
        delivery=module['Delivery'](True,journal,serial)
        delivery.pump([record]);delivery.pump([]);delivery.pump([],final=True)
        entry=next(iter(delivery.pending.values()))
        self.assertEqual((entry['journal'],entry['serial']),('accepted','accepted'))
        self.assertEqual((entry['ja'],entry['sa'],entry['replay']['attempts']),(2,2,1))
        traces=[json.loads(v.split(b'Sluicework hook delivery ',1)[1]) for v in journals if v.startswith(b'Sluicework hook delivery ')]
        self.assertEqual(traces[0]['serial'],'partial')
        self.assertEqual(traces[-1]['serial'],'accepted')
        self.assertEqual(len(entry['id']),64)
        self.assertNotIn(b'synthetic-secret',b''.join(journals+serials))

    def test_export_default_off_retry_and_deadline_are_bounded(self):
        serial=mock.Mock()
        delivery=module['Delivery'](False,lambda _:False,serial)
        for _ in range(8):delivery.pump([record])
        entry=next(iter(delivery.pending.values()))
        self.assertEqual(entry['ja'],3);serial.assert_not_called()
        before=entry['ja'];delivery.pump([],final=True,deadline=0)
        self.assertEqual(entry['ja'],before)

    def test_serial_completes_short_writes_and_reports_zero_or_partial_failures(self):
        with mock.patch('os.open',return_value=91),mock.patch('os.close'),mock.patch('os.write',side_effect=[2,3]):
            self.assertEqual(module['serial_write'](b'abc\n'),(5,5))
        with mock.patch('os.open',return_value=91),mock.patch('os.close'),mock.patch('os.write',side_effect=[2,BlockingIOError()]):
            self.assertEqual(module['serial_write'](b'abc\n'),(5,2))

class Supervisor(unittest.TestCase):
    def test_console_export_is_explicit_and_metadata_only(self):
        import sys
        sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'containers'))
        sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'docker'))
        import supervise
        import time
        for enabled in [False, True]:
            cfg = json.dumps({'expires': time.time()+60, 'hookDiagnosticsConsole': enabled})
            journal=mock.Mock(return_value=True)
            serial=mock.Mock(side_effect=lambda line:(len(line)+1,len(line)+1))
            delivery=module['Delivery'](journal=journal,serial=serial)
            child = mock.Mock(); child.poll.return_value = 0
            with mock.patch('pathlib.Path.read_text', return_value=cfg), mock.patch.object(supervise.pwd,'getpwnam', return_value=SimpleNamespace(pw_uid=os.getuid())), \
                 mock.patch.object(supervise,'Lifecycle'), mock.patch.object(supervise,'collect',return_value=[record]), mock.patch.object(supervise,'Delivery',return_value=delivery), \
                 mock.patch.object(supervise.subprocess,'Popen', return_value=child), mock.patch.object(supervise.subprocess,'run') as poweroff, mock.patch.object(supervise.signal,'signal'):
                supervise.main(hooks=True)
                self.assertTrue(poweroff.called)
                self.assertTrue(journal.called)
                if enabled:self.assertTrue(serial.called)
                else:serial.assert_not_called()

unittest.main()
