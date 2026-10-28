#!/usr/bin/env python3
"""Serial P4a case driver. Run only with a separately granted heavy slot.

The caller owns compilation, pinned core, isolation fingerprints and cleanup.
This driver adds no retry. Unknown failures stop the batch like setup failures.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', type=Path, required=True)
    parser.add_argument('--sha256', required=True)
    parser.add_argument('--record', type=Path, required=True)
    parser.add_argument('cases', nargs='+')
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    if hashlib.sha256(binary.read_bytes()).hexdigest() != args.sha256:
        parser.error('tester binary hash differs from the granted artifact')
    if len(set(args.cases)) != len(args.cases):
        parser.error('duplicate cases would retry a case')
    if not all(name.startswith('TestP4a') and name.isidentifier() for name in args.cases):
        parser.error('only explicit TestP4a case names are allowed')
    args.record.mkdir(parents=True, exist_ok=False)
    head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
    results = []
    for name in args.cases:
        if (args.record / 'PREEMPT').exists():
            break
        # The 10k API population is setup, not the measured <200 ms query.
        # Its explicit case budget keeps the Go and outer process caps aligned.
        go_timeout = 300 if name == 'TestP4aC28bFixedSizeAndC33Budget' else 90
        outer_timeout = go_timeout + 15
        command = [str(binary), '-test.run', '^' + name + '$', '-test.v',
                   '-test.count=1', f'-test.timeout={go_timeout}s']
        item = {'case': name, 'command': command, 'tester_head': head,
                'tester_binary_sha256': args.sha256,
                'go_timeout_seconds': go_timeout, 'outer_timeout_seconds': outer_timeout,
                'core_path': os.environ.get('FU_BINARY'),
                'core_sha256': os.environ.get('FU_EXPECTED_SHA256'),
                'utc': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())}
        path = args.record / (name + '.log')
        with path.open('w') as log:
            log.write(json.dumps(item) + '\n')
            log.flush()
            try:
                code = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT,
                                      timeout=outer_timeout, check=False).returncode
            except subprocess.TimeoutExpired:
                code = 124
        output = path.read_text()
        # Fail closed: a new setup helper, panic, timeout or cleanup failure
        # must never become permission to start the next expensive case.
        stopped = bool(code) and (
            'P4A_SETUP_FAILURE:' in output or
            'P4A_PRODUCT_FAILURE:' not in output or
            'panic:' in output or
            'cleanup' in output.lower() or
            code == 124)
        item.update(exit=code, stopped=stopped,
                    classification=('setup_or_unclassified' if stopped else
                                    'product_failure' if code else 'pass'))
        results.append(item)
        (args.record / 'results.json').write_text(json.dumps(results, indent=2))
        if stopped:
            (args.record / 'STOP-SETUP.json').write_text(json.dumps(item, indent=2))
            break
    # Final nonzero exit also prevents a surrounding shell from treating a
    # stopped/failed batch as successful. First logs remain untouched.
    return int(any(item['exit'] for item in results))


if __name__ == '__main__':
    raise SystemExit(main())
