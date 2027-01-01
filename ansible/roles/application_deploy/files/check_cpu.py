"""Reject sustained hypervisor contention before replacing a running service."""
import sys
import time


def sample():
    with open("/proc/stat", encoding="ascii") as stats:
        fields = stats.readline().split()
    if len(fields) < 9 or fields[0] != "cpu":
        raise ValueError
    # guest and guest_nice are already included in user and nice.
    return tuple(map(int, fields[1:9]))


def check(read=sample, sleep=time.sleep):
    previous = read()
    high = 0
    for _ in range(3):
        sleep(1)
        current = read()
        total = sum(current) - sum(previous)
        stolen = current[7] - previous[7]
        if total <= 0 or not 0 <= stolen <= total:
            raise ValueError
        high += stolen * 2 >= total
        previous = current
    return high < 2


if __name__ == "__main__":
    try:
        if not check():
            sys.exit("Deployment deferred: CPU steal >= 50% in multiple samples")
    except (OSError, ValueError):
        sys.exit("Deployment deferred: unavailable CPU counters")
