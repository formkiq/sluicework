"""Portable policies only: synthetic grants and mocked network, no host changes."""
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

assets = Path(__file__).resolve().parents[1]/'containers'
sys.path.insert(0, str(assets))
sys.path.insert(0, str(assets.parent/'docker'))
spec = importlib.util.spec_from_file_location('ack_delivery', assets/'ack_delivery.py')
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
record = dict(version=2, operation='start_attach', phase='run_container_step', state='finished', startedAt=1234567890000, elapsedMs=1234,
              reason='exit', exitCode=7, signal=None, receivedSignal=None,
              cleanup=dict(operation='cleanup', status='succeeded', reason='success', exitCode=0, signal=None))

def trace(v=record):
    return dict(version=2, replay=dict(status='not_attempted', attempts=0, expectedBytes=0, writtenBytes=0),
                recordId=m.hashlib.sha256(m.canonical(v)).hexdigest(), phase=v['phase'], state='finished', exitCode=v['exitCode'],
                journal='accepted',serial='disabled',journalAttempts=1,serialAttempts=0,expectedBytes=0,writtenBytes=0)

class Policies(unittest.TestCase):
    def test_seal_freezes_exact_snapshot_and_rejects_invalid_fences(self):
        with tempfile.TemporaryDirectory() as tmp:
            out=m.Outbox(Path(tmp)/'private')
            self.assertFalse(out.seal())  # Empty staging cannot claim delivery.
            out=m.Outbox(Path(tmp)/'second')
            out.put(record,trace())
            self.assertTrue(out.seal())
            expected={kind+':'+m.hashlib.sha256(m.canonical(value)).hexdigest() for _,kind,value in m.snapshots(out.root)}
            self.assertEqual(m.sealed_keys(out.root),expected)
            out.put(dict(record,exitCode=9))
            self.assertEqual(len(m.snapshots(out.root)),2)
            fence=out.root/'sealed.json'
            for bad in ['{"version":1,"version":1,"keys":[]}',json.dumps(dict(version=True,keys=list(expected))),
                        json.dumps(dict(version=1,keys=list(expected)*2)),json.dumps(dict(version=1,keys=['synthetic-secret']))]:
                fence.write_text(bad)
                self.assertIsNone(m.sealed_keys(out.root))
            fence.unlink();fence.symlink_to(out.root/'missing')
            self.assertIsNone(m.sealed_keys(out.root))
    def test_failed_seal_never_reports_a_flush_checkpoint(self):
        with tempfile.TemporaryDirectory() as tmp:
            out=m.Outbox(Path(tmp)/'private');out.put(record)
            with mock.patch.object(m.os,'open',side_effect=OSError('full disk')):
                self.assertFalse(out.seal())
            self.assertIsNone(m.sealed_keys(out.root))
            self.assertTrue(out.sealed)
    def buffer(self, send=lambda *_: {}, expires=100, wall=lambda:1, clock=lambda:0):
        return m.Buffer('a'*64, send, expires, clock=clock, wall=wall)
    def test_only_validated_complete_records_and_reports_leave_outbox(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)/'private'
            out = m.Outbox(root)
            out.put(dict(record, secret='synthetic-secret'))
            out.put(record, trace())
            values = m.snapshots(root)
            self.assertEqual(len(values),2)
            self.assertEqual({kind for _,kind,_ in values},{'hook','delivery'})
            report = root/('delivery-'+trace()['recordId']+'.json')
            report.write_text(json.dumps(dict(trace(), private='synthetic-secret')))
            self.assertEqual(len(m.snapshots(root)),1)
            hook = next(root.glob('hook-*.json'))
            hook.unlink(); hook.symlink_to(report)
            self.assertEqual(m.snapshots(root),[])
    def test_disk_failure_is_best_effort(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = m.Outbox(Path(tmp)/'private')
            with mock.patch.object(m.os,'open',side_effect=OSError('full disk')):
                out.put(record,trace())
            self.assertEqual(m.snapshots(out.root),[])
    def test_200_partial_rejection_is_not_acknowledged(self):
        self.assertEqual(m.accepted_indices({},3),{0,1,2})
        self.assertEqual(m.accepted_indices({'rejectedLogEventsInfo':{'tooOldLogEventEndIndex':0,'tooNewLogEventStartIndex':2}},3),{1})
        for value in [None, {'rejectedLogEventsInfo':None}, {'rejectedLogEventsInfo':{'tooOldLogEventEndIndex':True}},
                      {'rejectedLogEventsInfo':{'tooNewLogEventStartIndex':3}}, {'rejectedLogEventsInfo':{'secret':0}}]:
            self.assertEqual(m.accepted_indices(value,3),set())
    def test_ack_dedup_retries_only_unaccepted_events(self):
        calls=[]; now=[0]
        def send(events, timeout):
            calls.append(events)
            return {'rejectedLogEventsInfo':{'tooNewLogEventStartIndex':1}} if len(calls)==1 else {}
        b=self.buffer(send,clock=lambda:now[0])
        b.add('failure','hook',record)
        b.add('cleanup','hook',dict(record,phase='cleanup_job',exitCode=0,reason='success'))
        b.pump(1)
        self.assertEqual(sum(v['accepted'] for v in b.entries.values()),1)
        now[0]=2; b.pump(3)
        self.assertEqual([len(v) for v in calls],[2,1])
        b.add('failure','hook',record); b.pump(3)
        self.assertEqual(len(calls),2)
        for batch in calls:
            for event in batch:
                value=json.loads(event['message'])
                self.assertEqual(value['allocationId'],'a'*64)
                self.assertEqual(value['recordId'],m.hashlib.sha256(m.canonical(value['record'])).hexdigest())
    def test_expired_grants_network_failure_and_bounded_retries(self):
        send=mock.Mock(side_effect=TimeoutError('synthetic-secret'))
        expired=self.buffer(send,expires=0)
        expired.add('failure','hook',record); expired.pump(1); send.assert_not_called()
        now=[0]; b=self.buffer(send,clock=lambda:now[0]); b.add('failure','hook',record)
        for i in range(10): now[0]=i*3; b.pump(now[0]+1)
        self.assertEqual(send.call_count,3)
        self.assertFalse(next(iter(b.entries.values()))['accepted'])
    def test_final_failure_and_cleanup_have_reserved_space_and_priority(self):
        with tempfile.TemporaryDirectory() as tmp:
            out=m.Outbox(Path(tmp)/'private')
            # Mirror the collector's maximum ordinary records and progress quota.
            for i in range(96): out.put(dict(record,startedAt=i,exitCode=0,reason='success',state='started' if i<32 else 'finished'))
            out.put(record,trace())
            cleanup=dict(record,phase='cleanup_job',reason='success',exitCode=0)
            out.put(cleanup,trace(cleanup))
            calls=[]; b=self.buffer(lambda events,_: calls.extend(events) or {})
            for args in m.snapshots(out.root): b.add(*args)
            b.pump(1)
            hooks=[json.loads(x['message'])['record'] for x in calls if json.loads(x['message'])['kind']=='hook']
            self.assertEqual(hooks[0]['phase'],'cleanup_job')
            self.assertTrue(any(v['exitCode']==7 for v in hooks))
            self.assertLessEqual(sum(len(v['message'].encode()) for v in b.entries.values()),256*1024)
    def test_signer_uses_only_exact_regional_logs_endpoint(self):
        grant=dict(region='us-east-1',accessKey='synthetic-access',secretKey='synthetic-secret',sessionToken='synthetic-session',logGroup='/example/private',stream='one')
        conn=mock.Mock(); conn.getresponse.return_value.status=200; conn.getresponse.return_value.read.return_value=b'{}'
        with mock.patch.object(m.http.client,'HTTPSConnection',return_value=conn) as factory:
            self.assertEqual(m.CloudWatch(grant)([{'message':'allowed','timestamp':1}],0.5),{})
        factory.assert_called_once_with('logs.us-east-1.amazonaws.com',timeout=0.5)
        args,kwargs=conn.request.call_args
        self.assertEqual(args,('POST','/'))
        self.assertIn('/us-east-1/logs/aws4_request',kwargs['headers']['authorization'])
        self.assertEqual(kwargs['headers']['x-amz-security-token'],'synthetic-session')
        self.assertNotIn('synthetic-secret',kwargs['body'].decode())
        conn.close.assert_called_once()
    def test_final_flush_and_cancellation_do_not_wait_for_hung_uploader(self):
        import supervise, subprocess, signal, time
        from types import SimpleNamespace
        from collect import Delivery
        for cancellation in (False, True):
            handlers={}; triggered=[False]
            uploader, listener=mock.Mock(),mock.Mock()
            uploader.wait.side_effect=subprocess.TimeoutExpired('uploader',1)
            def poll():
                if cancellation and not triggered[0]:
                    triggered[0]=True
                    handlers[signal.SIGTERM](signal.SIGTERM,None)
                return 0
            listener.poll.side_effect=poll
            sink=mock.Mock(); outbox=SimpleNamespace(put=sink,put_lifecycle=mock.Mock(),seal=lambda:True)
            delivery=Delivery(journal=lambda _:True)
            config=json.dumps(dict(expires=int(time.time())+60,hookGrant={'synthetic':True}))
            with mock.patch('pathlib.Path.read_text',return_value=config), mock.patch.object(supervise.pwd,'getpwnam',return_value=SimpleNamespace(pw_uid=os.getuid())), \
                 mock.patch.object(supervise,'Lifecycle'), mock.patch.object(supervise,'Delivery',return_value=delivery), mock.patch.object(supervise,'collect',return_value=[record]), \
                 mock.patch('ack_delivery.Outbox',return_value=outbox), mock.patch.object(supervise.subprocess,'Popen',side_effect=[uploader,listener]) as spawn, \
                 mock.patch.object(supervise.subprocess,'run') as poweroff, mock.patch.object(supervise.signal,'signal',side_effect=lambda sig,fn:handlers.update({sig:fn})), mock.patch.object(supervise.os,'killpg'):
                supervise.main(hooks=True)
                self.assertTrue(poweroff.called)
                self.assertLessEqual(uploader.wait.call_args.kwargs['timeout'],1)
                uploader.kill.assert_called_once()
                self.assertTrue(any(call.args[0]['exitCode']==7 for call in sink.call_args_list))
                for call in spawn.call_args_list:
                    self.assertTrue(call.kwargs['close_fds'])
                    self.assertNotIn('hookGrant',str(call.args))
    def test_complete_failure_and_cleanup_records_survive_ack_pipeline(self):
        from collect import Delivery
        with tempfile.TemporaryDirectory() as tmp:
            out=m.Outbox(Path(tmp)/'private')
            delivery=Delivery(journal=lambda _:True,sink=out.put)
            cleanup=dict(record,phase='cleanup_job',exitCode=0,reason='success')
            delivery.pump([record,cleanup],final=True)
            events=[]; buffer=self.buffer(lambda batch,_: events.extend(batch) or {})
            for args in m.snapshots(out.root):buffer.add(*args)
            buffer.pump(1)
            values=[json.loads(v['message']) for v in events]
            hooks=[v['record'] for v in values if v['kind']=='hook']
            self.assertTrue(any(v['phase']=='run_container_step' and v['state']=='finished' and v['reason']=='exit' and v['exitCode']==7 for v in hooks))
            self.assertTrue(any(v['phase']=='cleanup_job' and v['state']=='finished' for v in hooks))
            self.assertTrue(all(v['version']==2 for v in hooks))
            self.assertTrue(any(v['kind']=='delivery' for v in values))
            self.assertTrue(all(v['accepted'] for v in buffer.entries.values()))
    def test_fixed_report_rejects_fabricated_sole_replay_acceptance(self):
        v=trace(); v.update(serial='accepted',serialAttempts=0,expectedBytes=10,writtenBytes=10,replay=dict(status='unavailable',attempts=1,expectedBytes=10,writtenBytes=0))
        self.assertFalse(m.report_valid(v))
        v.update(serial='unavailable',writtenBytes=0)
        self.assertTrue(m.report_valid(v))

if __name__=='__main__': unittest.main()
