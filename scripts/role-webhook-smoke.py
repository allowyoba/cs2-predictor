"""Exercise synthetic interactions and votes inside the isolated roles network."""
from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPConnection
import json
import socket
import sys
import threading
import time

scenario = sys.argv[2] if len(sys.argv) > 2 else "pending"
update, poll, choice = {
    "batch": (991000, None, {}),
    "odds": (990050, None, {}),
    "status": (990030, None, {}),
    "limited": (990020, None, {}),
    "pending": (990010, "lab-pending", {"option_ids": [1]}),
    "receipt": (990012, "lab-receipt", {"option_persistent_ids": ["choice-2"]}),
    "revote": (990014, "lab-receipt", {"option_persistent_ids": ["choice-0"]}),
    "late": (990013, "lab-receipt", {"option_persistent_ids": ["choice-3"]}),
    "withdraw": (990015, "lab-receipt", {"option_ids": []}),
}[scenario]
payload = json.dumps({"update_id": update, "poll_answer": {
    "poll_id": poll, "user": {"id": 990011, "first_name": "Fixture"}, **choice,
}})
if scenario == "odds":
    payload = json.dumps({"update_id": update, "callback_query": {
        "id": "fixture-odds", "from": {"id": 990052, "first_name": "Fixture"},
        "data": f"odds:vote:{sys.argv[3]}:1",
        "message": {"message_id": 991, "chat": {"id": -90124, "type": "group"}},
    }})
hosts = sorted(set(socket.gethostbyname_ex("api")[2]))
if len(hosts) != int(sys.argv[1]):
    raise RuntimeError("unexpected number of API endpoints")
barrier = threading.Barrier(len(hosts))


def send(host, body=payload):
    conn = HTTPConnection(host, 8080, timeout=10)
    try:
        conn.connect()
        if scenario != "batch":
            barrier.wait(timeout=10)
        if scenario in ("limited", "status"):
            actor = 990031 + hosts.index(host) if scenario == "status" else 990011
            body = json.dumps({"update_id": update + hosts.index(host), "message": {
                "message_id": update, "chat": {"id": actor, "type": "private"},
                "from": {"id": actor, "first_name": "Fixture"},
                "text": "/provider_status" if scenario == "status" else "/help",
            }})
        conn.request("POST", "/telegram/webhook", body=body, headers={
            "X-Telegram-Bot-Api-Secret-Token": "local-release-smoke-secret",
            "Content-Type": "application/json",
        })
        return conn.getresponse().status
    finally:
        conn.close()


def footprint(phase):
    roles = ["api", "game", "worker", "delivery", "data", "maintenance"]
    if phase != 2:
        roles.extend(["scheduler", "intelligence"])
    totals = {"process_resident_memory_bytes": 0, "database_pool_connections": 0,
              "database_pool_empty_acquire_wait_seconds_total": 0}
    for role in roles:
        conn = HTTPConnection(role, 8080, timeout=5)
        try:
            conn.request("GET", "/metrics")
            response = conn.getresponse()
            if response.status != 200:
                raise RuntimeError("metrics unavailable")
            metrics = {}
            for line in response.read().decode().splitlines():
                parts = line.split()
                if len(parts) == 2 and parts[0] in totals:
                    metrics[parts[0]] = float(parts[1])
            for key in totals:
                totals[key] += metrics[key]
        finally:
            conn.close()
    return totals


if scenario == "batch":
    phase = int(sys.argv[3])

    def vote(index):
        actor = update + phase * 100 + index
        body = json.dumps({"update_id": actor, "poll_answer": {
            "poll_id": f"lab-load-{phase}", "user": {"id": actor, "first_name": "Fixture"},
            "option_ids": [index % 2],
        }})
        start = time.monotonic()
        if send(hosts[index % len(hosts)], body) != 204:
            raise RuntimeError("batch vote rejected")
        return (time.monotonic() - start) * 1000

    before = footprint(phase)
    with ThreadPoolExecutor(max_workers=4) as executor:
        durations = sorted(executor.map(vote, range(32)))
    after = footprint(phase)
    wait = "database_pool_empty_acquire_wait_seconds_total"
    print(f"rss_mib={after['process_resident_memory_bytes'] / 2**20:.1f} "
          f"connections={after['database_pool_connections']:.0f} "
          f"pool_wait_ms={(after[wait] - before[wait]) * 1000:.1f}")
    print(f"requests=32 p95_ms={durations[30]:.1f} max_ms={durations[-1]:.1f}")
else:
    with ThreadPoolExecutor(max_workers=len(hosts)) as executor:
        codes = list(executor.map(send, hosts))
    if any(code != 204 for code in codes):
        raise RuntimeError(f"unexpected webhook responses {codes}")
