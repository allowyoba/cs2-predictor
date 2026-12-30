"""Keep the active and rollback digests under the existing deployment lock."""

import json
from pathlib import Path
import re
import subprocess
import sys


IMAGE = re.compile(r"(ghcr\.io/[a-z0-9._-]+/[a-z0-9._/-]+)@sha256:[a-f0-9]{64}")


BOT_PACKAGES = {"ghcr.io/allowyoba/cs2-predictor", "ghcr.io/allowyoba/cybersport-predictor"}


def docker(*args):
    return subprocess.check_output(
        ["docker", *args], stderr=subprocess.DEVNULL, text=True, timeout=30
    ).strip()


def clean(record, run=docker):
    keep = {record.get("image", ""), record.get("rollback_image", "")}
    if len(keep) != 2 or not all(IMAGE.fullmatch(ref) for ref in keep):
        return 0
    repos = {ref.split("@", 1)[0] for ref in keep}
    if repos <= BOT_PACKAGES:
        repos = BOT_PACKAGES
    elif len(repos) != 1:
        return 0
    active = run("ps", "-q", "--filter", "label=com.docker.compose.project=cs2predictor",
                 "--filter", "label=com.docker.compose.service=bot", "--filter", "health=healthy").split()
    if len(active) != 1:
        raise ValueError("unconfirmed bot health")
    running = run("inspect", "--format", "{{.Image}}", active[0])
    rows = [json.loads(line) for line in run(
        "image", "ls", "--digests", "--no-trunc", "--format", "{{json .}}"
    ).splitlines()]
    images = {}
    protected = set()
    for row in rows:
        ref = row["Repository"] + "@" + row["Digest"]
        if row["Repository"] not in repos or row["Tag"] != "<none>" or not IMAGE.fullmatch(ref):
            protected.add(row["ID"])
            continue
        images[ref] = row["ID"]
    if not keep.issubset(images) or images[record["image"]] != running:
        raise ValueError("missing rollback or different active release")
    containers = run("ps", "-aq").split()
    if not containers:
        raise ValueError("missing containers")
    protected.update(run("inspect", "--format", "{{.Image}}", *containers).splitlines())
    protected.update(images[ref] for ref in keep)
    obsolete = sorted(ref for ref, image in images.items() if image not in protected)
    for ref in obsolete:
        run("image", "rm", "--no-prune", ref)
    return len(obsolete)


if __name__ == "__main__":
    try:
        removed = clean(json.loads(Path(sys.argv[1]).read_text()))
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        sys.exit("Bot image cleanup incomplete")
    print(f"removed={removed}")
