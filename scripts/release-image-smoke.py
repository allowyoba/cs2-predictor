#!/usr/bin/env python3
"""Exercise the release image and its predecessor against one isolated database."""

import argparse
from contextlib import contextmanager
import hashlib
import hmac
import json
from pathlib import Path
import subprocess
import time
import urllib.parse
import uuid

TOKEN = "100001:fixture-token"
WEBHOOK_SECRET = "local-release-smoke-secret"
USER_ID = 90123
FINISHED_POLL = "00000000-0000-0000-0000-000000000221"
OPEN_POLL = "00000000-0000-0000-0000-000000000222"

MOCK = """
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json

class API(BaseHTTPRequestHandler):
    def do_GET(self):
        self.do_POST()

    def do_POST(self):
        request = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        bot = {"id": 100001, "is_bot": True, "first_name": "Fixture", "username": "fixture_bot"}
        result = bot if self.path.endswith("/getMe") else True
        if self.path.endswith("/getChatMember"):
            lookup = json.loads(request)
            allowed = str(lookup.get("chat_id")) == "-90124" and str(lookup.get("user_id")) == "990052"
            result = {"status": "member" if allowed else "left"}
        if self.path.startswith("/scheduler/"):
            method = self.path.rsplit("/", 1)[-1]
            marker = {"getWebhookInfo": b"W", "setChatMenuButton": b"M",
                      "setMyCommands": b"C", "deleteMyCommands": b"D"}.get(method, b"X")
            with open("/tmp/lab-scheduler", "ab") as calls:
                calls.write(marker)
            if marker == b"W":
                result = {"url": "https://example.test", "allowed_updates": ["poll", "poll_answer"]}
        if self.path.endswith("/sendMessage") and self.headers.get_content_type() == "application/json":
            msg = json.loads(request)
            marker = {"990031": b"A", "990032": b"B"}.get(str(msg.get("chat_id")))
            if marker:
                text = msg.get("text", "")
                with open("/tmp/lab-status", "ab") as calls:
                    calls.write(marker if "PandaScore" in text and "🟢" in text else b"X")
                result = {"message_id": 990040}
        if self.path.endswith("/sendPoll"):
            if self.headers.get_content_type() == "multipart/form-data":
                from email.parser import BytesParser
                from email.policy import default
                header = "Content-Type: " + self.headers["Content-Type"] + chr(10) * 2
                message = BytesParser(policy=default).parsebytes(header.encode() + request)
                poll = {part.get_param("name", header="content-disposition"): part.get_payload(decode=True).decode()
                        for part in message.iter_parts() if part.get_filename() is None}
                poll["options"] = json.loads(poll["options"])
            else:
                poll = json.loads(request)
            destination = str(poll["chat_id"])
            marker = {"90123": b"L", "-90124": b"C", "-90125": b"R"}[destination]
            with open("/tmp/lab-polls", "ab") as calls:
                calls.write(marker)
            if marker == b"L":
                self.close_connection = True
                return
            recover = marker == b"R"
            for index, option in enumerate(poll["options"]):
                option["persistent_id"] = "choice-" + str(index)
            result = {"message_id": 992 if recover else 991, "poll": {
                "id": "lab-receipt" if recover else "lab-control", "options": poll["options"]}}
        body = json.dumps({"ok": True, "result": result}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass

ThreadingHTTPServer(("0.0.0.0", 8090), API).serve_forever()
"""

REQUESTS = """
import json
import sys
import urllib.request

request = urllib.request.Request(
    "http://bot:8080/api/miniapp/v1/me/results?period=all",
    headers={"Authorization": sys.argv[1]},
)
for _ in range(int(sys.argv[2])):
    with urllib.request.urlopen(request, timeout=8) as response:
        summary = json.load(response)["summary"]
        assert summary["points"] == 3 and summary["predictions"] == 2, summary
"""

PRESSURE_REQUESTS = """
import concurrent.futures
import json
import sys
import threading
import time
import urllib.request

read = urllib.request.Request(
    "http://bot:8080/api/miniapp/v1/me/results?period=all",
    headers={"Authorization": sys.argv[1]},
)
vote = urllib.request.Request(
    "http://bot:8080/telegram/webhook", data=sys.argv[3].encode(),
    headers={"X-Telegram-Bot-Api-Secret-Token": sys.argv[2], "Content-Type": "application/json"},
)
ready = urllib.request.Request("http://bot:8080/healthz/ready")
barrier = threading.Barrier(4, timeout=12)

def measure(template):
    times = []
    for index in range(64):
        req = urllib.request.Request(template.full_url, data=template.data, headers=template.headers)
        barrier.wait()
        # Leave room for the later replay checks in the default 40-request burst.
        if template is vote and index % 4:
            continue
        start = time.monotonic()
        with urllib.request.urlopen(req, timeout=8) as response:
            assert response.status == (204 if template is vote else 200)
            if template is read:
                summary = json.load(response)["summary"]
                assert summary["points"] == 3 and summary["predictions"] == 2
            else:
                response.read()
        times.append((time.monotonic() - start) * 1000)
    return times

with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
    first, second, deliveries, health = pool.map(measure, (read, read, vote, ready))
print(json.dumps([first + second, deliveries, health]))
"""


HISTORY_REQUESTS = """
import json
import sys
import urllib.parse
import urllib.request

def read(path, **params):
    request = urllib.request.Request(
        "http://bot:8080/api/miniapp/v1/me/" + path + "?" + urllib.parse.urlencode(params),
        headers={"Authorization": sys.argv[1]},
    )
    with urllib.request.urlopen(request, timeout=8) as response:
        return json.load(response)

first = read("history", limit=1)
assert first["count"] == 1 and first["entries"][0]["points"] == 2, first
second = read("history", limit=1, cursor=first["next_cursor"])
assert second["count"] == 1 and second["entries"][0]["points"] == 1, second
assert first["entries"][0]["played_at"] > second["entries"][0]["played_at"], (first, second)
assert first["entries"][0]["event_id"] == second["entries"][0]["event_id"], (first, second)
assert "next_cursor" not in second, second

selected = read("chats", game="CS2", chat=-90123)["chats"]
assert len(selected) == 1 and selected[0]["predictions"] == 2 and selected[0]["points"] == 3
assert read("chats", game="DOTA2", chat=-90123)["chats"] == []
"""

CALENDAR_REQUEST = """
import json
import sys
import urllib.request

request = urllib.request.Request(
    "http://bot:8080/api/miniapp/v1/me/schedule/ics",
    headers={"Authorization": sys.argv[1]},
)
with urllib.request.urlopen(request, timeout=8) as response:
    assert response.headers.get_content_type() == "text/calendar"
    lines = response.read().decode().splitlines()
    assert lines.count("BEGIN:VEVENT") == 1, lines
    parts = dict(line.split(":", 1) for line in lines if line.startswith(("UID:", "SEQUENCE:", "DTSTART:")))
    print(json.dumps(parts))
"""

FIXTURE = f"""
INSERT INTO telegram_chat(id,title) VALUES(-90123,'Audit fixture'),({USER_ID},'Fixture private chat');
INSERT INTO telegram_user(id,display_name) VALUES({USER_ID},'Fixture player');
INSERT INTO miniapp_access(user_id,status) VALUES({USER_ID},'GRANTED');
INSERT INTO tournament_event(id,game_id,provider_id,external_id,name,status)
SELECT '00000000-0000-0000-0000-000000000111', g.id, p.id, 'audit-series', 'Audit series', 'RUNNING'
FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
INSERT INTO chat_enabled_game(chat_id,game_id)
SELECT {USER_ID},id FROM game WHERE code='CS2' ON CONFLICT DO NOTHING;
INSERT INTO event_subscription(chat_id,event_id,subscribed_at)
VALUES ({USER_ID},'00000000-0000-0000-0000-000000000111',now());
INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,scheduled_at,first_score,second_score)
SELECT '00000000-0000-0000-0000-000000000121','00000000-0000-0000-0000-000000000111',id,
       'audit-finished','FINISHED','BEST_OF',3,now()-interval '1 hour',2,0
FROM data_provider WHERE code='PANDASCORE';
INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,scheduled_at)
SELECT '00000000-0000-0000-0000-000000000122','00000000-0000-0000-0000-000000000111',id,
       'audit-open','NOT_STARTED','BEST_OF',3,now()+interval '1 hour'
FROM data_provider WHERE code='PANDASCORE';
INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,scheduled_at,first_score,second_score)
SELECT '00000000-0000-0000-0000-000000000123','00000000-0000-0000-0000-000000000111',id,
       'audit-older','FINISHED','BEST_OF',3,now()-interval '3 hours',2,0
FROM data_provider WHERE code='PANDASCORE';
INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,telegram_poll_id,telegram_message_id,bot_managed_deadline) VALUES
  ('{FINISHED_POLL}',-90123,'00000000-0000-0000-0000-000000000121','CLOSED',now()-interval '1 hour','fixture-finished',1,true),
  ('{OPEN_POLL}',-90123,'00000000-0000-0000-0000-000000000122','OPEN',now()+interval '1 hour','fixture-open',2,true),
  ('00000000-0000-0000-0000-000000000223',-90123,'00000000-0000-0000-0000-000000000123','CLOSED',now()-interval '3 hours','fixture-older',3,true);
INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES
  ('{FINISHED_POLL}',0,2,0),('{OPEN_POLL}',0,2,0),('{OPEN_POLL}',1,2,1),('00000000-0000-0000-0000-000000000223',0,2,1);
INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES
  ('{FINISHED_POLL}',{USER_ID},0,now()-interval '2 hours'),
  ('00000000-0000-0000-0000-000000000223',{USER_ID},0,now()-interval '4 hours');
INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES
  ('{FINISHED_POLL}',{USER_ID},2,'EXACT_SCORE',now()),
  ('00000000-0000-0000-0000-000000000223',{USER_ID},1,'OUTCOME',now()-interval '2 hours');
"""


def baseline_fixture(versions):
    # Migration 111 backfills old settlements. Later releases write the award at settlement.
    column, value = (",exact_points", ",2") if 111 in versions else ("", "")
    return FIXTURE + f"""
INSERT INTO match_settlement(poll_id,result_hash,settled_at{column})
VALUES ('{FINISHED_POLL}','baseline-settlement',now(){value});
"""


class SmokeParser(argparse.ArgumentParser):
    def error(self, message):
        super().error("invalid smoke-test arguments, see --help")


@contextmanager
def stage(name):
    # Child output, command arguments and assertion values can contain private data.
    try:
        yield
    except Exception as error:
        if isinstance(error, subprocess.CalledProcessError):
            category = f"subprocess exit {error.returncode}"
        elif isinstance(error, (subprocess.TimeoutExpired, TimeoutError)):
            category = "timeout"
        elif isinstance(error, AssertionError):
            category = "unexpected result"
        elif isinstance(error, (ValueError, KeyError, TypeError)):
            category = "invalid response"
        elif isinstance(error, OSError):
            category = "system error"
        else:
            category = "unexpected error"
        raise SystemExit(f"Release validation failed during {name} ({category}).") from None


def docker(*args, data=None, check=True):
    return subprocess.run(
        ["docker", *args], input=data, capture_output=True, text=True, timeout=90, check=check
    )


def wait_for(*args):
    for _ in range(90):
        if docker(*args, check=False).returncode == 0:
            return
        time.sleep(0.5)
    raise TimeoutError


def init_data():
    params = {
        "auth_date": str(int(time.time())),
        "user": json.dumps({"id": USER_ID, "first_name": "Fixture", "language_code": "en"}),
    }
    message = "\n".join(f"{key}={value}" for key, value in sorted(params.items()))
    key = hmac.digest(b"WebAppData", TOKEN.encode(), hashlib.sha256)
    params["hash"] = hmac.new(key, message.encode(), hashlib.sha256).hexdigest()
    return "tma " + urllib.parse.urlencode(params)


def smoke(args):
    prefix = "cs2-smoke-" + uuid.uuid4().hex[:8]
    network, db, mock, bot = (f"{prefix}-{role}" for role in ("net", "db", "mock", "bot"))
    containers = []

    def start(name, alias, *options):
        docker("run", "-d", "--name", name, "--network", network, "--network-alias", alias, *options)
        containers.append(name)

    def stop(name):
        docker("stop", "-t", "5", name)
        docker("rm", "-v", name)
        containers.remove(name)

    def sql(statement):
        return docker("exec", "-i", db, "psql", "-XqAt", "-v", "ON_ERROR_STOP=1",
                      "-U", "fixture", "-d", "fixture", data=statement).stdout.strip()

    def schema_versions():
        applied = sql("SELECT version_id FROM goose_db_version WHERE is_applied AND version_id > 0;")
        return {int(version) for version in applied.splitlines()}

    def assert_schema(expected):
        applied = schema_versions()
        assert applied == expected, {
            "missing_migrations": sorted(expected - applied),
            "unexpected_migrations": sorted(applied - expected),
        }

    def check_award():
        assert sql(f"SELECT exact_points FROM match_settlement WHERE poll_id='{FINISHED_POLL}';") == "2"

    database_env = (
        "-e", "DATABASE_URL=postgresql://db:5432/fixture", "-e", "DATABASE_USER=fixture",
        "-e", "DATABASE_PASSWORD=fixture-password",
    )

    def launch(image, commit, role=None):
        name = bot if role in (None, "api") else f"{prefix}-{role}"
        integrations = () if role in ("worker", "maintenance", "intelligence", "data", "game", "media") else (
            "-e", f"TELEGRAM_BOT_TOKEN={TOKEN}", "-e", f"TELEGRAM_WEBHOOK_SECRET={WEBHOOK_SECRET}",
            "-e", "TELEGRAM_BASE_URL=http://mock:8090", "-e", "PANDASCORE_TOKEN=fixture-token",
            "-e", "PANDASCORE_BASE_URL=http://mock:8090", "-e", "VALVE_VRS_ENABLED=false",
        )
        if role in ("delivery", "scheduler"):
            integrations = ("-e", f"TELEGRAM_BOT_TOKEN={TOKEN}", "-e", "TELEGRAM_BASE_URL=http://mock:8090")
        credentials = () if role == "media" else database_env
        flags = ["--media"] if role in ("api", "delivery") else []
        start(name, "bot" if name == bot else role, *credentials, *integrations,
              "-e", "APP_SCHEDULING_ENABLED=false", image, *([role] if role else []), *flags)
        wait_for("exec", name, "curl", "-fsS", "--max-time", "2", "http://localhost:8080/healthz/ready")
        version = json.loads(docker("exec", name, "curl", "-fsS", "http://localhost:8080/version").stdout)
        assert version["commit"] == commit, version
        return name

    def requests(count):
        docker("exec", mock, "python", "-c", REQUESTS, init_data(), str(count))

    def pressure(payload):
        def throttled():
            stats = docker("exec", bot, "cat", "/sys/fs/cgroup/cpu.stat").stdout
            return int(dict(line.split() for line in stats.splitlines())["nr_throttled"])

        def limit():
            return docker("exec", bot, "cat", "/sys/fs/cgroup/cpu.max").stdout.split()

        assert limit()[0] == "max"
        for quota in ("0.10", None):
            if quota:
                docker("update", "--cpu-period", "100000", "--cpu-quota", "10000", bot)
                assert limit() == ["10000", "100000"]
                before = throttled()
            run = docker("exec", mock, "python", "-c", PRESSURE_REQUESTS, init_data(), WEBHOOK_SECRET, payload)
            samples = json.loads(run.stdout)
            assert [len(series) for series in samples] == [128, 16, 64]
            assert sql(f"SELECT count(*) FROM prediction_vote_revision WHERE poll_id='{OPEN_POLL}'") == "1"
            assert docker("inspect", "-f", "{{.RestartCount}}", bot).stdout.strip() == "0"
            if quota:
                periods = throttled() - before
                assert periods > 0
                print(f"CPU throttled periods: {periods}")
                docker("update", "--cpu-quota", "-1", bot)
                assert limit()[0] == "max"
            for label, series in zip(("results", "webhook", "ready"), samples):
                p95 = sorted(series)[len(series) * 95 // 100]
                print(f"CPU {quota or 'default'} {label}: n={len(series)} p95={p95:.1f}ms max={max(series):.1f}ms")

    migrations = Path(__file__).resolve().parents[1] / "internal/adapter/postgres/migrations"
    expected = {int(path.name.split("_", 1)[0]) for path in migrations.glob("[0-9]*_*.sql")}
    assert expected, f"No migrations found in {migrations}"

    def calendar():
        return json.loads(docker("exec", mock, "python", "-c", CALENDAR_REQUEST, init_data()).stdout)

    docker("network", "create", "--internal", network)
    try:
        with stage("service startup"):
            start(db, "db", "-e", "POSTGRES_DB=fixture", "-e", "POSTGRES_USER=fixture",
                  "-e", "POSTGRES_PASSWORD=fixture-password", "postgres:17-alpine")
            wait_for("exec", db, "pg_isready", "-h", "127.0.0.1", "-U", "fixture", "-d", "fixture")
            start(mock, "mock", "python:3.12-alpine", "python", "-c", MOCK)
        with stage("baseline migration"):
            launch(args.baseline, args.baseline_commit)
            baseline_versions = schema_versions()
            assert baseline_versions, "Baseline did not apply any migrations"
            sql(baseline_fixture(baseline_versions))
            if 111 in baseline_versions:
                check_award()
            requests(1)
            stop(bot)

        with stage("standalone migration"):
            docker("run", "--rm", "--network", network, *database_env, args.candidate, "migrate")
            assert_schema(expected)
            check_award()

        with stage("split roles"):
            media = launch(args.candidate, args.commit, "media")
            launch(args.candidate, args.commit, "api")
            sql("""
                INSERT INTO team(id,game_id,provider_id,external_id,name)
                SELECT gen_random_uuid(),game_id,provider_id,'fixture-'||n,'Team '||n
                FROM tournament_event CROSS JOIN generate_series(1,2) n WHERE external_id='audit-series';
                INSERT INTO match_team(match_id,position,team_id)
                SELECT '00000000-0000-0000-0000-000000000122',right(external_id,1)::int,id
                FROM team WHERE external_id IN ('fixture-1','fixture-2');
            """)
            card_url = "http://localhost:8080/api/miniapp/v1/matches/00000000-0000-0000-0000-000000000122/card"

            def render(query, expected_mime):
                mime = docker("exec", bot, "curl", "-fsS", "-o", "/dev/null", "-w", "%{content_type}",
                              card_url + query).stdout
                assert mime == expected_mime

            render("", "image/png")
            render("?motion=1", "image/gif")
            render("", "image/png")
            metrics = docker("exec", media, "curl", "-fsS", "http://localhost:8080/metrics").stdout
            assert 'media_render_requests_total{code="200"} 2' in metrics.splitlines()
            peers = [launch(args.candidate, args.commit, role) for role in ("worker", "delivery", "game", "scheduler", "maintenance", "intelligence", "data")]
            peers.append(media)
            requests(1)
            for peer in peers:
                for method, path in (("GET", "api/miniapp/v1/teams"), ("POST", "telegram/webhook")):
                    code = docker("exec", peer, "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}",
                                  "-X", method, f"http://localhost:8080/{path}").stdout
                    assert code == "404", (method, path, code)
            assert_schema(expected)
            stop(media)
            peers.remove(media)
            render("?lang=en", "image/png")
            for peer in [*peers, bot]:
                stop(peer)

        with stage("candidate migration"):
            launch(args.candidate, args.commit)
            assert_schema(expected)
            check_award()
        with stage("authenticated requests"):
            requests(args.requests)
        with stage("history"):
            docker("exec", mock, "python", "-c", HISTORY_REQUESTS, init_data())
        with stage("calendar"):
            before = calendar()
            sql("""UPDATE esport_match SET scheduled_at=scheduled_at+interval '1 hour', version=version+1
                   WHERE id='00000000-0000-0000-0000-000000000122';""")
            after = calendar()
            assert before["UID"] == after["UID"] == "00000000-0000-0000-0000-000000000122@cs2predictor", (before, after)
            assert before["DTSTART"] < after["DTSTART"] and int(after["SEQUENCE"]) == int(before["SEQUENCE"])+1, (before, after)
        if args.promote_replica:
            with stage("start isolated replica"):
                replica = prefix + "-replica"
                docker("exec", "-u", "postgres", db, "sh", "-ec",
                       """echo 'host replication fixture all scram-sha-256' >> "$PGDATA/pg_hba.conf" """)
                assert sql("SELECT pg_reload_conf()") == "t"
                start(replica, "standby", "--user", "postgres", "-e", "PGPASSWORD=fixture-password",
                      "postgres:17-alpine", "sh", "-ec",
                      f'chmod 700 "$PGDATA" && pg_basebackup -h {db} -U fixture -D "$PGDATA" -R -X stream -c fast && exec postgres -D "$PGDATA"')
                wait_for("exec", replica, "pg_isready", "-h", "127.0.0.1", "-U", "fixture", "-d", "fixture")

        with stage("webhook replay"):
            payload = json.dumps({"update_id": 1001, "poll_answer": {
                "poll_id": "fixture-open", "user": {"id": USER_ID, "first_name": "Fixture"}, "option_ids": [1],
            }})

            def replay(update=payload):
                docker("exec", bot, "curl", "-fsS", "--max-time", "8",
                       "-H", f"X-Telegram-Bot-Api-Secret-Token: {WEBHOOK_SECRET}", "-H", "Content-Type: application/json",
                       "--data", update, "http://localhost:8080/telegram/webhook")

            if args.cpu_pressure:
                with stage("concurrent CPU pressure and vote replay"):
                    pressure(payload)
            replay()
            replay()
            assert sql(f"SELECT count(*) FROM prediction_vote_revision WHERE poll_id='{OPEN_POLL}' AND option_index=1;") == "1"

        if args.promote_replica:
            with stage("replicated vote"):
                for _ in range(60):
                    vote = docker("exec", replica, "psql", "-XAt", "-U", "fixture", "-c",
                                  f"SELECT pg_is_in_recovery(),count(*) FROM prediction_vote_revision WHERE poll_id='{OPEN_POLL}'").stdout
                    if vote.strip() == "t|1":
                        break
                    time.sleep(0.5)
                else:
                    raise TimeoutError

            with stage("remove old writer and reject standby"):
                stop(db)
                docker("network", "disconnect", network, replica)
                docker("network", "connect", "--alias", "db", network, replica)
                db = replica
                assert sql("SELECT pg_is_in_recovery()") == "t"
                for endpoint, status in (("ready", "503"), ("live", "200")):
                    code = docker("exec", bot, "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}",
                                  f"http://localhost:8080/healthz/{endpoint}").stdout
                    assert code == status

            with stage("promote and replay without restarting"):
                assert sql("SELECT pg_promote(true,30)") == "t"
                wait_for("exec", bot, "curl", "-fsS", "--max-time", "5", "http://localhost:8080/healthz/ready")
                assert docker("inspect", "-f", "{{.RestartCount}}", bot).stdout.strip() == "0"
                replay()
                assert sql(f"SELECT count(*) FROM prediction_vote_revision WHERE poll_id='{OPEN_POLL}'") == "1"
                check_award()
                requests(1)
                change = json.loads(payload)
                change["update_id"] += 1
                change["poll_answer"]["option_ids"] = [0]
                replay(json.dumps(change))
                replay()
                assert sql(f"SELECT count(*) FROM prediction_vote_revision WHERE poll_id='{OPEN_POLL}'") == "2"
                assert sql(f"SELECT option_index FROM prediction_vote WHERE poll_id='{OPEN_POLL}' AND user_id={USER_ID}") == "0"
                print("Replica promotion, readiness, replay and revote passed.")

        with stage("stop candidate"):
            stop(bot)

        with stage("rollback"):
            launch(args.baseline, args.baseline_commit)
            assert_schema(expected)
            check_award()
            requests(1)
            expected_vote = "0" if args.promote_replica else "1"
            assert sql(f"SELECT option_index FROM prediction_vote WHERE poll_id='{OPEN_POLL}' AND user_id={USER_ID};") == expected_vote
        print(f"Schema {max(baseline_versions)} → {max(expected)}; "
              f"{args.requests} authenticated requests, history pagination, calendar revisions, webhook deduplication and application rollback passed.")
    finally:
        for name in reversed(containers):
            docker("stop", "-t", "5", name, check=False)
            docker("rm", "-v", name, check=False)
        docker("network", "rm", network, check=False)


if __name__ == "__main__":
    parser = SmokeParser(description=__doc__)
    parser.add_argument("--baseline", required=True, help="published predecessor image or local equivalent")
    parser.add_argument("--baseline-commit", required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--commit", required=True, help="expected candidate commit reported by /version")
    parser.add_argument("--promote-replica", action="store_true", help="promote a disposable streaming standby before rollback")
    parser.add_argument("--cpu-pressure", action="store_true", help="compare concurrent traffic with a 0.1 CPU limit on cgroup v2")
    parser.add_argument("--requests", type=int, default=600)
    with stage("environment setup or cleanup"):
        smoke(parser.parse_args())
