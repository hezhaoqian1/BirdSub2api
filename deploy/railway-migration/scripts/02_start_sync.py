"""Phase B (cont.): start data sync that 01 does not start by itself.
- Gateway Redis is transferred via SSH during D1, after stopping writers.
- each app MySQL -> background precopy (nohup) from the old MySQL's TCP proxy
- replay the old MySQL's SET PERSIST variables (a logical dump does not carry them; 10-29 max_connections)
The new Postgres streams on its own (boot script)."""
from lib import *

inv = load('inventory.json')
M = load('map.json')

log('Redis: deferred until the old gateway is stopped. Run redis_snapshot.py for a dry run.')

pre = load('precopy.json', {})
for key, app in CFG['apps'].items():
    db = app['mysql']
    t = inv['services'][db]['tcp_proxies'][0]
    out = ssh('new', db, f'echo {b64(script("mysql_precopy.sh"))} | base64 -d > /tmp/precopy.sh\n'
              'rm -f /tmp/precopy.done\n'
              f'nohup bash /tmp/precopy.sh {t["domain"]} {t["proxyPort"]} > /tmp/precopy.log 2>&1 < /dev/null &\n'
              'sleep 5; cat /tmp/precopy.t0')
    pre[db] = {'t0_utc': out.splitlines()[-1].strip(), 'src': [t['domain'], t['proxyPort']]}
    log(f'mysql {db}: precopy started, snapshot t0 (UTC) = {pre[db]["t0_utc"]}')
    persisted = {k: v for k, v in inv['services'][db].get('mysql_params', {}).get('persisted', {}).items() if k != 'server_id'}
    if persisted:
        sets = '; '.join(f"SET PERSIST {k}='{v}'" if not v.isdigit() else f'SET PERSIST {k}={v}' for k, v in persisted.items())
        log(f'mysql {db}: replay {persisted} ->', ssh('new', db, f'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot -e "{sets}" && echo ok'))
save('precopy.json', pre)
log('next: python -X utf8 scripts/03_status.py  (repeat until Postgres is streaming)')
