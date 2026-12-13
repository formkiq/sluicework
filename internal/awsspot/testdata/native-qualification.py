"""Local fixtures only: no credentials, provider calls, host poweroff or fault."""
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock
from types import SimpleNamespace

payload = json.load(sys.stdin)
directory = tempfile.TemporaryDirectory()
root = Path(directory.name)
for name, value in payload['bundle']['assets'].items(): (root/name).write_text(value)
sys.path.insert(0, str(root))
spec = importlib.util.spec_from_file_location('qualification', Path(__file__).resolve().parents[1]/('native-qualification-v'+str(payload['qualificationVersion'])+'.py'))
q = importlib.util.module_from_spec(spec)
spec.loader.exec_module(q)
config = payload['config']
grant = config['hookGrant']


class Qualification(unittest.TestCase):
    def test_generated_bootstrap_rejects_different_or_accessible_qualification_asset(self):
        source=payload['qualificationVerification'].split("python3 - <<'PY'\n",1)[1].rsplit('\nPY\n',1)[0]
        asset=Path(q.__file__).read_bytes()
        for kind in ('valid','hash','owner','writable','symlink','directory','hardlink'):
            class File:
                def __init__(self,*_): self.parent=self
                def lstat(self):
                    directory=getattr(self,'seen',False)
                    self.seen=True
                    mode=(stat.S_IFDIR|0o700) if not directory else (stat.S_IFREG|0o500)
                    if kind=='directory' and not directory: mode=stat.S_IFREG|0o700
                    if kind=='symlink' and directory: mode=stat.S_IFLNK|0o500
                    if kind=='writable' and directory: mode|=0o020
                    return SimpleNamespace(st_mode=mode,st_uid=1 if kind=='owner' else 0,st_nlink=2 if kind=='hardlink' else 1)
                def read_bytes(self): return asset+(b'tampered' if kind=='hash' else b'')
            with mock.patch('pathlib.Path',File):
                if kind=='valid': exec(compile(source,'<qualification verification>','exec'),{})
                else:
                    with self.assertRaises(SystemExit): exec(compile(source,'<qualification verification>','exec'),{})

    def test_exact_go_allocation_identity_and_mutations(self):
        self.assertTrue(q.bound(config, grant))
        for field in ('parentRunId', 'mode', 'until', 'afterReadySeconds', 'sourceSha', 'workflowSha', 'requestId'):
            changed = copy.deepcopy(config)
            changed['job']['nativeQualification'][field] = 42 if field in ('parentRunId','afterReadySeconds') else 'different'
            self.assertFalse(q.bound(changed, grant), field)
        changed = copy.deepcopy(config)
        changed['job']['nativeQualification']['command'] = 'forbidden'
        self.assertFalse(q.bound(changed, grant))

    def test_marker_requires_exact_identity_and_regular_nonlinked_file(self):
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp).resolve()/'ready'
            value = {key:config['job'][key] for key in ('requestId','sourceSha','workflowSha')}
            marker.write_text(json.dumps(value))
            with mock.patch.object(q, 'MARKER', marker):
                self.assertTrue(q.ready(config['job'], os.getuid()))
                self.assertFalse(q.ready(config['job'], os.getuid()+1))
                marker.write_text(json.dumps(dict(value, sourceSha='wrong')))
                self.assertFalse(q.ready(config['job'], os.getuid()))
                marker.write_text('{"requestId":"duplicate","requestId":"duplicate"}')
                self.assertFalse(q.ready(config['job'], os.getuid()))
                marker.unlink(); target=Path(temp)/'target'; target.write_text(json.dumps(value)); marker.symlink_to(target)
                self.assertFalse(q.ready(config['job'], os.getuid()))
                marker.unlink(); os.link(target,marker)
                self.assertFalse(q.ready(config['job'], os.getuid()))

    def test_pidfd_only_targets_one_direct_listener_and_rechecks_parent(self):
        def proc(pid): return (0,1,'parent-start','python') if pid==100 else (999,100,'child-start',q.LISTENER)
        for case in ('valid','parent-gone','parent-reused','wrong-child','two-children','deadline'):
            entries=[type('Entry',(),{'name':str(i)})() for i in ([101,102] if case=='two-children' else [101])]
            def process(pid):
                result=proc(pid)
                if case=='parent-reused' and pid==100: return (0,1,'new-start','python')
                if case=='wrong-child' and pid==101: return (999,99,'child-start',q.LISTENER)
                return result
            stream=mock.MagicMock(); stream.__enter__.return_value=iter(entries)
            with mock.patch.object(q.os,'scandir',return_value=stream), mock.patch.object(q,'process',side_effect=process), mock.patch.object(q.os,'getppid',return_value=1 if case=='parent-gone' else 100), mock.patch.object(q.os,'pidfd_open',return_value=900,create=True), mock.patch.object(q.signal,'pidfd_send_signal',create=True) as send, mock.patch.object(q.os,'close'):
                self.assertEqual(q.stop_listener(100,'parent-start',999,lambda:case!='deadline'),case=='valid')
                if case=='valid': send.assert_called_once_with(900,signal.SIGKILL)
                else: send.assert_not_called()

    @unittest.skipUnless(sys.platform=='linux' and hasattr(os,'pidfd_open') and hasattr(signal,'pidfd_send_signal'),'Linux pidfd required')
    def test_real_pidfd_stops_only_disposable_direct_child(self):
        child=subprocess.Popen(['/bin/sleep','30'])
        real=q.process
        parent=os.getpid()
        start=real(parent)[2]
        def process(pid):
            v=real(pid)
            return (0,v[1],v[2],v[3]) if pid==parent else v
        try:
            exe=os.readlink('/proc/'+str(child.pid)+'/exe')
            with mock.patch.object(q,'LISTENER',exe), mock.patch.object(q,'process',side_effect=process), mock.patch.object(q.os,'getppid',return_value=parent):
                self.assertTrue(q.stop_listener(parent,start,os.getuid()))
            self.assertEqual(child.wait(timeout=2),-signal.SIGKILL)
        finally:
            if child.poll() is None: child.kill(); child.wait()

    def test_real_http_result_is_required_for_denial_not_simulation_or_partial_200(self):
        for status, body, expected in (
            (403, {'__type':'AccessDeniedException'}, 'delivery_denied'),
            (403, {'__type':'ExpiredTokenException'}, 'delivery_expired'),
            (403, {'message':'explicitDeny'}, 'delivery_unavailable'),
            (200, {}, 'delivery_accepted'),
            (200, {'rejectedLogEventsInfo':{'tooNewLogEventStartIndex':0}}, 'delivery_unavailable'),
            (502, {'message':'private-provider-message'}, 'delivery_unavailable')):
            class Response:
                def __init__(self): self.status=status; self.headers=q.http.client.HTTPMessage(); self.length=None
                def read(self,n): return json.dumps(body).encode()
            class Connection:
                def __init__(self,*args,**kwargs): pass
                def request(self,*args,**kwargs): pass
                def getresponse(self): return Response()
                def close(self): pass
            with mock.patch.object(q.http.client,'HTTPSConnection',Connection):
                result=q.probe(q.CloudWatch(grant), dict(timestamp=1,message='synthetic'))
            if payload['qualificationVersion']==1:
                self.assertEqual(result,(expected,status if status in (200,403) else 0))
            else:
                self.assertEqual(result[:2],(expected,status))
            self.assertNotIn('private-provider',str(result))
        def broken(*_): raise TimeoutError('private-do-not-export')
        self.assertEqual(q.probe(broken,{}),('delivery_unavailable',0) if payload['qualificationVersion']==1 else ('delivery_unavailable',0,'timeout','none'))

    def test_private_status_quota_and_disk_failure_never_fabricate_ack(self):
        with tempfile.TemporaryDirectory() as temp:
            root=Path(temp)
            status=root/'native-qualification.jsonl'
            status.write_bytes(b'x'*8192); status.chmod(0o600)
            real=os.fstat
            def root_stat(fd):
                value=real(fd)
                return SimpleNamespace(st_uid=0,st_mode=value.st_mode,st_nlink=value.st_nlink,st_size=value.st_size)
            with mock.patch.object(q,'ROOT',root), mock.patch.object(q.os,'fstat',side_effect=root_stat):
                self.assertTrue(q.emit(grant,lambda *_: {},'delivery_denied',403,*(() if payload['qualificationVersion']==1 else (None,'access_denied','AccessDeniedException'))))
                self.assertEqual(status.stat().st_size,8192,'Private status exceeded its quota')
                self.assertFalse(q.emit(grant,lambda *_: None,'delivery_denied',403,*(() if payload['qualificationVersion']==1 else (None,'access_denied','AccessDeniedException'))))
            with mock.patch.object(q.os,'open',side_effect=OSError('synthetic disk full')):
                self.assertTrue(q.emit(grant,lambda *_: {},'ready'))
                self.assertFalse(q.emit(grant,lambda *_: None,'ready'))

    @unittest.skipUnless(payload['qualificationVersion']==2, 'v2 diagnostics only')
    def test_real_https_constructor_reaches_request_and_classifies_denial(self):
        connection = q.http.client.HTTPSConnection
        for status in (400, 403):
            body = b'{"__type":"AccessDeniedException"}'
            wire = b'HTTP/1.1 %d Synthetic\r\nContent-Length: %d\r\n\r\n' % (status, len(body)) + body
            response = q.http.client.HTTPResponse(SimpleNamespace(makefile=lambda *_: io.BytesIO(wire)), method='POST')
            response.begin()
            with mock.patch.object(connection, 'request') as request, mock.patch.object(connection, 'getresponse', return_value=response) as receive:
                result = q.probe(q.CloudWatch(grant), dict(timestamp=1, message='synthetic'))
                request.assert_called_once()
                receive.assert_called_once()
                self.assertIs(q.http.client.HTTPSConnection, connection)
                self.assertIs(connection.getresponse, receive)
                self.assertEqual(result, ('delivery_denied', status, 'access_denied', 'AccessDeniedException'))

    @unittest.skipUnless(payload['qualificationVersion']==2,'v2 diagnostics only')
    def test_probe_requires_complete_http_framing(self):
        denied=b'{"__type":"AccessDeniedException"}'
        expired=b'{"code":"ExpiredTokenException"}'
        partial=b'{"rejectedLogEventsInfo":{"tooNewLogEventStartIndex":0}}'
        chunked=b'Transfer-Encoding: chunked'
        def chunks(body):
            return b'%x\r\n'%len(body)+body+b'\r\n0\r\n\r\n'
        def length(body):
            return b'Content-Length: %d'%len(body)
        cases=[
            (403,b'Content-Length: 120',denied,'incomplete_response'),
            (400,b'Content-Length: 120',denied,'incomplete_response'),
            (200,b'Content-Length: 120',b'{}','incomplete_response'),
            (403,length(denied),b'','incomplete_response'),
            (403,length(expired),expired[:-1],'incomplete_response'),
            (403,chunked,chunks(denied).replace(b'\r\n0',b'XX0'),'incomplete_response'),
            (400,chunked,chunks(denied).replace(b'\r\n0',b'\n\r0'),'incomplete_response'),
            (200,chunked,b'2\r\n{}XX0\r\n\r\n','incomplete_response'),
            (200,chunked,b'1\r\n{1\r\n}\r\n0\r\n\r\n','incomplete_response'),
            (200,chunked,b'1\r\n{XX1\r\n}\r\n0\r\n\r\n','incomplete_response'),
            (200,chunked,b'1\r\n{\r\n1\r\n}XX0\r\n\r\n','incomplete_response'),
            (200,chunked,b'2\r\n{}\r','incomplete_response'),
            (200,chunked,b'2\r\n{}','incomplete_response'),
            (200,chunked,b'1;synthetic=1\r\n{\r\n1\r\n}\r\n0\r\nX-Test: private-marker\r\n\r\n','accepted'),
            (403,chunked,chunks(denied)[:-5],'incomplete_response'),
            (400,chunked,chunks(denied)[:-2],'incomplete_response'),
            (200,chunked,b'5\r\n{}','incomplete_response'),
            (200,chunked,b'2\r\n{}\r\n0\r\nX-Test: private-marker\r\n','incomplete_response'),
            (403,chunked+b'\r\nContent-Length: 120',chunks(denied),'incomplete_response'),
            (403,length(denied)+b'\r\nContent-Length: 120',denied,'incomplete_response'),
            (200,b'Content-Length: invalid',b'{}','incomplete_response'),
            (403,chunked,chunks(denied),'access_denied'),
            (200,chunked,chunks(b'{}'),'accepted'),
            (200,b'Connection: close',b'{}','accepted'),
            (400,b'Connection: close',denied,'access_denied'),
            (403,length(denied),denied,'access_denied'),
            (400,length(expired),expired,'expired_credentials'),
            (200,length(partial),partial,'partial_rejection'),
            (200,length(b'{}'),b'{}','accepted'),
            (200,b'Content-Length: 8192',b'{}'+b' '*8190,'accepted'),
            (200,b'Content-Length: 8193',b'{}'+b' '*8191,'malformed_response'),
        ]
        for status,headers,body,reason in cases:
            with self.subTest(status=status,reason=reason,size=len(body)):
                wire=(b'HTTP/1.1 %d Synthetic\r\n'%status+headers+
                      b'\r\nX-Test: private-marker\r\n\r\n'+body)
                response=q.http.client.HTTPResponse(SimpleNamespace(makefile=lambda *_:io.BytesIO(wire)),method='POST')
                response.begin()
                class Connection:
                    def __init__(self,*args,**kwargs): pass
                    def request(self,*args,**kwargs): pass
                    def getresponse(self): return response
                    def close(self): response.close()
                with mock.patch.object(q.http.client,'HTTPSConnection',Connection):
                    result=q.probe(q.CloudWatch(grant),dict(timestamp=1,message='synthetic'))
                expected={'accepted':'delivery_accepted','access_denied':'delivery_denied',
                          'expired_credentials':'delivery_expired'}.get(reason,'delivery_unavailable')
                self.assertEqual(result[:3],(expected,status,reason))
                if reason=='incomplete_response': self.assertEqual(result[3],'none')
                record=q.record(grant,*result)
                self.assertNotIn('private-marker',json.dumps(record))
                self.assertEqual(set(record),{'version','allocationId','at','status','httpStatus','probeReason','serviceCode'})

    @unittest.skipUnless(payload['qualificationVersion']==2,'v2 diagnostics only')
    def test_probe_classifies_responses_without_exporting_arbitrary_data(self):
        cases = [
            (400,b'{"__type":"AccessDeniedException","message":"do-not-export"}',None,('delivery_denied',400,'access_denied','AccessDeniedException')),
            (403,b'{"__type":"com.amazonaws.logs#AccessDeniedException"}',None,('delivery_denied',403,'access_denied','AccessDeniedException')),
            (400,b'{"code":"ExpiredTokenException"}',None,('delivery_expired',400,'expired_credentials','ExpiredTokenException')),
            (400,b'{"__type":"UnrecognizedClientException"}',None,('delivery_unavailable',400,'service_error','UnrecognizedClientException')),
            (400,b'{"__type":"InvalidParameterException"}',None,('delivery_unavailable',400,'service_error','InvalidParameterException')),
            (503,b'{"__type":"ServiceUnavailableException"}',None,('delivery_unavailable',503,'service_error','ServiceUnavailableException')),
            (429,b'{"__type":"ThrottlingException"}',None,('delivery_unavailable',429,'service_error','ThrottlingException')),
            (400,b'{"__type":"PrivateUnknownCode","message":"do-not-export"}',None,('delivery_unavailable',400,'unexpected_http_status','unknown')),
            (418,b'{}',None,('delivery_unavailable',418,'unexpected_http_status','none')),
            (400,b'not-json',None,('delivery_unavailable',400,'malformed_response','none')),
            (200,b'[]',None,('delivery_unavailable',200,'malformed_response','none')),
            (403,b'{"__type":"AccessDeniedException","__type":"AccessDeniedException"}',None,('delivery_unavailable',403,'malformed_response','none')),
            (403,b'{"__type":"AccessDeniedException","code":"ExpiredTokenException"}',None,('delivery_unavailable',403,'malformed_response','none')),
            (403,b'{"__type":"bad namespace#AccessDeniedException"}',None,('delivery_unavailable',403,'malformed_response','none')),
            (403,b'x'*8193,None,('delivery_unavailable',403,'malformed_response','none')),
            (403,b'{}',EOFError('do-not-export'),('delivery_unavailable',403,'incomplete_response','none')),
            (400,b'{}',q.http.client.IncompleteRead(b'do-not-export'),('delivery_unavailable',400,'incomplete_response','none')),
            (403,b'{}',TimeoutError('do-not-export'),('delivery_unavailable',403,'timeout','none')),
            (400,b'{}',ConnectionResetError('do-not-export'),('delivery_unavailable',400,'transport_error','none')),
            (200,b'{"rejectedLogEventsInfo":{"tooNewLogEventStartIndex":0}}',None,('delivery_unavailable',200,'partial_rejection','none')),
            (200,b'{"rejectedLogEventsInfo":{"tooNewLogEventStartIndex":false}}',None,('delivery_unavailable',200,'malformed_response','none')),
            (200,b'{}',None,('delivery_accepted',200,'accepted','none')),
        ]
        for status,body,failure,expected in cases:
            with self.subTest(status=status,expected=expected):
                class Response:
                    def __init__(self): self.status=status; self.headers=q.http.client.HTTPMessage(); self.length=None
                    def read(self,n):
                        if failure: raise failure
                        return body
                class Connection:
                    def __init__(self,*args,**kwargs): pass
                    def request(self,*args,**kwargs): pass
                    def getresponse(self): return Response()
                    def close(self): pass
                with mock.patch.object(q.http.client,'HTTPSConnection',Connection):
                    value=q.probe(q.CloudWatch(grant),dict(timestamp=1,message='synthetic'))
                self.assertEqual(value,expected)
                record=q.record(grant,*value)
                self.assertEqual(set(record),{'version','allocationId','at','status','httpStatus','probeReason','serviceCode'})
                self.assertEqual(record['version'],2)
                self.assertNotIn('do-not-export',json.dumps(record))
                self.assertNotIn('PrivateUnknownCode',json.dumps(record))
        for failure,reason in ((TimeoutError('do-not-export'),'timeout'),(OSError('do-not-export'),'transport_error'),(RuntimeError('do-not-export'),'unexpected_error')):
            def broken(*_): raise failure
            self.assertEqual(q.probe(broken,{}),('delivery_unavailable',0,reason,'none'))
        for value in (('delivery_unavailable',400,'incomplete_response','AccessDeniedException'),('delivery_denied',0,'access_denied','AccessDeniedException'),('delivery_denied',400,'timeout','AccessDeniedException'),('delivery_denied',400,'access_denied','unknown'),('delivery_accepted',200,'partial_rejection','none'),('delivery_unavailable',200,'accepted','none'),('ready',0,'not_probed','unknown')):
            with self.assertRaises(ValueError): q.record(grant,*value)

    def test_one_shot_fault_requires_ack_and_keeps_original_deadline(self):
        class Clock:
            def __init__(self,skew=False): self.at,self.skew=100.,skew
            def monotonic(self): return self.at
            def time(self): return 1000.+self.at-100+(1000 if self.skew and self.at>100 else 0)
            def sleep(self,delta): self.at+=delta
        for kind in ('healthy','unavailable','expired','parent-gone','duplicate','delivery-probe','delivery-probe-recover','delivery-probe-deadline','clock-forward'):
            with tempfile.TemporaryDirectory() as temp:
                clock=Clock(kind=='clock-forward'); cfg=copy.deepcopy(config); cfg['expires']=2000
                cfg['job']['nativeQualification']['until']='1970-01-01T00:17:00Z' if kind!='expired' else '1970-01-01T00:16:00Z'
                if kind.startswith('delivery-probe'): cfg['job']['nativeQualification']['mode']='delivery_probe'
                records=[]
                def emit(_,__,status,*rest):
                    records.append((status,rest))
                    if status=='delivery_denied':
                        if kind=='delivery-probe-deadline': return False
                        if kind=='delivery-probe-recover': return sum(v[0]=='delivery_denied' for v in records)>=3
                    return kind!='unavailable'
                def parent(): return 1 if kind=='parent-gone' and records else 100
                with mock.patch.object(q,'ROOT',Path(temp)), mock.patch.object(q,'time',clock), mock.patch.object(q,'process',return_value=(0,1,'start','python')), mock.patch.object(q.os,'getppid',side_effect=parent), mock.patch.object(q.pwd,'getpwnam',return_value=type('User',(),{'pw_uid':999})()), mock.patch.object(q,'ready',return_value=True), mock.patch.object(q,'emit',side_effect=emit), mock.patch.object(q,'stop_listener',return_value=True) as stop, mock.patch.object(q,'probe',return_value=('delivery_denied',403) if payload['qualificationVersion']==1 else ('delivery_denied',403,'access_denied','AccessDeniedException')), mock.patch.object(q.os,'pidfd_open',create=True), mock.patch.object(q.signal,'pidfd_send_signal',create=True):
                    original=copy.deepcopy(cfg)
                    q.run(cfg,grant,lambda *_: {})
                    if kind=='duplicate': q.run(cfg,grant,lambda *_: {})
                    self.assertEqual(cfg,original,'Fixture changed a deadline or accepted identity')
                    self.assertEqual(stop.call_count,1 if kind in ('healthy','duplicate') else 0)
                    if kind.startswith('delivery-probe'):
                        retained=[row[1] for row in records if row[0]=='delivery_denied']
                        self.assertTrue(retained)
                        self.assertTrue(all(row==((403,1000000) if payload['qualificationVersion']==1 else (403,1000000,'access_denied','AccessDeniedException')) for row in retained),'Replay changed observed denial or timestamp')
                        if kind=='delivery-probe-recover': self.assertEqual(len(retained),3)
                        self.assertLessEqual(len(retained),61)
                    self.assertLessEqual(clock.at,120)


try:
    unittest.main()
finally:
    directory.cleanup()
