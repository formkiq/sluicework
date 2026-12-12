"""Synthetic build hold for the opt-in native fixture; grants no capability.

Call from an App-selected workflow_dispatch worker before its ordinary build,
with REQUEST_ID and SOURCE_SHA bound to the worker's existing validated inputs.
"""
import json
import os
from pathlib import Path
import re
import time

temp = Path(os.environ['RUNNER_TEMP'])
if os.environ.get('GITHUB_EVENT_NAME') != 'workflow_dispatch':
    raise SystemExit('Qualification requires an App-selected dispatch')
value = dict(requestId=os.environ['REQUEST_ID'], sourceSha=os.environ['SOURCE_SHA'], workflowSha=os.environ['GITHUB_WORKFLOW_SHA'])
if not re.fullmatch(r'[a-zA-Z0-9_.-]{1,180}',value['requestId']) or any(not re.fullmatch(r'[a-f0-9]{40}',value[key]) for key in ('sourceSha','workflowSha')):
    raise SystemExit('Qualification input identity is invalid')
# Hosted fallback can execute the ordinary build, but cannot qualify Spot loss.
if os.environ.get('RUNNER_ENVIRONMENT') == 'self-hosted':
    if str(temp) != '/opt/sluicework-runner/_work/_temp' or temp.resolve() != temp:
        raise SystemExit('Qualification requires the reviewed native workspace')
    marker=temp/'sluicework-native-qualification-ready.json'
    fd=os.open(marker,os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600)
    with os.fdopen(fd,'w') as file: json.dump(value,file,separators=(',',':'))
print('Synthetic qualification hold ready',flush=True)
time.sleep(180)
