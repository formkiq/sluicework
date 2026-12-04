#!/usr/bin/python3
"""Opt-in receiving-organization memory build; never run in ordinary CI."""
import os
from pathlib import Path
import platform
import subprocess

if os.environ.get('SLUICEWORK_MEMORY_SMOKE') != '1' or platform.system() != 'Linux' or platform.machine() != 'x86_64':
    raise SystemExit('Use an explicitly approved native Linux AMD64 memory trial worker')
info = dict(line.split(':', 1) for line in Path('/proc/meminfo').read_text().splitlines())
if int(info['MemTotal'].split()[0]) < 7*1024*1024 or int(info['MemAvailable'].split()[0]) < 6*1024*1024:
    raise SystemExit('This trial requires an 8 GiB worker with at least 6 GiB available')
out = Path('memory-trial-output')
out.mkdir(exist_ok=False)
(out/'main.c').write_text('#include <stdio.h>\nint main(void){puts("memory-profile-ok");return 0;}\n')
memory = bytearray(5*1024*1024*1024)
for offset in range(0,len(memory),4096): memory[offset] = 1
subprocess.run(['cc','-static','-O2',str(out/'main.c'),'-o',str(out/'memory-probe')],check=True)
subprocess.run([str((out/'memory-probe').resolve())],check=True)
print('Committed 5 GiB while compiling and executing the native artifact')
