"""Phase D2: switch the HK relay to the new caddy-long. DNS never changes here."""
import argparse

from lib import CFG, http, load, log, tcp_proxies
from long_entry import public_url, relay

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--check', action='store_true', help='only verify the current (old) service before D1')
args = parser.parse_args()
le = CFG['long_entry']
url = public_url(le)
services = load('map.json')['svc'][le['service']]
old = tcp_proxies('old', services['old'])
if args.check:
    relay(le, old)
else:
    relay(le, tcp_proxies('new', services['new']), previous=old)

for path, expected in [('health', 200), ('v1/models', 401)]:
    status, _, _ = http('GET', f'{url}/{path}', timeout=20)
    log(url, path, status)
    if status != expected:
        raise SystemExit('public check failed, inspect the relay before continuing')
log('long-task URL unchanged:', url)
