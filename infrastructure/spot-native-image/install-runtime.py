#!/usr/bin/python3
"""Install the matching dispatcher's public runtime export on a clean image."""
import argparse
import ast
import json
import os
from pathlib import Path

VERSION = 'ubuntu24.04-native-lifecycle-v6'
NAMES = {'supervise.py', 'lifecycle.py', 'flush.py', 'collect.py', 'ack_delivery.py', 'job-start.py'}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--bundle', required=True)
    parser.add_argument('--output')
    parser.add_argument('--qualification', action='store_true')
    args = parser.parse_args()
    bundle = json.loads(Path(args.bundle).read_bytes())
    version = 'native-qualification-v1' if args.qualification else VERSION
    names = {'v1.py'} if args.qualification else NAMES
    if set(bundle) != {'version', 'assets'} or bundle['version'] != version or not isinstance(bundle['assets'], dict) or set(bundle['assets']) != names:
        raise ValueError('Unexpected public native runtime bundle')
    if any(not isinstance(v, str) or len(v.encode()) > 65536 for v in bundle['assets'].values()):
        raise ValueError('Native runtime asset exceeds limit')
    for name, text in bundle['assets'].items(): ast.parse(text, filename=name)
    if args.output is None and os.getuid() != 0:
        raise ValueError('Image installation requires root')
    root = Path(args.output) if args.output else Path('/usr/local/libexec/sluicework-native-qualification' if args.qualification else '/usr/local/libexec/sluicework-native')
    root.mkdir(mode=0o700)  # A new directory; never overwrite an existing runtime.
    for name, text in bundle['assets'].items():
        path = root/name
        if args.output is None and name == 'job-start.py':
            path = Path('/usr/local/libexec/sluicework-spot-start.py')
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o555 if name == 'job-start.py' else 0o500)
        with os.fdopen(fd, 'w') as stream:
            os.fchmod(stream.fileno(), 0o555 if name == 'job-start.py' else 0o500)
            stream.write(text)


if __name__ == '__main__':
    main()
