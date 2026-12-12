"""Keyless catalog compression regressions. Pass the active snippet on stdin with --integration."""
import gzip
import hashlib
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest

import nginx_catalog_gzip as subject


COMMON = '''
    limit_req zone=yunshu_harness burst=100 nodelay;
    limit_req_status 429;
    proxy_cache off;
    proxy_set_header X-Forwarded-Prefix /harness;
    proxy_set_header Connection "";
    proxy_cookie_path / /harness/;
'''
RELAY = COMMON + '''    rewrite ^/harness/(.*)$ /$1 break;
    proxy_pass http://127.0.0.1:3010;
    proxy_buffering off;
}'''
CONSOLE = COMMON + '''    proxy_pass http://127.0.0.1:3010/;
    proxy_set_header Accept-Encoding "";
    gzip on;
    gzip_types application/javascript text/javascript text/css;
    gzip_vary on;
    add_header Cache-Control $yunshu_harness_asset_cache_control always;
}'''
FIXTURE = (subject.CHAT + RELAY + '\n' + subject.RELAY + RELAY + '\n' + subject.CONSOLE + CONSOLE).encode()


class Rendering(unittest.TestCase):
    def test_unchanged_outside_exact_catalogs(self):
        after = subject.catalog_candidate(FIXTURE)
        start = after.index(subject.MARKER.encode())
        end = after.index(subject.RELAY.encode())
        self.assertEqual(after[:start] + after[end:], FIXTURE)
        self.assertEqual(after.count(b'gzip_types application/json;'), 2)
        self.assertIn(b'proxy_pass http://127.0.0.1:3010/api/pricing;', after)
        self.assertIn(b'v1/(?:media-v2/)?models$ {', after)
        self.assertEqual(after.count(b'proxy_cookie_path '), 5)

    def test_fail_closed(self):
        for changed in (subject.catalog_candidate(FIXTURE),
                        FIXTURE.replace(b'3010;', b'3011;', 1),
                        FIXTURE.replace(b'proxy_pass http://127.0.0.1:3010/;', b'proxy_pass  http://127.0.0.1:3010/;'),
                        FIXTURE.replace(b'limit_req_status 429;', b''),
                        FIXTURE.replace(b'proxy_cache off;', b''),
                        FIXTURE.replace(b'proxy_set_header Accept-Encoding "";', b''),
                        FIXTURE.replace(b'gzip_types', b'#gzip_types')):
            with self.assertRaises(ValueError):
                subject.catalog_candidate(changed)


def integration(snippet):
    """Exercise Nginx routing against synthetic data without real tokens, auth or generation."""
    payload = json.dumps({'data': [{'id': 'test-%d' % i, 'cost': '0.00000000'} for i in range(4096)]}).encode()
    calls = []

    class Upstream(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_GET(self):
            calls.append((self.path, self.headers.get('Authorization'), self.headers.get('X-Forwarded-Prefix')))
            denied = self.headers.get('Authorization') == 'Bearer denied'
            self.send_response(401 if denied else 200)
            self.send_header('Content-Type', 'text/event-stream' if self.path.startswith('/v1/chat/') else 'application/json')
            self.send_header('Content-Length', str(len(payload)))
            self.send_header('Cache-Control', 'private, no-store')
            self.send_header('Vary', 'X-Yunshu-Model-Limits-Version')
            self.end_headers()
            self.wfile.write(payload)

    rendered = subject.catalog_candidate(snippet)
    with tempfile.TemporaryDirectory() as td, ThreadingHTTPServer(('127.0.0.1', 0), Upstream) as stub:
        thread = threading.Thread(target=stub.serve_forever, daemon=True)
        thread.start()
        with socket.socket() as s:
            s.bind(('127.0.0.1', 0))
            port = s.getsockname()[1]
        body = rendered.decode().replace('127.0.0.1:3010', '127.0.0.1:' + str(stub.server_port))
        body = re.sub(r'(?m)^    access_log .+;', '    access_log off;', body)
        body = re.sub(r'(?m)^    error_log .+;', '    error_log stderr crit;', body)
        prefix = Path(td)
        (prefix / 'logs').mkdir()
        options = ' '.join(f'{key}_temp_path {td}/{key};' for key in ['proxy','client_body','fastcgi','uwsgi','scgi'])
        (prefix / 'nginx.conf').write_text('daemon off; master_process off; error_log stderr; pid nginx.pid; events {} http { '
            + options + ' access_log off; limit_req_zone $binary_remote_addr zone=yunshu_harness:1m rate=100r/s;'
            + f'server {{ listen 127.0.0.1:{port}; set $yunshu_harness_asset_cache_control no-store;\n' + body + '\n} }\n')
        cmd = ['nginx','-e','stderr','-p',td+'/', '-c','nginx.conf']
        subprocess.run(cmd + ['-t'], check=True)
        ng = subprocess.Popen(cmd)
        verdicts = []
        try:
            for i in range(50):
                if ng.poll() is not None:
                    raise RuntimeError('test nginx startup failed')
                try:
                    with socket.create_connection(('127.0.0.1', port), timeout=1):
                        break
                except ConnectionRefusedError:
                    time.sleep(.04)
            def probe(route, coding, compressed=False, code=200):
                conn = HTTPConnection('127.0.0.1',port,timeout=5)
                token = 'Bearer denied' if code==401 else 'Bearer synthetic'
                before = len(calls)
                conn.request('GET', '/harness'+route, headers={'Accept-Encoding':coding, 'Authorization':token})
                resp = conn.getresponse()
                b = resp.read()
                conn.close()
                assert resp.status==code, (route,resp.status,code)
                if code == 403:
                    assert len(calls) == before
                else:
                    assert calls[before:] == [(route,token,'/harness')], calls[before:]
                    assert resp.getheader('Content-Encoding') == ('gzip' if compressed else None), (route,resp.getheaders())
                    assert (gzip.decompress(b) if compressed else b) == payload
                    assert 'X-Yunshu-Model-Limits-Version' in resp.getheader('Vary','')
                    assert 'no-store' in resp.getheader('Cache-Control','')
                    if compressed:
                        assert 'Accept-Encoding' in resp.getheader('Vary','') and len(b)<len(payload)
                verdicts.append([route,coding,code,compressed,len(b)])
            for route in ['/api/pricing','/v1/models','/v1/media-v2/models']:
                probe(route+'?n=3','gzip, deflate',True)
                probe(route,'identity')
                probe(route,'gzip;q=0')
            probe('/v1/models','gzip',False,401)
            for route in ['/v1/chat/completions','/v1/models/sub','/v1/media-v2/tasks','/api/user/self','/api/pricing/other']:
                probe(route,'gzip')
            for route in ['/api/setup','/api/user/auth/register']:
                probe(route,'gzip',False,403)
            print(json.dumps({'original':hashlib.sha256(snippet).hexdigest(),'candidate':hashlib.sha256(rendered).hexdigest(),
                'bytes':len(rendered),'requests':len(verdicts),'local_backend_calls':len(calls),'cases':verdicts}))
        finally:
            ng.terminate()
            ng.wait(timeout=4)
            stub.shutdown()
            thread.join(2)


if __name__ == '__main__':
    if sys.argv[1:]==['--integration']:
        integration(sys.stdin.buffer.read())
    else:
        unittest.main()
