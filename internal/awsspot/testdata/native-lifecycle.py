"""Disposable native processes and real uploader loop; no AWS or host poweroff."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

runtime = Path(sys.argv.pop(1)).resolve()
sys.path.insert(0, str(runtime))
import supervise as native
import lifecycle
import ack_delivery

assets = Path(__file__).resolve().parents[1]


class NativeSupervisor(unittest.TestCase):
    def trial(self, result='clean', delivery='healthy'):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp); root.chmod(0o700)
            trace = lifecycle.Lifecycle(root)
            outbox = ack_delivery.Outbox(root/'outbox')
            config = dict(expires=time.time()+(1.6 if result == 'expiry' else 15), cpus=2, jit='synthetic-private-jit')
            if delivery != 'disabled': config['hookGrant'] = {'sessionToken': 'synthetic-private-grant'}
            ready, receipt = root/'ready', root/'receipt'
            real_popen = subprocess.Popen
            children, timers, commands, poweroffs = [], [], [], []
            previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)}
            def popen(command, **_):
                commands.append(command)
                if command[-1].endswith('ack_delivery.py'):
                    process = real_popen([sys.executable, '-B', str(assets/'testdata/live-uploader-child.py'), str(outbox.root), str(ready), str(receipt), delivery, str(runtime)], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
                    children.append(process)
                    end = time.monotonic()+4
                    while not ready.exists() and process.poll() is None and time.monotonic() < end: time.sleep(0.01)
                    self.assertTrue(ready.exists(), 'Disposable uploader did not become ready')
                    return process
                self.assertEqual(command[:6], ['/usr/bin/setpriv','--no-new-privs','--reuid=runner','--regid=runner','--init-groups','--'])
                self.assertEqual(command[-4:-2], ['/opt/sluicework-runner/bin/Runner.Listener', 'run'])
                self.assertIn('-i', command)
                self.assertFalse(any('hookGrant' in arg or 'synthetic-private-grant' in arg for arg in command))
                code = 'import time;time.sleep(0.3)' if result == 'clean' else 'raise SystemExit(143)' if result == 'early' else 'import os,signal;os.kill(os.getpid(),signal.SIGTERM)' if result == 'external' else 'import time;time.sleep(10)'
                process = real_popen([sys.executable, '-c', code], start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                children.append(process)
                if result == 'signal':
                    timer = threading.Timer(0.2, lambda: os.kill(os.getpid(), signal.SIGTERM))
                    timers.append(timer); timer.start()
                return process
            started = time.monotonic()
            try:
                with mock.patch.object(native, 'Lifecycle', return_value=trace), mock.patch.object(ack_delivery, 'Outbox', return_value=outbox), \
                     mock.patch('pathlib.Path.read_text', return_value=json.dumps(config)), \
                     mock.patch.object(native.subprocess, 'Popen', side_effect=popen), \
                     mock.patch.object(native.subprocess, 'run', side_effect=lambda *args,**kwargs: poweroffs.append(time.monotonic())):
                    native.main()
            finally:
                for timer in timers: timer.join(timeout=2)
                for sig, handler in previous.items(): signal.signal(sig, handler)
                for process in children:
                    if process.poll() is None: process.kill()
                    process.communicate(timeout=3)
            self.assertEqual(len(poweroffs), 1)
            records = [json.loads(line) for line in (root/'lifecycle.jsonl').read_text().splitlines()]
            self.assertTrue(all(lifecycle.validate(record) for record in records))
            self.assertNotIn('synthetic-private', json.dumps(records))
            final = next(record for record in records if record['event'] == 'poweroff')
            expected = dict(clean='listener_completed', early='unexpected_exit', signal='supervisor_signal', external='unexpected_exit', expiry='lifetime_expiring' if delivery != 'disabled' else 'lifetime_expired')[result]
            self.assertEqual(final['reason'], expected)
            self.assertEqual(final['sender'], 'unknown')
            self.assertEqual(final['signal'], 15 if result == 'signal' else None)
            if result == 'early':
                exited = next(record for record in records if record['component'] == 'listener' and record['event'] == 'exited')
                self.assertEqual(exited['exitCode'], 143)
                self.assertIsNone(exited['signal'])
                self.assertEqual(exited['sender'], 'unknown')
            if result == 'external':
                exited=next(record for record in records if record['event']=='exited')
                self.assertEqual(exited['signal'],15);self.assertIsNone(exited['exitCode']);self.assertEqual(exited['sender'],'unknown')
            if result == 'signal':
                first = next(record for record in records if record['event'] in ('signal','exited','poweroff'))
                self.assertEqual(first['component'], 'supervisor')
                self.assertEqual(first['event'], 'signal')
            if result == 'expiry':
                self.assertLess(poweroffs[0]-started, 2, 'Optional delivery extended the expiry')
                if delivery == 'disabled':
                    first = next(record for record in records if record['event'] == 'signal')
                    self.assertGreaterEqual(first['elapsedMs'], 1400, 'VM-local mode shortened the normal runtime')
            else: self.assertLess(poweroffs[0]-started, 4, 'Optional delivery delayed poweroff')
            if delivery == 'healthy':
                retained = [json.loads(line) for line in receipt.read_text().splitlines()]
                retained_records = [row['envelope']['record'] for row in retained]
                self.assertTrue(any(record == final for record in retained_records), 'Poweroff record not acknowledged before teardown')
                self.assertTrue(all(row['at'] <= poweroffs[0] for row in retained))
                self.assertTrue(all(row['envelope']['kind'] == 'lifecycle' and row['envelope']['allocationId'] == 'a'*64 for row in retained))
            elif receipt.exists():
                self.fail('Unavailable delivery claimed acknowledgment')
    def test_clean_early_signal_and_expiry_are_acknowledged_before_teardown(self):
        for result in ('clean','early','external','signal','expiry'):
            with self.subTest(result=result): self.trial(result)
    def test_unavailable_delivery_does_not_change_results_or_deadlines(self):
        for delivery in ('offline','expired','partial','disabled'):
            for result in ('early','expiry'):
                with self.subTest(delivery=delivery,result=result): self.trial(result, delivery)
    def test_native_transport_rejects_hook_and_delivery_records(self):
        self.assertIsNone(ack_delivery.sanitize({'raw':'private'}))
        self.assertFalse(ack_delivery.report_valid({'raw':'private'}))
        report = dict(version=2, recordId='a'*64, phase='cleanup_job', state='finished', exitCode=0,
            journal='accepted', serial='disabled', journalAttempts=1, serialAttempts=0, expectedBytes=0, writtenBytes=0,
            replay=dict(status='not_attempted', attempts=0, expectedBytes=0, writtenBytes=0))
        self.assertFalse(ack_delivery.report_valid(report))
        buffer = ack_delivery.Buffer('a'*64, lambda *_: {}, 100, clock=lambda: 0, wall=lambda: 1)
        buffer.add('report', 'delivery', report)
        self.assertEqual(buffer.entries, {})
    def test_diagnostic_disk_failures_do_not_prevent_runner_or_poweroff(self):
        trace = mock.Mock()
        trace.record.side_effect = OSError('synthetic disk full')
        child = mock.Mock(pid=123); child.poll.return_value = 143
        with mock.patch.object(native, 'Lifecycle', return_value=trace), mock.patch.object(native.signal,'signal'), \
             mock.patch('pathlib.Path.read_text', return_value=json.dumps(dict(expires=time.time()+10,cpus=2,jit='synthetic'))), \
             mock.patch.object(native.subprocess,'Popen',return_value=child) as start, \
             mock.patch.object(native.subprocess,'run') as poweroff:
            native.main()
        start.assert_called_once(); poweroff.assert_called_once()


if __name__ == '__main__': unittest.main()
