#!/usr/bin/env python3
"""Install the separate experimental container overlay after the shared v10 clean bake.

--output permits source/hash tests without touching a host. No AWS operations.
"""
import argparse
import json
import hashlib
from pathlib import Path

parser = argparse.ArgumentParser()
parser.add_argument('--output', type=Path, default=Path('/usr/local/libexec/sluicework-docker'))
args = parser.parse_args()
root = Path(__file__).resolve().parents[2]
base = root/'internal/awsspot/docker'
overlay = root/'internal/awsspot/containers'
args.output.mkdir(parents=True, exist_ok=True)
for name in ('engine.mjs', 'policy.mjs', 'deny-containers.js', 'preflight.mjs', 'probe.py', 'diagnostics.mjs', 'collect.py', 'ack_delivery.py', 'listen.py'):
    (args.output/name).write_bytes((overlay/name).read_bytes())
for name in ('supervise.py', 'lifecycle.py'):
    (args.output/name).write_bytes((base/name).read_bytes())
(args.output/'shell-probe.py').write_bytes((base/'probe.py').read_bytes())
helper = (base/'worker-launch.c').read_text().replace('"x64-docker"', '"x64-actions-containers"')
(args.output/'worker-launch.c').write_text(helper)
for file in args.output.iterdir():
    if file.is_file() and file.name != 'worker-launch':
        file.chmod(0o555)
