"""Exercise synthetic interactions and votes inside the isolated roles network."""
from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPConnection
import json
import socket
import sys
import threading

scenario = sys.argv[2] if len(sys.argv) > 2 else "pending"
update, poll, choice = {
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


def send(host):
    conn = HTTPConnection(host, 8080, timeout=10)
    try:
        conn.connect()
        barrier.wait(timeout=10)
        body = payload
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


with ThreadPoolExecutor(max_workers=len(hosts)) as executor:
    codes = list(executor.map(send, hosts))
if any(code != 204 for code in codes):
    raise RuntimeError(f"unexpected webhook responses {codes}")
