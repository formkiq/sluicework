"""Disposable uploader subprocess; production loop/transport, synthetic HTTP only."""
import json
from pathlib import Path
import signal
import sys
import time

assets=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(assets/'containers'))
sys.path.insert(0,str(assets/'docker'))
if len(sys.argv) > 5: sys.path.insert(0,sys.argv[5])
import ack_delivery as m

root,ready,receipt=map(Path,sys.argv[1:4]);mode=sys.argv[4]
# Publish readiness only after the production loop installs both stop handlers.
install=signal.signal
def handler(sig,fn):
    value=install(sig,fn)
    if sig==signal.SIGINT:ready.write_text('ready')
    return value
m.signal.signal=handler

class Response:
    status=200
    def __init__(self,events):self.events=events
    def read(self,_):
        time.sleep(0.05)  # Acknowledgment occurs asynchronously, before teardown.
        if mode=='partial':return b'{"rejectedLogEventsInfo":{"tooNewLogEventStartIndex":0}}'
        with receipt.open('a') as output:
            for event in self.events:
                output.write(json.dumps(dict(at=time.monotonic(),envelope=json.loads(event['message'])))+'\n')
        return b'{}'
class Connection:
    def __init__(self,host,timeout):
        assert host=='logs.us-east-1.amazonaws.com'
        self.events=[]
    def request(self,method,path,body,headers):
        assert method=='POST' and path=='/' and headers['x-amz-target']=='Logs_20140328.PutLogEvents'
        if mode=='offline':raise OSError('synthetic network outage')
        self.events=json.loads(body)['logEvents']
    def getresponse(self):return Response(self.events)
    def close(self):pass
m.http.client.HTTPSConnection=Connection

grant=dict(region='us-east-1',accessKey='synthetic-access',secretKey='synthetic-secret',sessionToken='synthetic-session',logGroup='/example/private',stream='synthetic')
expires=time.time()-1 if mode=='expired' else time.time()+30
buffer=m.Buffer('a'*64,m.CloudWatch(grant),expires)
raise SystemExit(m.run(buffer,time.time()+30,root))
