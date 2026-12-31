"""Replay a synthetic early vote inside the isolated roles network."""
from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPConnection
import json
import socket
import sys
import threading

payload = json.dumps({"update_id": 990010, "poll_answer": {
    "poll_id": "lab-pending", "user": {"id": 990011, "first_name": "Fixture"},
    "option_ids": [1],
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
        conn.request("POST", "/telegram/webhook", body=payload, headers={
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
