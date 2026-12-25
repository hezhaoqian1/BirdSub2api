"""HK relay monitoring. No third-party packages. Never store webhook URLs in state."""

import argparse
import concurrent.futures
import datetime as dt
import http.client
import json
import os
import shutil
import time
from pathlib import Path

CST = dt.timezone(dt.timedelta(hours=8))
COIN = ("api.birdapi.ai", "birdapi.ai", "hk.birdapi.ai")
LONG = "api.birdbirdapi.com:30373"
LONG_443 = "api.birdbirdapi.com"
PULSE = "/.well-known/hk-monitor-pulse"
DAY = 86400
GIB = 1024**3
# Plan limits come from host.env. HK_QUOTA_GIB=0 means unlimited traffic.
PEAK = float(os.environ.get("HK_PEAK_MBPS", "30"))
QUOTA = float(os.environ.get("HK_QUOTA_GIB", "2048"))


def atomic(path, data):
    temp = path.with_suffix(".tmp")
    temp.write_text(data, encoding="utf8")
    temp.replace(path)


def incident(state, name, level, detail, now, lines):
    old = state.get(name, {})
    previous = old.get("level", 0)
    if level == previous:
        return
    if not level:
        state.pop(name, None)
        lines.append(f"恢复 · {name} {detail}")
        return
    label = "严重" if level >= 2 else "预警"
    lines.append(f"{label} · {name} {detail}")
    state[name] = {"level": level, "sent": now}


def sustained(state, name, high, low, seconds, clear, now, lines, detail):
    active = name in state
    start = name + "_since"
    if not (low if active else high):
        state.pop(start, None)
        return
    if now - state.setdefault(start, now) >= (clear if active else seconds):
        incident(state, name, int(not active), detail, now, lines)
        state.pop(start, None)


def sample(state, now, boot, tx, disk, expiry):
    lines = []
    prev = state.get("sample", {})
    elapsed = now - prev.get("at", now)
    same = boot == prev.get("boot") and tx >= prev.get("tx", 0)
    delta = tx - prev["tx"] if same else tx
    state["sample"] = {"at": now, "boot": boot, "tx": tx}
    if not same or not 0 < elapsed < 150:
        for key in ("出站带宽_since", "磁盘_since"):
            state.pop(key, None)
    else:
        mbps = 8 * delta / elapsed / 1e6
        sustained(
            state,
            "出站带宽",
            mbps >= PEAK * 0.8,
            mbps < PEAK * 0.7,
            300,
            600,
            now,
            lines,
            f"{mbps:.1f} / {PEAK:.0f} Mbps，检查大文件和请求延迟",
        )
    sustained(
        state, "磁盘", disk >= 0.85, disk < 0.80, 900, 300, now, lines, f"根分区 {disk:.0%}，检查日志占用"
    )
    # A rolling upper estimate avoids guessing the provider's billing reset time.
    hour = now // 3600
    history = state.setdefault("hours", {})
    history[str(hour)] = history.get(str(hour), 0) + delta
    for key in list(history):
        if int(key) < hour - 31 * 24:
            del history[key]
    used = sum(history.values()) / GIB
    ratio = used / QUOTA if QUOTA else 0
    incident(
        state,
        "流量估算",
        2 if ratio >= 0.95 else int(ratio >= 0.85),
        f"近 31 天出站约 {used:.1f} / {QUOTA:.0f} GiB，请核对腾讯云流量包",
        now,
        lines,
    )
    # Exclude the partial first hour and only evaluate completed hours.
    if hour != state.get("checked_hour") and hour - state.setdefault("start_hour", hour) >= 25:
        state["checked_hour"] = hour
        used_day = sum(history.get(str(i), 0) for i in range(hour - 24, hour)) / GIB
        state["over"] = min(2, state.get("over", 0) + 1) if QUOTA and used_day * 31 > QUOTA else 0
        incident(
            state,
            "出站趋势",
            int(state["over"] == 2),
            f"过去 24 小时约 {used_day:.1f} GiB，31 天日均预算 {QUOTA / 31:.1f} GiB",
            now,
            lines,
        )
    today = dt.datetime.fromtimestamp(now, CST).date()
    left = (dt.date.fromisoformat(expiry) - today).days
    incident(
        state,
        "主机续费",
        2 if left <= 3 else int(left <= 14),
        f"登记到期日 {expiry}，请核对腾讯云续费和监控配置",
        now,
        lines,
    )
    return lines


CODES = {
    "出站带宽": "bandwidth",
    "磁盘": "disk",
    "出站趋势": "trend",
    "流量估算": "traffic",
    "主机续费": "renewal",
}


def public_state(state, now):
    return {"at": now, "levels": {code: state.get(name, {}).get("level", 0) for name, code in CODES.items()}}


def probe(host, path="/health"):
    conn = http.client.HTTPSConnection(host, timeout=10)
    try:
        conn.request("GET", path)
        res = conn.getresponse()
        payload = res.read(4097)
        if res.status != 200 or len(payload) > 4096:
            return False
        data = json.loads(payload)
        if path == PULSE:
            levels = data["levels"]
            return (
                type(data["at"]) is int
                and -120 <= time.time() - data["at"] <= 600
                and isinstance(levels, dict)
                and set(levels) == set(CODES.values())
                and all(
                    type(v) is int and 0 <= v <= (2 if k in ("traffic", "renewal") else 1)
                    for k, v in levels.items()
                )
            )
        return data.get("status") == "ok" and (host not in COIN or data.get("service") == "coincoin-proxy")
    except (OSError, ValueError, KeyError, TypeError, AttributeError, http.client.HTTPException):
        return False
    finally:
        conn.close()


def external():
    targets = [(host, "/health") for host in (*COIN, LONG, LONG_443)] + [(COIN[2], PULSE)]
    for attempt in range(2):
        with concurrent.futures.ThreadPoolExecutor(6) as pool:
            results = list(pool.map(lambda t: probe(*t), targets))
        targets = [t for t, ok in zip(targets, results) if not ok]
        if not targets:
            print("HK entry points and heartbeat healthy")
            return
        if not attempt:
            time.sleep(30)
    raise SystemExit("Failed twice: " + ", ".join(h + p for h, p in targets))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("host", "external"))
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    if args.mode == "external":
        external()
        return
    path = Path("/var/lib/hk-monitor/state.json")
    state = json.loads(path.read_text(encoding="utf8")) if path.exists() else {}
    now = int(time.time())
    boot = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    tx = int(Path("/sys/class/net/eth0/statistics/tx_bytes").read_text())
    disk = shutil.disk_usage("/")
    lines = sample(state, now, boot, tx, disk.used / disk.total, os.environ["HK_EXPIRY"])
    for line in lines:
        print(line)
    if not args.dry_run:
        atomic(path, json.dumps(state, ensure_ascii=False))
        atomic(Path("/run/hk-pulse/pulse"), json.dumps(public_state(state, now)))


if __name__ == "__main__":
    main()
