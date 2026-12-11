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
            config = dict(expires=time.time()+(1.6 if result in ('expiry','retry-expiry') else 15), cpus=2, jit='synthetic-private-jit')
            if delivery != 'disabled': config['hookGrant'] = {'sessionToken': 'synthetic-private-grant'}
            ready, receipt = root/'ready', root/'receipt'
            real_popen = subprocess.Popen
            children, timers, commands, poweroffs = [], [], [], []
            listeners = []
            marker = root/'update.finished'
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
                listeners.append(command)
                if result.startswith('restart-') or result.startswith('retry-'):
                    status = int(result.split('-')[1]) if result.startswith('restart-') else 2
                    if status in (3,4): marker.touch()
                    code = 'raise SystemExit(%d)' % (status if len(listeners) == 1 else 0)
                else:
                    code = 'import time;time.sleep(0.3)' if result == 'clean' else 'raise SystemExit(143)' if result == 'early' else 'import os,signal;os.kill(os.getpid(),signal.SIGTERM)' if result == 'external' else 'import time;time.sleep(10)'
                process = real_popen([sys.executable, '-c', code], start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                children.append(process)
                if result in ('signal','retry-signal'):
                    timer = threading.Timer(0.2, lambda: os.kill(os.getpid(), signal.SIGTERM))
                    timers.append(timer); timer.start()
                return process
            started = time.monotonic()
            try:
                with mock.patch.object(native, 'Lifecycle', return_value=trace), mock.patch.object(ack_delivery, 'Outbox', return_value=outbox), \
                     mock.patch.object(native, 'UPDATE_MARKER', marker), \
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
            all_records = [json.loads(line) for line in (root/'lifecycle.jsonl').read_text().splitlines()]
            self.assertTrue(all(lifecycle.validate(record) for record in all_records))
            records = [record for record in all_records if record['version'] == 1]
            if hasattr(trace, 'worker_status'):
                exits = [record for record in all_records if record['version'] == 2]
                self.assertEqual(len(exits), 1)
                self.assertIsNone(exits[0]['kernelOom'], 'Unavailable kernel evidence became no OOM')
            self.assertTrue(all(lifecycle.validate(record) for record in records))
            self.assertNotIn('synthetic-private', json.dumps(records))
            final = next(record for record in records if record['event'] == 'poweroff')
            expected = 'listener_completed' if result.startswith('restart-') else 'supervisor_signal' if result == 'retry-signal' else ('lifetime_expiring' if delivery != 'disabled' else 'lifetime_expired') if result == 'retry-expiry' else dict(clean='listener_completed', early='unexpected_exit', signal='supervisor_signal', external='unexpected_exit', expiry='lifetime_expiring' if delivery != 'disabled' else 'lifetime_expired')[result]
            self.assertEqual(final['reason'], expected)
            self.assertEqual(final['sender'], 'unknown')
            self.assertEqual(final['signal'], 15 if result in ('signal','retry-signal') else None)
            if result.startswith('restart-'):
                self.assertEqual(len(listeners), 2)
                self.assertEqual(listeners[0], listeners[1], 'Recovery changed the accepted one-job grant or launch identity')
                exits = [record['exitCode'] for record in records if record['component']=='listener' and record['event']=='exited']
                self.assertEqual(exits, [int(result.split('-')[1]),0])
            elif result.startswith('retry-'):
                self.assertEqual(len(listeners), 1, 'Stop during recovery restarted the listener')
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
            else: self.assertLess(poweroffs[0]-started, 10 if result.startswith('restart-') else 4, 'Optional delivery delayed poweroff')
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
    def test_recovery_preserves_each_listener_result_with_and_without_export(self):
        for delivery in ('healthy','disabled'):
            for result in ('restart-2','restart-3','restart-4','retry-signal','retry-expiry'):
                with self.subTest(delivery=delivery,result=result): self.trial(result, delivery)

    def test_recovery_waits_match_wrapper_and_never_extend_expiry(self):
        class Clock:
            def __init__(self, action=None): self.at, self.action = 100., action
            def monotonic(self): return self.at
            def sleep(self, delta):
                self.at += delta
                if self.action: self.action(self.at)
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory)/'update.finished'
            for code in (2,3,4):
                stop = dict(reason=None)
                clock = Clock()
                with mock.patch.object(native,'time',clock), mock.patch.object(native,'UPDATE_MARKER',marker):
                    self.assertTrue(native.recover_listener(code,stop,200))
                self.assertAlmostEqual(clock.at,105 if code==2 else 131)
                clock = Clock()
                with mock.patch.object(native,'time',clock), mock.patch.object(native,'UPDATE_MARKER',marker):
                    self.assertFalse(native.recover_listener(code,stop,100.3))
                self.assertAlmostEqual(clock.at,100.3)
                clock = Clock(lambda at: stop.update(reason='supervisor_signal') if at>=100.2 else None)
                with mock.patch.object(native,'time',clock), mock.patch.object(native,'UPDATE_MARKER',marker):
                    self.assertFalse(native.recover_listener(code,stop,200))
                self.assertLess(clock.at,100.4)
            for code in (3,4):
                stop = dict(reason=None)
                clock = Clock(lambda at: marker.touch() if at>=101 else None)
                with mock.patch.object(native,'time',clock), mock.patch.object(native,'UPDATE_MARKER',marker):
                    self.assertTrue(native.recover_listener(code,stop,200))
                self.assertLess(clock.at,101.2)
                self.assertFalse(marker.exists(), 'Update completion marker was not consumed')

    def test_repeated_recovery_keeps_terminal_diagnostics_within_existing_bound(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory); root.chmod(0o700)
            trace = lifecycle.Lifecycle(root)
            starts = []
            def child(*args,**kwargs):
                starts.append(args)
                process = mock.Mock(pid=123)
                process.poll.return_value = 2 if len(starts)<=40 else 0
                return process
            config = dict(expires=time.time()+20,cpus=2,jit='synthetic')
            with mock.patch.object(native,'Lifecycle',return_value=trace), mock.patch.object(native.signal,'signal'), \
                 mock.patch('pathlib.Path.read_text',return_value=json.dumps(config)), \
                 mock.patch.object(native.subprocess,'Popen',side_effect=child), \
                 mock.patch.object(native,'recover_listener',return_value=True), mock.patch.object(native.subprocess,'run') as poweroff:
                native.main()
            all_records = [json.loads(line) for line in (root/'lifecycle.jsonl').read_text().splitlines()]
            self.assertTrue(all(lifecycle.validate(record) for record in all_records))
            records = [record for record in all_records if record['version'] == 1]
            if hasattr(trace, 'worker_status'):
                exits = [record for record in all_records if record['version'] == 2]
                self.assertEqual(len(exits), 1)
                self.assertIsNone(exits[0]['kernelOom'], 'Unavailable kernel evidence became no OOM')
            self.assertEqual(len(starts),41)
            self.assertLessEqual(len(records),64)
            self.assertTrue(all(lifecycle.validate(record) for record in records))
            self.assertEqual(records[-2]['exitCode'],0)
            self.assertEqual(records[-1]['event'],'poweroff')
            self.assertEqual(records[-1]['reason'],'listener_completed')
            poweroff.assert_called_once()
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
