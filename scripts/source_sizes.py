"""Report review thresholds for Go and TypeScript. Run from the repo root."""
import argparse
import os
from pathlib import Path
import re
import subprocess


def limit(path):
    if path.name.endswith(('_test.go', '.test.ts', '.test.tsx')):
        return 800
    if path.suffix == '.go':
        return 500
    if path.suffix in ('.ts', '.tsx'):
        return 250 if re.match(r'use[A-Z]', path.name) else 400
    return None


def warning(path, lines):
    threshold = limit(path)
    if threshold and lines > threshold:
        return f'review: {path}: {lines} lines (threshold {threshold})'
    return None


def paths(command, *args):
    output = subprocess.check_output(['git', command, '-z', *args, '--', 'cmd', 'internal', 'web/src'])
    return {Path(os.fsdecode(name)) for name in output.split(b'\0') if name}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', help='only files changed since this commit, plus new files')
    args = parser.parse_args()
    files = paths('ls-files', '--others', '--exclude-standard')
    if args.base:
        files.update(paths('diff', '--name-only', '--diff-filter=ACMRT', '--end-of-options', args.base))
    else:
        files.update(paths('ls-files', '--cached'))
    for path in sorted(files):
        if not limit(path) or path.is_symlink() or not path.is_file():
            continue
        with path.open('rb') as source:
            message = warning(path, sum(1 for _ in source))
        if message:
            print(message)


if __name__ == '__main__':
    main()
