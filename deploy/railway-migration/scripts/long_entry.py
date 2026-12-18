"""Fixed public URL and host-key-pinned SSH to the TCP relay."""
from ipaddress import IPv4Address
from pathlib import Path
import re
import socket
import subprocess


REMOTE = Path(__file__).resolve().parents[2] / 'hk-long-entry' / 'switch.py'


def endpoint(proxies):
    matches = [p for p in proxies if int(p['applicationPort']) == 8443]
    if len(matches) != 1:
        raise ValueError('expected one caddy-long proxy for 8443')
    host = matches[0]['domain']
    port = int(matches[0]['proxyPort'])
    if not re.fullmatch(r'[a-z0-9-]+\.proxy\.rlwy\.net', host) or not 1 <= port <= 65535:
        raise ValueError('invalid Railway proxy')
    return f'{host}:{port}'


def public_url(le):
    if le['dns_record'] != 'api.birdbirdapi.com' or le.get('public_port') != 30373:
        raise ValueError('configure long_entry for api.birdbirdapi.com:30373')
    return f"https://{le['dns_record']}:{le['public_port']}"


def relay(le, proxies, *, previous=None):
    public_url(le)
    ip = str(IPv4Address(le['relay_ipv4']))
    answers = {item[4][0] for item in socket.getaddrinfo(le['dns_record'], None, type=socket.SOCK_STREAM)}
    if answers != {ip}:
        raise RuntimeError(f'public DNS {answers} does not match relay {ip}')
    args = ['check', endpoint(proxies)]
    if previous is not None:
        args = ['switch', endpoint(proxies), endpoint(previous)]
    key = Path(le['ssh_key']).expanduser()
    known = Path(le['ssh_known_hosts']).expanduser()
    subprocess.run(['ssh', '-i', str(key), '-o', 'BatchMode=yes', '-o', 'IdentitiesOnly=yes',
                    '-o', 'StrictHostKeyChecking=yes', '-o', f'UserKnownHostsFile="{known.as_posix()}"',
                    '-o', 'ConnectTimeout=10', f'root@{ip}', 'python3', '-', *args],
                   input=REMOTE.read_text(encoding='utf-8').encode(), check=True, timeout=180)
