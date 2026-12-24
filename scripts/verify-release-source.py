#!/usr/bin/env python3
"""Check a release against a trusted tag and its original build revision."""
import argparse
import hashlib
import json
import re
import sys
from pathlib import Path

LEDGER = Path(__file__).with_name("release-sources.tsv")
SHA = re.compile(r"[0-9a-f]{40}")
TAG = re.compile(r"v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)")


def ledger(path):
    entries = {}
    for line in path.read_text(encoding="ascii").splitlines():
        tag, clean, digest = line.split("\t")
        if not (TAG.fullmatch(tag) and SHA.fullmatch(clean) and re.fullmatch(r"[a-f0-9]{64}", digest)):
            raise ValueError("invalid historical release mapping")
        if tag in entries:
            raise ValueError("duplicate historical release")
        entries[tag] = (clean, digest)
    if not entries:
        raise ValueError("empty historical release mapping")
    return entries


def identifies(tag, revision, digest):
    if not isinstance(revision, str) or not SHA.fullmatch(revision):
        return False
    return hashlib.sha256(f"{tag}\n{revision}\n".encode("ascii")).hexdigest() == digest


def valid_source(entries, tag, source):
    if not TAG.fullmatch(tag) or not SHA.fullmatch(source):
        return False
    if tag not in entries:
        return True
    clean, original = entries[tag]
    return source == clean or identifies(tag, source, original)


def verify(entries, tag, source, release):
    if not valid_source(entries, tag, source):
        return False
    if release is not None and (not isinstance(release, dict) or release.get("version") != tag):
        return False
    if tag not in entries:
        return release is not None and release.get("commit") == source
    return release is None or identifies(tag, release.get("commit"), entries[tag][1])


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=["baseline", "checkout", "deploy"])
    parser.add_argument("tag")
    parser.add_argument("source")
    args = parser.parse_args()
    try:
        entries = ledger(LEDGER)
        if args.mode == "checkout":
            return 0 if valid_source(entries, args.tag, args.source) else 1
        version = None
        if args.mode == "deploy":
            version = json.load(sys.stdin)
            if version is None:
                return 1
        if verify(entries, args.tag, args.source, version):
            return 0
    except (ValueError, OSError):
        pass
    return 1


if __name__ == "__main__":
    sys.exit(main())
