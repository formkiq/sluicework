"""Whole-lifetime delivery: mocked clocks, root metadata and network only."""
import datetime
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import stat
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

assets=Path(__file__).resolve().parents[1]/'containers'
sys.path.insert(0,str(assets));sys.path.insert(0,str(assets.parent/'docker'))
spec=importlib.util.spec_from_file_location('ack_delivery',assets/'ack_delivery.py')
m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m)
BASE=1800000000

def iso(epoch): return datetime.datetime.fromtimestamp(epoch,datetime.timezone.utc).isoformat().replace('+00:00','Z')
def config(minutes=180):
    end=BASE+minutes*60
    ctx=dict(version=2,allocationId='a'*64,backendId='example',imageId='ami-00000000000000001',imageVersion='',nativeRuntimeVersion=0,nativeLifecycleVersion='native-lifecycle-v5',profile='x64-memory',expires=end,allocationExpires=iso(end))
    grant=dict(version=2,binding=hashlib.sha256(m.canonical(ctx)).hexdigest(),issuedAt=iso(BASE),boundUntil=iso(end+120),region='us-east-1',logGroup='/example/private',stream='sluicework-hooks/example/'+'a'*64,allocationId='a'*64,accessKey='synthetic-access-key',secretKey='synthetic-secret-key',sessionToken='synthetic-session-token',expires=iso(end+120))
    return dict(expires=end,hookContext=ctx,hookGrant=grant)

class FullLifetime(unittest.TestCase):
    def read(self,value,now=BASE,mode=0o600,owner=0):
        raw=json.dumps(value)
        with tempfile.TemporaryDirectory() as root:
            path=Path(root)/'config';path.write_text(raw);path.chmod(0o600)
            meta=SimpleNamespace(st_mode=stat.S_IFREG|mode,st_uid=owner,st_nlink=1,st_size=len(raw))
            with mock.patch.object(m.os,'fstat',return_value=meta),mock.patch.object(m.time,'time',return_value=now):
                return m.private_config(str(path))
    def test_boundary_maximum_runtime_and_restart_preserve_absolute_deadline(self):
        for minutes in [15,54,55,56,60,90,120,180]:
            value=config(minutes)
            for elapsed in [0,minutes*60-1]:
                first=self.read(value,BASE+elapsed);second=self.read(value,BASE+elapsed)
                self.assertIsNotNone(first,(minutes,elapsed));self.assertEqual(first,second)
                self.assertEqual(first[2],BASE+minutes*60)
                self.assertEqual(first[1],BASE+minutes*60+120)
        value=config()
        for elapsed in [3299,3300,3301,3599,3600,3601,7199,7200,10799]:
            self.assertIsNotNone(self.read(value,BASE+elapsed))
    def test_clock_skew_expired_grant_and_near_expiry(self):
        value=config()
        self.assertIsNotNone(self.read(value,BASE-120))
        self.assertIsNone(self.read(value,BASE-121))
        self.assertIsNotNone(self.read(value,BASE+180*60-1))
        self.assertIsNone(self.read(value,BASE+180*60+120))
    def test_binding_cannot_be_replayed_for_changed_identity_or_lifetime(self):
        for key,changed in [('allocationId','b'*64),('imageId','ami-00000000000000002'),('imageVersion','old'),('nativeRuntimeVersion',1),('expires',BASE+181*60),('profile','another')]:
            value=config();value['hookContext'][key]=changed
            if key=='expires': value['expires']=changed
            self.assertIsNone(self.read(value),key)
        for key,changed in [('boundUntil',iso(BASE+180*60+121)),('expires',iso(BASE+180*60+126)),('version',True),('binding','b'*64)]:
            value=config();value['hookGrant'][key]=changed;self.assertIsNone(self.read(value),key)
    def test_private_credentials_and_unsupported_refresh_are_rejected(self):
        self.assertIsNone(self.read(config(),mode=0o640))
        self.assertIsNone(self.read(config(),owner=1001))
        value=config();value['hookGrant']['refresh']='synthetic-unreviewed-token'
        self.assertIsNone(self.read(value))
        with tempfile.TemporaryDirectory() as root:
            path=Path(root)/'config';path.symlink_to(Path(root)/'missing')
            with self.assertRaises(OSError): m.private_config(str(path))
    def test_legacy_one_hour_contract_is_unchanged(self):
        value=config(30);value.pop('hookContext')
        for key in ['version','binding','issuedAt','boundUntil']:value['hookGrant'].pop(key)
        self.assertIsNotNone(self.read(value))
        value['hookGrant']['expires']=iso(BASE+3601)
        self.assertIsNone(self.read(value))
    def test_delivery_failure_does_not_become_acknowledgement_or_exceed_flush(self):
        now=[BASE+180*60-0.2];sent=[]
        def failed(events,timeout):
            sent.append(timeout);raise TimeoutError('synthetic transport failure')
        record=dict(version=2,phase='listener_exit',at=1,category='unknown',kernelOom=None,exitCode=None,signal=None)
        b=m.Buffer('a'*64,failed,BASE+180*60+120,clock=lambda:now[0],wall=lambda:now[0])
        b.add('lifecycle','lifecycle',record)
        b.pump(BASE+180*60)
        self.assertTrue(sent);self.assertLessEqual(sent[0],0.201)
        self.assertFalse(next(iter(b.entries.values()))['accepted'])
        self.assertIsNone(json.loads(next(iter(b.entries.values()))['message'])['record']['kernelOom'])

if __name__=='__main__':unittest.main()
