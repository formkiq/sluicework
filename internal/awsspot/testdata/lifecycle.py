"""Portable fixed-schema, fault-isolation and supervisor event regressions."""
import importlib.util
import json
import os
from pathlib import Path
import signal
import sys
import tempfile
import unittest
from unittest import mock
from types import SimpleNamespace

assets=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(assets/'containers'))
sys.path.insert(0,str(assets/'docker'))
# This fixture has the same basename as the runtime module; load explicitly.
spec=importlib.util.spec_from_file_location('lifecycle',assets/'docker/lifecycle.py')
lifecycle=importlib.util.module_from_spec(spec);sys.modules['lifecycle']=lifecycle;spec.loader.exec_module(lifecycle)
import ack_delivery
import supervise

class Records(unittest.TestCase):
    def test_allowlist_bounded_local_and_acknowledged_retention(self):
        with tempfile.TemporaryDirectory() as temp:
            root=Path(temp);root.chmod(0o700)
            out=ack_delivery.Outbox(root/'outbox')
            trace=lifecycle.Lifecycle(root,sink=out.put_lifecycle)
            trace.record('launcher','signal',sig=15,sender='listener',reason='listener_signal')
            trace.record('launcher','exited',code=42)
            trace.record('supervisor','poweroff',reason='listener_completed')
            for _ in range(100):trace.record('listener','started')
            trace.close()
            records=[json.loads(v) for v in (root/'lifecycle.jsonl').read_text().splitlines()]
            self.assertEqual(len(records),64)
            self.assertTrue(all(lifecycle.validate(v) for v in records))
            for invalid in [dict(records[0],command='private'),dict(records[0],sender='private'),dict(records[0],signal=True),dict(records[0],component=[]),dict(records[0],exitCode=7)]:
                self.assertFalse(lifecycle.validate(invalid))
                out.put_lifecycle(invalid)
            sent=[]
            buffer=ack_delivery.Buffer('a'*64,lambda batch,_:sent.extend(batch) or {},100,clock=lambda:0,wall=lambda:1)
            for args in ack_delivery.snapshots(out.root):buffer.add(*args)
            for _ in range(4):buffer.pump(1)
            retained=[json.loads(event['message']) for event in sent]
            self.assertEqual(len(retained),64)
            self.assertTrue(all(v['kind']=='lifecycle' and v['allocationId']=='a'*64 for v in retained))
            self.assertTrue(any(v['record']['event']=='signal' and v['record']['signal']==15 for v in retained))
            self.assertTrue(any(v['record']['event']=='poweroff' for v in retained))
            self.assertTrue(all(v['accepted'] for v in buffer.entries.values()))
    def test_disk_and_sink_failure_never_prevent_other_destinations(self):
        with tempfile.TemporaryDirectory() as temp:
            root=Path(temp);root.chmod(0o700)
            journal=mock.Mock()
            trace=lifecycle.Lifecycle(root,journal=journal,sink=mock.Mock(side_effect=OSError('full')))
            for operation in ('open','write','close'):
                with mock.patch.object(lifecycle.os,operation,side_effect=OSError('full')):
                    trace.record('supervisor','poweroff',reason='unexpected_exit')
            self.assertEqual(journal.call_count,3)
            trace.close()
    def test_private_socket_rejects_unprivileged_and_malformed_datagrams(self):
        import socket,struct
        trace=lifecycle.Lifecycle.__new__(lifecycle.Lifecycle)
        trace.worker_exit=False;trace.record=mock.Mock();trace.socket=mock.Mock()
        cred=lambda uid:[(socket.SOL_SOCKET,2,struct.pack('3i',10,uid,uid))]
        # Constants are Linux-specific; the wire-policy test is portable.
        with mock.patch.object(socket,'SCM_CREDENTIALS',2,create=True):
            trace.socket.recvmsg.side_effect=[(b'launcher exited 7 0 0',cred(1000),0,None),(b'launcher exited 7 0 0 extra',cred(0),0,None),(b'launcher exited 7 15 0',cred(0),0,None),(b'launcher exited 7 0 0',cred(0),0,None),BlockingIOError()]
            trace.drain()
        trace.record.assert_called_once_with('launcher','exited','none',7,None,'unknown')
        self.assertTrue(trace.worker_exit)

class Supervisor(unittest.TestCase):
    def test_exit_between_drain_and_poll_is_classified_after_redrain(self):
        for hooks in (False,True):
            with self.subTest(hooks=hooks), tempfile.TemporaryDirectory() as temp:
                root=Path(temp);root.chmod(0o700)
                records=[];pending=[];clock=[0.0]
                trace=lifecycle.Lifecycle(root,sink=records.append);trace.start=0
                def drain():
                    if pending:
                        pending.clear();trace.worker_exit=True
                        trace.record('launcher','exited',code=0)
                trace.drain=drain
                listener=mock.Mock(pid=123)
                def poll():pending.append(True);return 0
                listener.poll.side_effect=poll
                with mock.patch.object(supervise,'Lifecycle',return_value=trace),mock.patch.object(supervise.signal,'signal'), \
                     mock.patch.object(supervise.pwd,'getpwnam',return_value=SimpleNamespace(pw_uid=os.getuid())), \
                     mock.patch('pathlib.Path.read_text',return_value=json.dumps(dict(expires=100))), \
                     mock.patch.object(supervise.subprocess,'Popen',return_value=listener),mock.patch.object(supervise.subprocess,'run') as poweroff, \
                     mock.patch.object(supervise.time,'time',return_value=0),mock.patch.object(supervise.time,'monotonic',side_effect=lambda:clock[0]), \
                     mock.patch.object(supervise.time,'sleep',side_effect=lambda seconds:clock.__setitem__(0,clock[0]+seconds)),mock.patch.object(supervise,'collect',return_value=[]):
                    supervise.main(hooks=hooks)
                poweroff.assert_called_once()
                self.assertTrue(any(v['component']=='listener' and v['event']=='exited' and v['reason']=='listener_completed' for v in records))
                self.assertTrue(any(v['event']=='poweroff' and v['reason']=='listener_completed' for v in records))
    def run_case(self, mode, hooks):
        with tempfile.TemporaryDirectory() as temp:
            root=Path(temp);root.chmod(0o700)
            records=[]
            trace=lifecycle.Lifecycle(root,sink=records.append)
            trace.worker_exit=mode=='completed'
            trace.start=0
            handlers={};ticks=[0.0];polls=[0]
            child=mock.Mock(pid=123)
            def poll():
                polls[0]+=1;ticks[0]+=0.2
                if mode=='cancel' and polls[0]==1:handlers[signal.SIGTERM](signal.SIGTERM,None)
                if mode in ('cancel','expiry'):return None
                return 0 if mode=='completed' else -15
            child.poll.side_effect=poll
            child.wait.side_effect=supervise.subprocess.TimeoutExpired('synthetic',0.1)
            config=json.dumps(dict(expires=1 if mode=='expiry' else 100))
            with mock.patch.object(supervise,'Lifecycle',return_value=trace),mock.patch.object(supervise.signal,'signal',side_effect=lambda s,f:handlers.update({s:f})), \
                 mock.patch.object(supervise.pwd,'getpwnam',return_value=SimpleNamespace(pw_uid=os.getuid())),mock.patch('pathlib.Path.read_text',return_value=config), \
                 mock.patch.object(supervise.subprocess,'Popen',return_value=child),mock.patch.object(supervise.subprocess,'run') as poweroff, \
                 mock.patch.object(supervise.os,'killpg') as kill,mock.patch.object(supervise.time,'time',return_value=0),mock.patch.object(supervise.time,'monotonic',side_effect=lambda:ticks[0]), \
                 mock.patch.object(supervise.time,'sleep',side_effect=lambda seconds:ticks.__setitem__(0,ticks[0]+seconds)), \
                 mock.patch.object(supervise,'collect',side_effect=OSError('full diagnostic disk')):
                supervise.main(hooks=hooks)
            poweroff.assert_called_once()
            event=next(v for v in records if v['event']=='poweroff')
            expected={'completed':'listener_completed','listener_exit':'unexpected_exit','cancel':'supervisor_signal','expiry':'lifetime_expiring'}[mode]
            self.assertEqual(event['reason'],expected)
            self.assertEqual(event['signal'],15 if mode=='cancel' else None)
            if mode in ('cancel','expiry'):
                self.assertIn(mock.call(123,signal.SIGTERM),kill.call_args_list)
                self.assertIn(mock.call(123,signal.SIGKILL),kill.call_args_list)
            else:kill.assert_not_called()
            self.assertLess(ticks[0],7)
            if mode=='expiry':
                self.assertTrue(any(v['event']=='signal' and v['reason']=='lifetime_expiring' and v['elapsedMs']<1000 for v in records), 'Expiry cause was not exported before the hard deadline')
    def test_first_event_and_shutdown_despite_diagnostic_failure_on_both_profiles(self):
        for hooks in (False,True):
            for mode in ('completed','listener_exit','cancel','expiry'):
                with self.subTest(hooks=hooks,mode=mode):self.run_case(mode,hooks)

class LiveUploader(unittest.TestCase):
    def run_delivery(self,mode='healthy',budget=1):
        import subprocess,time
        with tempfile.TemporaryDirectory() as temp:
            root=Path(temp);root.chmod(0o700)
            out=ack_delivery.Outbox(root/'outbox')
            ready,receipt=root/'ready',root/'receipt'
            child=subprocess.Popen([sys.executable,'-B',str(assets/'testdata/live-uploader-child.py'),str(out.root),str(ready),str(receipt),mode],stdout=subprocess.DEVNULL,stderr=subprocess.PIPE)
            try:
                limit=time.monotonic()+5
                while not ready.exists() and child.poll() is None and time.monotonic()<limit:time.sleep(0.01)
                self.assertTrue(ready.exists(),'Uploader failed to install its handlers')
                calls=[0]
                record=dict(version=1,sequence=1,elapsedMs=1,component='launcher',event='parent_exit',reason='listener_exit',exitCode=None,signal=15,sender='listener')
                def emit(final=False):
                    if final:
                        calls[0]+=1
                        if calls[0]==2:out.put_lifecycle(record)  # Last collection, not an after-teardown reconstruction.
                start=time.monotonic()
                acknowledged=supervise.flush_diagnostics(emit,child,start+budget,seal=out.seal)
                teardown=time.monotonic()
                accepted=[json.loads(line) for line in receipt.read_text().splitlines()] if receipt.exists() else []
                parent=[v for v in accepted if v['envelope']['kind']=='lifecycle' and v['envelope']['record']['event']=='parent_exit']
                if mode=='healthy':
                    self.assertTrue(parent,'Running uploader never received CloudWatch acknowledgment for final parent_exit')
                    self.assertTrue(acknowledged)
                    self.assertEqual(child.returncode,0)
                    self.assertLess(parent[0]['at'],teardown)
                else:
                    self.assertFalse(acknowledged)
                    self.assertEqual(parent,[],'Rejected/unavailable delivery was treated as accepted')
                self.assertLess(teardown-start,budget+0.2,'Delivery extended the shutdown budget')
                self.assertTrue(out.sealed)
                before=set(out.keys);out.put_lifecycle(dict(record,sequence=2));self.assertEqual(set(out.keys),before)
            finally:
                if child.poll() is None:child.kill()
                _,errors=child.communicate(timeout=3)
                self.assertEqual(errors,b'','Uploader leaked raw diagnostics')
    def test_last_collection_is_acknowledged_by_running_uploader_before_teardown(self):
        self.run_delivery()
    def test_short_deadline_still_reserves_upload_time(self):
        self.run_delivery(budget=0.4)
    def test_partial_200_network_outage_and_expired_grant_never_claim_ack(self):
        for mode in ('partial','offline','expired'):
            with self.subTest(mode=mode):self.run_delivery(mode)

class WorkerEvidence(unittest.TestCase):
    def test_kernel_oom_loss_and_cancellation_are_distinct_and_acknowledged(self):
        for result,reason,before,after,category in [(1,None,0,0,'runner_lost'),(-9,None,0,1,'oom'),(-15,None,0,0,'signal'),(-9,'lifetime_expiring',0,0,'lifetime'),(0,None,0,0,'completed'),(-9,None,None,None,'unknown')]:
            with self.subTest(category=category), tempfile.TemporaryDirectory() as temp:
                root=Path(temp);root.chmod(0o700)
                out=ack_delivery.Outbox(root/'outbox');trace=lifecycle.Lifecycle(root,sink=out.put_lifecycle)
                with mock.patch.object(lifecycle,'oom_count',return_value=after):trace.worker_status(result,reason,before)
                records=[json.loads(line) for line in (root/'lifecycle.jsonl').read_text().splitlines()]
                self.assertEqual(records[0]['category'],category)
                self.assertTrue(lifecycle.validate(records[0]))
                sent=[];buffer=ack_delivery.Buffer('a'*64,lambda batch,_:sent.extend(batch) or {},100,clock=lambda:0,wall=lambda:1)
                for args in ack_delivery.snapshots(out.root):buffer.add(*args)
                buffer.pump(1)
                self.assertEqual(len(sent),1)
                self.assertTrue(all(entry['accepted'] for entry in buffer.entries.values()))
                self.assertEqual(json.loads(sent[0]['message'])['record'],records[0])
                for field,value in [('command','private'),('category',[]),('kernelOom','false'),('at',True)]:
                    self.assertFalse(lifecycle.validate(dict(records[0],**{field:value})))
                trace.close()

if __name__=='__main__':unittest.main()
