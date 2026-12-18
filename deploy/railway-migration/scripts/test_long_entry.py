"""Offline tests. Never contact Railway, the production relay or Cloudflare."""
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import long_entry

sys.path.insert(0, str(long_entry.REMOTE.parent))
import switch

OLD = 'old.proxy.rlwy.net:43210'
NEW = 'new.proxy.rlwy.net:12345'


class LongEntryTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.cfg = Path(tmp.name) / 'haproxy.cfg'
        self.original = long_entry.REMOTE.with_name('haproxy.cfg.in').read_text().replace('@RAILWAY_TCP@', OLD)
        self.cfg.write_text(self.original)
        self.enter_patch(patch.object(switch, 'CFG', self.cfg))
        self.enter_patch(patch.object(switch, 'live_target', return_value=OLD))
        self.probe = self.enter_patch(patch.object(switch, 'probe'))
        self.install = self.enter_patch(patch.object(switch, 'install', side_effect=self.cfg.write_text))

    def enter_patch(self, p):
        self.addCleanup(p.stop)
        return p.start()

    def test_select_only_tls_proxy(self):
        tcp = {'applicationPort': 8443, 'domain': 'new.proxy.rlwy.net', 'proxyPort': 12345}
        self.assertEqual(long_entry.endpoint([dict(tcp, applicationPort=80), tcp]), NEW)
        for bad in [[], [tcp, tcp], [dict(tcp, domain='api.birdbirdapi.com')], [dict(tcp, proxyPort=65536)]]:
            with self.assertRaises(ValueError):
                long_entry.endpoint(bad)

    def test_read_only_and_retry(self):
        switch.run('check', OLD)
        switch.run('switch', OLD, NEW)
        self.install.assert_not_called()

    def test_refuse_unexpected_target(self):
        with self.assertRaises(RuntimeError):
            switch.run('switch', NEW, 'other.proxy.rlwy.net:9999')
        with self.assertRaises(RuntimeError):
            switch.run('check', NEW)
        self.install.assert_not_called()

    def test_preflight_failure_preserves_config(self):
        self.probe.side_effect = RuntimeError('TLS failed')
        with self.assertRaisesRegex(RuntimeError, 'TLS failed'):
            switch.run('switch', NEW, OLD)
        self.install.assert_not_called()

    def test_only_railway_endpoint_changes(self):
        switch.live_target.side_effect = [OLD, NEW]
        switch.run('switch', NEW, OLD)
        self.assertEqual(self.cfg.read_text(), self.original.replace(OLD, NEW))
        self.assertIn('bind 0.0.0.0:30373', self.cfg.read_text())
        self.assertEqual(self.cfg.with_suffix('.cfg.previous').read_text(), self.original)

    def test_bad_health_after_reload_restores_config(self):
        switch.live_target.side_effect = [OLD, NEW]
        self.probe.side_effect = [None, RuntimeError('HTTP 502')]
        with self.assertRaisesRegex(RuntimeError, 'HTTP 502'):
            switch.run('switch', NEW, OLD)
        self.assertEqual(self.cfg.read_text(), self.original)
        self.assertEqual(self.install.call_count, 2)


if __name__ == '__main__':
    unittest.main()
