import datetime as dt
import json
import unittest
from unittest.mock import patch

import monitor as m

NOW = int(dt.datetime(2026, 12, 19, 1, tzinfo=m.CST).timestamp())


class Host(unittest.TestCase):
    def setUp(self):
        self.state = {}

    def tick(self, offset, tx=0, boot="a", disk=0.2, expiry="2027-12-18"):
        return m.sample(self.state, NOW + offset, boot, tx, disk, expiry)

    def test_bandwidth_dedup_and_recovery(self):
        notifications = [self.tick(i * 60, 180_000_000 * i) for i in range(12)]
        self.assertEqual([i for i, a in enumerate(notifications) if a], [6])
        for i in range(12, 22):
            self.assertFalse(self.tick(i * 60, 180_000_000 * 11))
        self.assertIn("恢复", self.tick(22 * 60, 180_000_000 * 11)[0])

    def test_gap_breaks_continuous_pressure(self):
        for i in range(5):
            self.tick(i * 60, 180_000_000 * i)
        self.assertFalse(self.tick(600, 180_000_000 * 10))
        self.assertFalse(self.tick(660, 180_000_000 * 11))

    def test_disk_and_renewal(self):
        for i in range(15):
            self.assertFalse(self.tick(i * 60, disk=0.9))
        self.assertIn("磁盘", self.tick(900, disk=0.9)[0])
        self.assertIn("续费", self.tick(960, expiry="2027-01-02")[0])
        self.assertFalse(self.tick(1020, expiry="2027-01-02"))
        self.assertIn("严重", self.tick(1080, expiry="2026-12-22")[0])

    def test_counters_rolling_and_reboot(self):
        self.assertIn("预警", self.tick(0, 1800 * m.GIB)[0])
        self.assertFalse(self.tick(60, 1800 * m.GIB))
        self.assertIn("严重", self.tick(120, 150 * m.GIB, "b")[0])
        self.assertEqual(sum(self.state["hours"].values()), 1950 * m.GIB)
        self.assertIn("恢复", self.tick(32 * m.DAY, 150 * m.GIB, "b")[0])

    def test_daily_trend_requires_complete_window_and_two_high_hours(self):
        for i in range(26):
            self.assertFalse(self.tick(i * 3600, i * 3 * m.GIB))
        self.assertIn("趋势", self.tick(26 * 3600, 78 * m.GIB)[0])

    @patch.object(m, "PEAK", 200.0)
    def test_peak_follows_plan(self):
        for i in range(12):  # 100 Mbps is quiet on a 200 Mbps plan
            self.assertFalse(self.tick(i * 60, 750_000_000 * i))
        base = 750_000_000 * 11
        alerts = [self.tick((11 + i) * 60, base + 1_200_000_000 * i) for i in range(1, 8)]
        self.assertEqual([i for i, a in enumerate(alerts, 1) if a], [6])
        self.assertIn("/ 200 Mbps", alerts[5][0])

    @patch.object(m, "QUOTA", 0.0)
    def test_unlimited_plan_has_no_traffic_alerts(self):
        for i in range(30):
            self.assertFalse(self.tick(i * 3600, i * 200 * m.GIB))
        levels = m.public_state(self.state, NOW)["levels"]
        self.assertEqual((levels["traffic"], levels["trend"]), (0, 0))


class Public(unittest.TestCase):
    def test_only_levels_public(self):
        out = m.public_state({"boot": "hidden", "hours": {"1": 99999}, "磁盘": {"level": 1}}, NOW)
        self.assertEqual(set(out), {"at", "levels"})
        self.assertEqual(out["levels"], {"disk": 1, "bandwidth": 0, "renewal": 0, "trend": 0, "traffic": 0})

    @patch("monitor.http.client.HTTPSConnection")
    def test_wrong_service_and_stale_heartbeat(self, client):
        res = client.return_value.getresponse.return_value
        res.status = 200
        res.read.return_value = b'{"status":"ok"}'
        self.assertFalse(m.probe(m.COIN[0]))
        self.assertTrue(m.probe(m.LONG))
        res.read.return_value = b'{"at":1}'
        self.assertFalse(m.probe(m.COIN[2], m.PULSE))

    @patch("monitor.time.time", return_value=NOW)
    @patch("monitor.http.client.HTTPSConnection")
    def test_pulse_values(self, client, clock):
        res = client.return_value.getresponse.return_value
        res.status = 200
        pulse = m.public_state({}, NOW)
        for value in (0, 1, 2, None, False, -1):
            pulse["levels"]["disk"] = value
            res.read.return_value = json.dumps(pulse).encode()
            self.assertEqual(m.probe(m.COIN[2], m.PULSE), type(value) is int and value in (0, 1))

    @patch("monitor.time.sleep")
    @patch("monitor.probe")
    def test_external_retries_failed_only(self, probe, sleep):
        probe.side_effect = lambda h, p: h != m.LONG
        with self.assertRaises(SystemExit):
            m.external()
        self.assertEqual(probe.call_count, 7)
        sleep.assert_called_once_with(30)
