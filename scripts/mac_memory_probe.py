"""Local macOS JSONL telemetry. No URLs, arguments, window names, or file contents.
Run once with cold or active, then idle immediately after completion for 24h.
Use --owners local.json for verified renderer mappings keyed by pid:start.
Never sum shared processes into either product's dedicated footprint.
"""
import argparse
import ctypes as ct
import json
import os
import re
import subprocess
import sys
import time


def vm(raw):
    page = int(re.search(r'page size of (\d+) bytes', raw)[1])
    pages = {key: int(value) for key, value in
             re.findall(r'^([^:\n]+):\s+(\d+)', raw, re.M)}
    return {key: pages[key] * page for key in
            ('Pages occupied by compressor', 'Swapouts', 'Swapins')}


def swap(raw):
    n, unit = re.search(r'used =\s*([\d.]+)([KMG])', raw).groups()
    return int(float(n) * 1024 ** ('KMG'.index(unit) + 1))


def output(*cmd):
    return subprocess.check_output(cmd, text=True, env=dict(os.environ, LC_ALL='C'))


def processes(owners):
    # rusage_info_v2 starts with a UUID and 9 uint64 fields through start time.
    lib = ct.CDLL('/usr/lib/libproc.dylib')
    for line in output('/bin/ps', '-axo', 'pid=,comm=').splitlines():
        pid, command = line.strip().split(None, 1)
        name = os.path.basename(command).lower()
        if name.startswith('ego'):
            group = 'renderer-unknown' if 'renderer' in name else 'ego-shared'
        elif name.startswith(('ensemble', 'personal-agent-club')):
            group = 'ensemble-background'
        elif name.startswith('persona'):
            group = 'persona-background'
        else:
            continue
        data = (ct.c_uint64 * 64)()
        if lib.proc_pid_rusage(int(pid), 2, ct.byref(data)):
            yield dict(pid=int(pid), group=group, unavailable=True)
            continue
        key = f'{pid}:{data[10]}'
        label = owners.get(key)
        if group == 'renderer-unknown' and label in (
                'persona', 'ensemble', 'shared', 'provider', 'other'):
            group = 'renderer-' + label
        yield dict(key=key, group=group, physical_bytes=data[9])


def disk_cache(directory):
    # A separate on-disk measure. Never include in process or VM totals.
    if not directory:
        return None
    try:
        usage = subprocess.check_output(
            ['/usr/bin/du', '-sk', os.path.abspath(directory)],
            stderr=subprocess.DEVNULL, text=True, timeout=15)
        return int(usage.split()[0]) * 1024
    except (OSError, ValueError, subprocess.SubprocessError):
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('phase', choices=('cold', 'active', 'idle'))
    parser.add_argument('--owners')
    parser.add_argument('--cache-dir', help='Optional known cache directory only')
    args = parser.parse_args()
    if sys.platform != 'darwin':
        parser.error('Only run on the target Mac')
    start = time.monotonic()
    first = None
    for minute in range(1441 if args.phase == 'idle' else 1):
        time.sleep(max(0, start + minute * 60 - time.monotonic()))
        elapsed = time.monotonic() - start
        if elapsed > minute * 60 + 55:
            continue  # missing samples are not observations
        owners = {}
        if args.owners:
            with open(args.owners) as f:
                owners = json.load(f)
        values = vm(output('/usr/bin/vm_stat'))
        if first is None:
            first = values['Swapouts']
        print(json.dumps(dict(phase=args.phase, minute=minute, elapsed_s=elapsed,
                              timestamp=time.time(), vm_bytes=values,
                              swapout_delta_bytes=values['Swapouts'] - first,
                              swap_used_bytes=swap(output('/usr/sbin/sysctl', '-n', 'vm.swapusage')),
                              processes=list(processes(owners)),
                              disk_cache_bytes=disk_cache(args.cache_dir)
                              if minute in (0, 30, 1440) else None)), flush=True)


if __name__ == '__main__':
    main()
