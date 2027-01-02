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
    high = []
    for _ in range(15):
        sleep(1)
        current = read()
        total = sum(current) - sum(previous)
        stolen = current[7] - previous[7]
        if total <= 0 or not 0 <= stolen <= total:
            raise ValueError
        high.append(stolen * 2 >= total)
        if sum(high[-3:]) >= 2 or sum(high) >= 5:
            return False
        previous = current
    return True


def ready(wait, probe=check, sleep=time.sleep):
    if probe():
        return True
    if not wait:
        return False

    # After contention, require two adjacent passing windows before taking the lock.
    for delay in (15, 30, 60):
        sleep(delay)
        if probe() and probe():
            return True
    return False


if __name__ == "__main__":
    if sys.argv[1:] not in ([], ["--wait"]):
        sys.exit("Invalid CPU probe arguments")
    try:
        if not ready(wait=bool(sys.argv[1:])):
            sys.exit("Deployment deferred: CPU steal >= 50% in multiple samples")
    except (OSError, ValueError):
        sys.exit("Deployment deferred: unavailable CPU counters")
