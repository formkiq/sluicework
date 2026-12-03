"""Disposable Linux-only proof of real UID, NNP, pipe and cancellation behavior."""
import os
from pathlib import Path
import pwd
import runpy
import subprocess

for user in ('runner', 'sluicework-agent'):
    subprocess.run(['useradd', '--create-home', user], check=True)
job, agent = pwd.getpwnam('runner'), pwd.getpwnam('sluicework-agent')
bootstrap = Path('/run/sluicework-spot')
bootstrap.mkdir(mode=0o700)
from lifecycle import Lifecycle
events=[]
trace=Lifecycle(bootstrap,sink=events.append)
trace.record('supervisor','started')
(bootstrap/'config.json').write_text('{"hookGrant":{"sessionToken":"synthetic-root-only-grant"}}')
(bootstrap/'config.json').chmod(0o600)
# The listener identity must not inherit the root uploader's credentials either.
check = "from pathlib import Path\ntry:Path('/run/sluicework-spot/config.json').read_bytes()\nexcept PermissionError:pass\nelse:raise AssertionError('Listener could read root-only upload grant')"
subprocess.run(['runuser','-u','sluicework-agent','--','python3','-I','-c',check],check=True)

private = Path('/var/lib/sluicework-agent')
private.mkdir(mode=0o700)
os.chown(private, agent.pw_uid, agent.pw_gid)
secret = private/'credential'
secret.write_text('synthetic-listener-private-credential')
os.chown(secret, agent.pw_uid, agent.pw_gid)
secret.chmod(0o600)
listener = Path('/opt/sluicework-runner')
listener.mkdir(mode=0o700)
os.chown(listener, agent.pw_uid, agent.pw_gid)
credential = listener/'.credentials'
credential.write_text('synthetic-runtime-authentication')
os.chown(credential, agent.pw_uid, agent.pw_gid)
credential.chmod(0o600)
worker = Path('/opt/sluicework-worker/bin')
worker.mkdir(parents=True)
Path('/home/runner/tmp').mkdir(mode=0o700)
os.chown('/home/runner/tmp', job.pw_uid, job.pw_gid)
job_private = Path('/home/runner/tmp/job-private')
job_private.write_text('synthetic-job-private-file')
os.chown(job_private, job.pw_uid, job.pw_gid)
job_private.chmod(0o600)
workspace = Path('/home/runner/work')
workspace.mkdir(mode=0o700)
os.chown(workspace, job.pw_uid, job.pw_gid)
# Reproduce the old setup: workspace access, but only traversal on its parent.
Path('/home/runner').chmod(0o711)
subprocess.run(['/usr/bin/setfacl', '-m', 'u:sluicework-agent:rwx,d:u:sluicework-agent:rwx', str(workspace)], check=True)
before = '''import os
with os.scandir('/home/runner/work') as entries:next(entries,None)
try:
 with os.scandir('/home/runner') as entries:next(entries,None)
except PermissionError:pass
else:raise AssertionError('Negative control unexpectedly listed a traversal-only parent')
'''
subprocess.run(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/python3', '-I', '-c', before], check=True)
# Invoke the shipped bootstrap helper, not a copy of its ACL implementation.
runpy.run_path('/fixture/prepare.py')['configure_workspace_access']()
home_acl = subprocess.check_output(['/usr/bin/getfacl', '-cp', '/home/runner'], text=True).splitlines()
assert 'group::--x' in home_acl and 'other::--x' in home_acl
assert not any(line.startswith('default:') for line in home_acl), 'Parent ACL must not propagate to job-private children'
after = '''import os
from pathlib import Path
directory=Path('/home/runner/work')
while True:
 with os.scandir(directory) as entries:next(entries,None)
 if directory.parent==directory:break
 directory=directory.parent
for path,operation in [('/home/runner/must-not-write',lambda p:Path(p).write_text('unexpected')),
                       ('/home/runner/tmp',lambda p:list(Path(p).iterdir())),
                       ('/home/runner/tmp/job-private',lambda p:Path(p).read_bytes())]:
 try:operation(path)
 except PermissionError:pass
 else:raise AssertionError('Listener received access beyond parent listing/workspace management')
Path('/home/runner/work/listener-work-proof').write_text('workspace management allowed')
'''
subprocess.run(['/usr/sbin/runuser', '-u', 'sluicework-agent', '--', '/usr/bin/python3', '-I', '-c', after], check=True)
outsider = "import os; os.listdir('/home/runner')"
if subprocess.run(['/usr/sbin/runuser', '-u', 'nobody', '--', '/usr/bin/python3', '-I', '-c', outsider], stderr=subprocess.DEVNULL).returncode == 0:
    raise AssertionError('Home listing was granted to an unrelated account')
print('PASS traversal-only negative control; named listener parent enumeration without home writes or private-temp access')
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
for file in ('/run/sluicework-spot/config.json','/var/lib/sluicework-agent/credential','/opt/sluicework-runner/.credentials','/proc/'+pathlib.Path('/fixture/listener-pid').read_text()+'/environ'):
 try:pathlib.Path(file).read_bytes()
 except PermissionError:pass
 else:raise AssertionError('Job could read listener credentials/environment')
try:subprocess.run(['/fixture/worker-launch','spawnclient','3','4'],check=False)
except PermissionError:pass
else:raise AssertionError('Job could invoke the privileged helper')
message=os.read(int(sys.argv[2]),100)
if message in (b'cancel',b'hold'):signal.signal(signal.SIGTERM,lambda *_:sys.exit(42))
os.write(int(sys.argv[3]),b'job-identity-verified')
if message==b'cancel':
 while True:time.sleep(1)
if message==b'hold':
 pathlib.Path('/home/runner/tmp/held-worker-pid').write_text(str(os.getpid()))
 while True:
  if os.read(int(sys.argv[2]),100)==b'ping':os.write(int(sys.argv[3]),b'pong')
  time.sleep(0.01)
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

# A real OS thread spawns the helper, then exits while the process stays alive.
# Add the old parent-death setting to a negative-control build of the same code:
# this must kill the worker, proving the test exercises the kernel behavior.
source = Path('/fixture/worker-launch.c').read_text()
needle = 'pid_t listener_pid = getppid();'
assert source.count(needle) == 1
Path('/fixture/thread-bound.c').write_text(source.replace(needle, 'if (prctl(PR_SET_PDEATHSIG, SIGTERM)) fail();\n    '+needle))
subprocess.run(['cc','-O2','-Wall','-Wextra','-Werror','-o','/fixture/thread-bound','/fixture/thread-bound.c'],check=True)
os.chown('/fixture/thread-bound',0,agent.pw_gid)
Path('/fixture/thread-bound').chmod(0o4750)
thread_client = Path('/fixture/thread-listener.py')
thread_client.write_text('''import os,pathlib,subprocess,sys,threading,time
pathlib.Path('/fixture/listener-pid').write_text(str(os.getpid()))
a,b=os.pipe();c,d=os.pipe(); processes=[]
def spawn():
 p=subprocess.Popen([sys.argv[1],'spawnclient',str(a),str(d)],pass_fds=(a,d))
 processes.append(p)
 os.write(b,b'hold')
 assert os.read(c,100)==b'job-identity-verified'
t=threading.Thread(target=spawn);t.start();t.join()
os.close(a);os.close(d)
p=processes[0]
if sys.argv[1].endswith('thread-bound'):
 assert p.wait(timeout=15)==42, 'Old thread-bound launcher must reproduce premature TERM'
 print('negative-control-confirmed',flush=True)
else:
 for _ in range(10):
  assert p.poll() is None, 'Spawning thread exit stopped the worker'
  os.write(b,b'ping');assert os.read(c,100)==b'pong';time.sleep(0.05)
 print('listener-alive-worker-alive',flush=True)
 assert sys.stdin.readline().strip()=='exit-listener'
 os._exit(0)
''')
import signal
import time
for binary in ('thread-bound','worker-launch'):
    p = subprocess.Popen(['runuser','-u','sluicework-agent','--','python3',str(thread_client),'/fixture/'+binary],stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True)
    try:
        expected = 'negative-control-confirmed' if binary=='thread-bound' else 'listener-alive-worker-alive'
        assert p.stdout.readline().strip()==expected
        if binary=='worker-launch':
            worker_pid=int(Path('/home/runner/tmp/held-worker-pid').read_text())
            p.stdin.write('exit-listener\n');p.stdin.flush()
            assert p.wait(timeout=5)==0
            for _ in range(150):
                status=Path('/proc')/str(worker_pid)/'stat'
                if not status.exists() or status.read_text().split()[2]=='Z':break
                time.sleep(0.1)
            else:raise AssertionError('Actual listener exit left worker running')
        else:assert p.wait(timeout=5)==0
    finally:
        if p.poll() is None:p.kill();p.wait()
    trace.drain()
assert any(v['component']=='launcher' and v['event']=='parent_exit' for v in events), 'Missing actual listener-exit evidence'
assert any(v['event']=='signal' and v['signal']==15 for v in events), 'Missing cancellation/thread-negative-control evidence'
assert any(v['event']=='exited' and v['exitCode']==42 for v in events), 'Missing worker exit status'
for account in ('runner','sluicework-agent'):
    check="import socket; c=socket.socket(socket.AF_UNIX,socket.SOCK_DGRAM)\ntry:c.connect('/run/sluicework-spot/lifecycle.sock')\nexcept PermissionError:pass\nelse:raise AssertionError('Private lifecycle socket accessible')"
    subprocess.run(['runuser','-u',account,'--','python3','-I','-c',check],check=True)
trace.close()
print('PASS real spawning-thread exit negative control; pidfd survives thread exit and stops worker on listener process exit')
