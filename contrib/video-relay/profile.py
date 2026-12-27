"""Profile a short sample before allowing a CPU video worker to start."""

import os
from pathlib import Path
import re
import resource
import subprocess
import sys
import tempfile
import time


def host_usage():
    if sys.platform == 'darwin':
        output = subprocess.check_output(['top', '-l', '2', '-n', '0'], text=True)
        idle = re.findall(r'([\d.]+)% idle', output)
        return 1 - float(idle[-1]) / 100

    def ticks():
        fields = list(map(int, Path('/proc/stat').read_text().splitlines()[0].split()[1:9]))
        return sum(fields), fields[3]

    total, idle = ticks()
    time.sleep(1)
    end, idle_end = ticks()
    return 1 - (idle_end - idle) / (end - total)


def capacity():
    cores = os.cpu_count() or 1
    if hasattr(os, 'sched_getaffinity'):
        cores = min(cores, len(os.sched_getaffinity(0)))
    limit = Path('/sys/fs/cgroup/cpu.max')
    if limit.exists():
        quota, period = limit.read_text().split()
        if quota != 'max':
            cores = min(cores, int(quota) / int(period))
    return cores


def cpu_seconds():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def check_budget(speed, busy, load):
    if speed < 1.5 or busy + load > 0.70:
        sys.exit('CPU profile refused: need 1.5x realtime and 30% spare capacity')


def profile(source, options):
    ffmpeg = ['ffmpeg', '-nostdin', '-v', 'error', '-xerror']
    with tempfile.TemporaryDirectory() as work:
        clip = os.path.join(work, 'sample.ts')
        # Buffer first so the live source's clock cannot cap measured speed.
        subprocess.run(ffmpeg + ['-i', source, '-t', '8', '-map', '0:v:0',
                                '-c:v', 'copy', clip], check=True, timeout=60)
        busy = host_usage()
        cpu = cpu_seconds()
        start = time.monotonic()
        result = subprocess.check_output(ffmpeg + ['-threads', '2', '-i', clip] +
                                         options + ['-progress', 'pipe:1', '-f', 'null', '-'],
                                         text=True, timeout=60)
        wall = time.monotonic() - start
        used = cpu_seconds() - cpu
        duration = int(re.findall(r'out_time_us=(\d+)', result)[-1]) / 1e6
        if duration < 6:
            sys.exit('Insufficient video for CPU profile')
        speed = duration / wall
        load = used / duration / capacity()
        print(f'CPU profile: {speed:.2f}x, baseline {busy:.1%}, worker {load:.1%}, '
              f'projected idle {1 - busy - load:.1%}', file=sys.stderr)
        check_budget(speed, busy, load)


if __name__ == '__main__':
    profile(sys.argv[1], sys.argv[2:])
