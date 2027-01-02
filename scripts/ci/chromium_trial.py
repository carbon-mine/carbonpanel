# SPDX-License-Identifier: MPL-2.0
"""Temporary OSS-600 Chromium layouts and static build handoff. Rerun whole attempts."""

import argparse
import hashlib
import json
import os
from pathlib import Path


TRIALS = {str(i): layout for i, layout in enumerate('ABC' 'CBA' 'BAC' 'ABC', 1)}


def layout(env):
    if (env.get('GITHUB_EVENT_NAME') == 'pull_request'
            and env.get('HEAD_REPOSITORY') == env.get('GITHUB_REPOSITORY') == 'carbon-mine/carbonpanel'
            and env.get('GITHUB_HEAD_REF') == 'ci/oss-600-chromium-experiment'
            and env.get('GITHUB_BASE_REF') == 'ci/oss-588-current-base'):
        return TRIALS.get(env.get('GITHUB_RUN_ATTEMPT'), 'A')
    return 'A'


def matrix(variant):
    if variant == 'A':
        return [{'lane': 'all', 'suite': 'Accessibility, World View, OIDC & Recovery'}]
    return [{'lane': 'accessibility', 'suite': 'Accessibility'},
            {'lane': 'journeys', 'suite': 'World View, OIDC & Recovery'}]


def fingerprint(root, env):
    # Hash the actual downloaded tree, not a manifest supplied in the artifact.
    # Include hidden files, paths and run identity. Never follow links.
    files = {}
    pending = [root]
    while pending:
        directory = pending.pop()
        if directory.is_symlink() or not directory.is_dir():
            raise ValueError('expected a regular build directory')
        for path in directory.iterdir():
            if path.is_symlink() or not (path.is_file() or path.is_dir()):
                raise ValueError('unsupported build entry')
            if path.is_dir():
                pending.append(path)
            else:
                files[path.relative_to(root).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
    for name in ('index.html', 'version.json', '.gitkeep'):
        if name not in files or (name != '.gitkeep' and not (root / name).stat().st_size):
            raise ValueError(f'missing build file: {name}')
    identity = [env['GITHUB_SHA'], env['GITHUB_RUN_ID'], env['GITHUB_RUN_ATTEMPT']]
    manifest = json.dumps([identity, files], sort_keys=True).encode()
    return hashlib.sha256(manifest).hexdigest()


def restore(download, build, env):
    digest = fingerprint(download, env)
    if digest != env['BUILD_DIGEST']:
        raise ValueError('Chromium build digest mismatch')
    # Checkout tracks exactly one empty placeholder. Do not overlay stale files.
    placeholder = build / '.gitkeep'
    if (build.parent.is_symlink() or build.is_symlink() or list(build.iterdir()) != [placeholder]
            or placeholder.is_symlink() or not placeholder.is_file() or placeholder.stat().st_size):
        raise ValueError('unexpected web/build contents')
    placeholder.unlink()
    build.rmdir()
    download.rename(build)
    return digest


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('command', choices=('select', 'fingerprint', 'verify'))
    command = parser.parse_args().command
    build = Path('web/build')
    if command == 'select':
        variant = layout(os.environ)
        print(f'chromium_layout={variant}')
        print(f'chromium_matrix={json.dumps(matrix(variant))}')
    elif command == 'fingerprint':
        digest = fingerprint(build, os.environ)
        print(f'Chromium build SHA-256: {digest}')
        with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as output:
            print(f'digest={digest}', file=output)
    else:
        digest = restore(Path(os.environ['RUNNER_TEMP']) / 'chromium-build', build, os.environ)
        print(f'Chromium build SHA-256: {digest}')
