"""Copy the gateway Redis RDB over two SSH connections. CLI use is a read-only rehearsal."""

import hashlib
import os
import re
import shlex
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor
from lib import CFG, RAILWAY_CLI, SLEEP_CMD, deployments, env_config, ids, load, log, ssh, token


def session(side):
    key = os.path.expanduser(CFG["ssh_identity"][side])
    env = dict(os.environ, RAILWAY_API_TOKEN=token(side))
    for name in ("RAILWAY_TOKEN", "OLD_RAILWAY_TOKEN", "NEW_RAILWAY_TOKEN"):
        env.pop(name, None)
    block = subprocess.check_output(
        [
            RAILWAY_CLI,
            "ssh",
            "config",
            "-p",
            ids(side)[0],
            "-s",
            CFG["gateway"]["redis"],
            "-e",
            CFG.get("env_name", "production"),
            "-i",
            key,
            "--dry-run",
        ],
        env=env,
        text=True,
        encoding="utf8",
        stderr=subprocess.DEVNULL,
        timeout=30,
    )
    host = re.search(r"HostName (\S+)", block)[1]
    user = re.search(r"User (\S+)", block)[1]
    if host != "ssh.railway.com":
        raise RuntimeError("unexpected Railway SSH host")
    return [
        "ssh",
        "-T",
        "-o",
        "BatchMode=yes",
        "-o",
        "IdentitiesOnly=yes",
        "-o",
        "StrictHostKeyChecking=yes",
        "-o",
        "ServerAliveInterval=20",
        "-i",
        key,
        "-l",
        user,
        host,
    ]


def check_target():
    if ids("old")[0] == ids("new")[0]:
        raise RuntimeError("Redis source and target must be different")
    result = ssh(
        "new",
        CFG["gateway"]["redis"],
        """export REDISCLI_AUTH="$REDIS_PASSWORD"
redis-cli INFO replication | grep -q 'role:master'
redis-cli INFO keyspace | grep -q '^db' && exit 1
redis-cli DBSIZE""",
    )
    if result.strip() != "0":
        raise RuntimeError("Redis target not empty")


def run(flags, script, payload=None, timeout=150):
    cmd = "bash -ce " + shlex.quote("set -o pipefail\n" + script)
    r = subprocess.run([*flags, cmd], input=payload, capture_output=True, timeout=timeout)
    if r.returncode:
        raise RuntimeError(f"Redis SSH exit {r.returncode}")
    return r.stdout


def snapshot(apply=False):
    check_target()
    with ThreadPoolExecutor(2) as pool:
        old, new = pool.map(session, ["old", "new"])
    if apply:
        m = load("map.json")["svc"][CFG["gateway"]["service"]]
        if any(i["status"] == "RUNNING" for d in deployments("old", m["old"], 4) for i in d["instances"]):
            raise RuntimeError("old gateway is still running")
        if env_config("new")["services"][m["new"]]["deploy"].get("startCommand") != SLEEP_CMD:
            raise RuntimeError("target gateway not sleeping")
    t = time.monotonic()
    log("Redis encrypted snapshot", apply)
    data = run(
        old,
        '''umask 077
export REDISCLI_AUTH="$REDIS_PASSWORD"
redis-cli --raw INFO replication | grep -q 'role:master'
tmp=$(mktemp -d /tmp/bird-rdb.XXXXXXXX)
trap 'rm -f "$tmp/snapshot.rdb"; rmdir "$tmp"' EXIT
redis-cli --rdb "$tmp/snapshot.rdb" > /dev/null
redis-check-rdb "$tmp/snapshot.rdb" > /dev/null
cat "$tmp/snapshot.rdb"''',
    )
    if not data.startswith(b"REDIS00") or len(data) < 100:
        raise RuntimeError("invalid Redis snapshot")
    log("Redis snapshot bytes", len(data), "read sec", round(time.monotonic() - t, 1))
    upload = """umask 077
export REDISCLI_AUTH="$REDIS_PASSWORD"
tmp=$(mktemp -d /tmp/bird-restore.XXXXXXXX)
trap 'rm -f "$tmp/dump.rdb" "$tmp/cache.log" "$tmp/pid"; rmdir "$tmp"' EXIT
cd "$tmp"
cat > dump.rdb
echo "%s  dump.rdb" | sha256sum -c -
redis-check-rdb dump.rdb > /dev/null
redis-server --bind 127.0.0.1 --port 16379 --save "" --appendonly no --protected-mode yes --daemonize yes --pidfile "$tmp/pid" --logfile "$tmp/cache.log" --dir "$tmp" --dbfilename dump.rdb --repl-diskless-sync-delay 0
trap 'env -u REDISCLI_AUTH redis-cli -p 16379 shutdown nosave >/dev/null; rm -f "$tmp/dump.rdb" "$tmp/cache.log" "$tmp/pid"; rmdir "$tmp"' EXIT
sleep 1
count=$(env -u REDISCLI_AUTH redis-cli -p 16379 --raw DBSIZE)
echo "Verified $count keys in isolated RDB"
test "$count" -gt 0
""" % hashlib.sha256(data).hexdigest()
    if apply:
        upload += """test "$(redis-cli DBSIZE)" = 0
test "$(redis-cli REPLICAOF 127.0.0.1 16379)" = OK
for i in $(seq 1 30); do
 if redis-cli INFO replication | grep -q 'master_link_status:up' && test "$(redis-cli DBSIZE)" -gt 0; then break; fi
 sleep 1
done
redis-cli INFO replication | grep -q 'master_link_status:up'
test "$(redis-cli REPLICAOF NO ONE)" = OK
redis-cli INFO replication | grep 'role:master'
test "$(redis-cli DBSIZE)" -ge "$(( count * 95 / 100 ))"
test "$(redis-cli SAVE)" = OK
redis-cli DBSIZE
"""
    log(
        "new Redis result",
        run(new, upload, data).decode().strip(),
        "total seconds",
        round(time.monotonic() - t, 1),
    )


if __name__ == "__main__":
    snapshot()
