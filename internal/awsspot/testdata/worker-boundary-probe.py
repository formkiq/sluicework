"""Disposable Linux-only proof of real UID, NNP, pipe and cancellation behavior."""
import os
from pathlib import Path
import pwd
import subprocess

for user in ('runner', 'sluicework-agent'):
    subprocess.run(['useradd', '--create-home', user], check=True)
job, agent = pwd.getpwnam('runner'), pwd.getpwnam('sluicework-agent')
private = Path('/var/lib/sluicework-agent')
private.mkdir(mode=0o700)
os.chown(private, agent.pw_uid, agent.pw_gid)
secret = private/'credential'
secret.write_text('synthetic-listener-private-credential')
os.chown(secret, agent.pw_uid, agent.pw_gid)
secret.chmod(0o600)
worker = Path('/opt/sluicework-worker/bin')
worker.mkdir(parents=True)
Path('/home/runner/tmp').mkdir()
os.chown('/home/runner/tmp', job.pw_uid, job.pw_gid)
helper = Path('/fixture/worker-launch')
os.chown(helper, 0, agent.pw_gid)
helper.chmod(0o4750)
(worker/'Runner.Worker').write_text('''#!/usr/bin/python3
import json,os,pathlib,signal,time,sys,subprocess
assert os.getuid()==os.geteuid()!=0 and os.getuid()==int(pathlib.Path('/fixture/job-uid').read_text())
assert set(os.getgroups())=={os.getgid()}
assert 'NoNewPrivs:\\t1' in pathlib.Path('/proc/self/status').read_text()
assert int(dict(line.split(':',1) for line in pathlib.Path('/proc/self/status').read_text().splitlines() if ':' in line)['CapEff'],16)==0
assert 'LISTENER_ONLY_CANARY' not in os.environ and 'LD_PRELOAD' not in os.environ
assert os.environ['DOCKER_HOST']=='unix:///run/sluicework-docker/docker.sock'
for file in ('/var/lib/sluicework-agent/credential','/proc/'+pathlib.Path('/fixture/listener-pid').read_text()+'/environ'):
 try:pathlib.Path(file).read_bytes()
 except PermissionError:pass
 else:raise AssertionError('Job could read listener credentials/environment')
try:subprocess.run(['/fixture/worker-launch','spawnclient','3','4'],check=False)
except PermissionError:pass
else:raise AssertionError('Job could invoke the privileged helper')
message=os.read(int(sys.argv[2]),100)
if message==b'cancel':signal.signal(signal.SIGTERM,lambda *_:sys.exit(42))
os.write(int(sys.argv[3]),b'job-identity-verified')
if message==b'cancel':
 while True:time.sleep(1)
assert message==b'job-input'
''')
(worker/'Runner.Worker').chmod(0o755)
Path('/fixture/job-uid').write_text(str(job.pw_uid))
client = Path('/fixture/listener.py')
client.write_text('''import os,pathlib,subprocess,signal,time
pathlib.Path('/fixture/listener-pid').write_text(str(os.getpid()))
for message in (b'job-input',b'cancel'):
 a,b=os.pipe();c,d=os.pipe()
 p=subprocess.Popen(['/fixture/worker-launch','spawnclient',str(a),str(d)],pass_fds=(a,d),env={'LISTENER_ONLY_CANARY':'synthetic-private-value'})
 os.close(a);os.close(d);os.write(b,message);os.close(b)
 assert os.read(c,100)==b'job-identity-verified';os.close(c)
 if message==b'cancel':time.sleep(0.1);p.send_signal(signal.SIGTERM)
 assert p.wait(timeout=10)==(42 if message==b'cancel' else 0)
# Regular files cannot impersonate the inherited anonymous channels.
with open('/dev/null') as f:
 assert subprocess.run(['/fixture/worker-launch','spawnclient',str(f.fileno()),str(f.fileno())],pass_fds=(f.fileno(),)).returncode==125
''')
Path('/fixture/listener-pid').touch()
os.chown('/fixture/listener-pid', agent.pw_uid, agent.pw_gid)
subprocess.run(['runuser', '-u', 'sluicework-agent', '--', '/usr/bin/python3', str(client)], check=True)
print('PASS separate credential identity, inaccessible listener environment, anonymous IPC, NNP and cancellation forwarding')
