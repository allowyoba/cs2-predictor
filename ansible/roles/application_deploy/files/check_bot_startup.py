"""Verify the same bot survives the first delayed crest callback."""

import re
import subprocess
import sys
import time


def docker(*args):
    return subprocess.check_output(
        ["docker", *args], stderr=subprocess.DEVNULL, text=True, timeout=15
    ).strip()


def check(container, run=docker, sleep=time.sleep, clock=time.monotonic):
    if not re.fullmatch("[a-f0-9]{12,64}", container):
        return False

    def healthy():
        return run("inspect", "--format", "{{.State.Health.Status}} {{.RestartCount}}", container) == "healthy 0"

    deadline = clock() + 300
    while clock() < deadline and healthy():
        metrics = run("exec", container, "curl", "-fsS", "--max-time", "8", "http://localhost:8080/metrics")
        if re.search(r'^scheduled_job_runs_total\{job="crest-emoji",result="returned"\} [1-9]', metrics, re.M):
            return healthy()
        sleep(5)
    return False


if __name__ == "__main__":
    try:
        ok = check(sys.argv[1])
    except (OSError, subprocess.SubprocessError):
        ok = False
    if not ok:
        sys.exit("Bot failed the delayed startup check")
