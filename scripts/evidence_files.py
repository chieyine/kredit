"""Safe reading of evidence manifests and files, shared by the release gates."""
from __future__ import annotations

import hashlib
import json
import os
import re
import stat
from pathlib import Path


def text(value: object) -> bool:
    """True for a string that says something."""
    return isinstance(value, str) and bool(value.strip())


def unique_object(pairs: list) -> dict:
    # json.loads keeps the last of two equal keys, so a second "findings" could
    # silently replace a list that contains an open critical finding.
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError('repeated key in evidence manifest')
        result[key] = value
    return result


def read_regular(path: Path, limit: int):
    """Yield the bytes of one regular, non-empty file of at most limit bytes."""
    # O_NONBLOCK: opening a pipe must fail the check below instead of waiting.
    descriptor = os.open(path, os.O_RDONLY | getattr(os, 'O_NONBLOCK', 0))
    with os.fdopen(descriptor, 'rb') as stream:
        # Check the opened file, not the name, which could be replaced meanwhile.
        if not stat.S_ISREG(os.fstat(descriptor).st_mode):
            raise ValueError('evidence must be a regular file')
        total = 0
        while chunk := stream.read(1024 * 1024):
            total += len(chunk)
            if total > limit:
                raise ValueError('evidence file is too large')
            yield chunk
        if total == 0:
            raise ValueError('evidence file is empty')


def load_manifest(path: Path, limit: int):
    return json.loads(b''.join(read_regular(path, limit)).decode('utf-8'), object_pairs_hook=unique_object)


def verify_file(root: Path, name: object, expected: object, limit: int) -> None:
    """Raise unless name is a file inside root with the expected SHA-256."""
    if not text(name) or not isinstance(expected, str) or re.fullmatch('[0-9a-f]{64}', expected) is None:
        raise ValueError('evidence path and digest are required')
    relative = Path(name)
    if relative.is_absolute() or '..' in relative.parts:
        raise ValueError('evidence path escapes the root')
    path = (root / relative).resolve(strict=True)
    if not path.is_relative_to(root):
        raise ValueError('evidence path escapes the root')
    digest = hashlib.sha256()
    for chunk in read_regular(path, limit):
        digest.update(chunk)
    if digest.hexdigest() != expected:
        raise ValueError('digest mismatch')
