"""Run on the relay via ssh. The only writable setting is the Railway TCP endpoint."""
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import time

CFG = Path('/etc/haproxy/haproxy.cfg')
SITE = 'api.birdbirdapi.com:30373'
SERVER = re.compile(r'(?m)^(    server railway )([^\s]+)(?= resolvers system_dns )')


def probe(endpoint):
    for path, expected in [('health', '200'), ('v1/models', '401')]:
        status = subprocess.check_output([
            'curl', '-q', '--noproxy', '*', '-sS', '--max-time', '15', '--connect-to',
            f'{SITE}:{endpoint}', '-o', '/dev/null', '-w', '%{http_code}', f'https://{SITE}/{path}'
        ], text=True)
        if status != expected:
            raise RuntimeError(f'{endpoint}/{path}: {status}, expected {expected}')


def live_target():
    with socket.socket(socket.AF_UNIX) as sock:
        sock.settimeout(3)
        sock.connect('/run/haproxy/admin.sock')
        sock.sendall(b'show servers state birdapi_long\n')
        with sock.makefile() as rows:
            next(rows)  # format version
            fields = next(rows).lstrip('# ').split()
            server, = [dict(zip(fields, row.split())) for row in rows if row.strip()]
    if server['srv_name'] != 'railway' or server['srv_op_state'] != '2' or server['srv_admin_state'] != '0':
        raise RuntimeError('Railway backend is not ready')
    return server['srv_fqdn'] + ':' + server['srv_port']


def install(config):
    with tempfile.NamedTemporaryFile(dir=CFG.parent, mode='w', delete=False) as tmp:
        tmp.write(config)
    try:
        subprocess.run(['haproxy', '-c', '-f', tmp.name], check=True)
        os.replace(tmp.name, CFG)
    finally:
        Path(tmp.name).unlink(missing_ok=True)
    subprocess.run(['systemctl', 'reload', 'haproxy'], check=True, timeout=30)


def verify(target):
    for _ in range(20):
        try:
            if live_target() == target:
                break
        except (OSError, RuntimeError):
            pass  # The new worker may still be opening its socket or resolving DNS.
        time.sleep(0.25)
    else:
        raise RuntimeError(f'HAProxy is not using {target}')
    probe('127.0.0.1:30373')
    print('verified', SITE, '->', target)


def run(action, target, expected=None):
    if not re.fullmatch(r'[a-z0-9-]+\.proxy\.rlwy\.net:[1-9][0-9]{0,4}', target) or int(target.split(':')[1]) > 65535:
        raise ValueError('invalid Railway proxy target')
    before = CFG.read_text()
    match, = SERVER.finditer(before)
    current = match[2]
    if current != live_target():
        raise RuntimeError('HAProxy configuration and running target differ')
    if current == target:
        return verify(target)
    if action != 'switch' or current != expected:
        raise RuntimeError(f'unexpected backend {current}, refusing change')
    probe(target)
    CFG.with_suffix('.cfg.previous').write_text(before)
    print('switching', current, '->', target, flush=True)
    try:
        install(before[:match.start(2)] + target + before[match.end(2):])
        verify(target)
    except BaseException:
        if CFG.read_text() != before:
            print('restoring', current, flush=True)
            install(before)
        raise


if __name__ == '__main__':
    import fcntl

    with open('/run/lock/birdapi-long.lock', 'a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        run(*sys.argv[1:])
