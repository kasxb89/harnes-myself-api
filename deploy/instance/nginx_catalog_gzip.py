"""Render only the three read-only catalog locations in the Harness server snippet.

Input is the active UTF-8 snippet. This renderer has no file or reload side effects.
Use a fresh hash comparison and syntax check before a graceful reload. The bridge
must cover all five proxy_pass directives, including both catalog locations.
"""
import re

MARKER = "# BEGIN harness catalog gzip v1"
RELAY = "location ~ ^/harness/(v1|v1beta|v1beta1|v2|pg|mj|suno|relay)(/|$) {"
CONSOLE = "location /harness/ {"
CHAT = "location ~ ^/harness/v1/chat/completions/?$ {"
MODELS = "location ~ ^/harness/v1/(?:media-v2/)?models$ {"
PRICING = "location = /harness/api/pricing {"
GZIP = """    gzip on;
    gzip_types application/json;
    gzip_min_length 1024;
    gzip_comp_level 2;
    gzip_vary on;
"""


def catalog_candidate(original: bytes) -> bytes:
    """Keep auth, prefix, headers, no-store and throttling local to their original routes."""
    text = original.decode()
    if MARKER in text or MODELS in text or PRICING in text:
        raise ValueError("catalog locations already exist")
    if any(text.count(k) != 1 for k in (CHAT, RELAY, CONSOLE)):
        raise ValueError("unexpected routing layout")
    if not text.index(CHAT) < text.index(RELAY) < text.index(CONSOLE):
        raise ValueError("unexpected precedence")
    passes = re.findall(r"^\s*proxy_pass\s+(\S+);", text, flags=re.M)
    local = "http://127.0.0.1:3010"
    if passes != [local, local, local + "/"]:
        raise ValueError("requires all three direct routes without a bridge")

    def body(start):
        begin = text.index(start) + len(start)
        result = text[begin:text.index("\n}", begin)] + "\n"
        for directive in ("limit_req zone=yunshu_harness burst=100 nodelay;",
                          "limit_req_status 429;", "proxy_cache off;",
                          'proxy_set_header X-Forwarded-Prefix /harness;',
                          'proxy_set_header Connection "";', 'proxy_cookie_path '):
            if result.count(directive) != 1:
                raise ValueError("incompatible policy: " + directive)
        return result

    relay = body(RELAY)
    console = body(CONSOLE)
    if ('rewrite ^/harness/(.*)$ /$1 break;' not in relay or
            'proxy_buffering off;' not in relay or 'gzip' in relay or
            'proxy_set_header Accept-Encoding "";' not in console or
            'add_header Cache-Control $yunshu_harness_asset_cache_control always;' not in console):
        raise ValueError("incompatible prefix or response policy")
    # An exact location replaces the entire match, so it needs the full backend path.
    upstream = 'proxy_pass ' + local + '/;'
    if console.count(upstream) != 1:
        raise ValueError("unexpected console proxy path")
    pricing = console.replace(upstream, 'proxy_pass ' + local + '/api/pricing;')
    old_gzip = ('    gzip on;\n    gzip_types application/javascript text/javascript text/css;\n'
                '    gzip_vary on;\n')
    if pricing.count(old_gzip) != 1:
        raise ValueError("unexpected console gzip policy")
    pricing = pricing.replace(old_gzip, GZIP)
    # The models route keeps its existing rewrite and upstream auth headers.
    # The client negotiates compression with nginx; no change to chat or file streams.
    block = (MARKER + "\n" + PRICING + pricing + "}\n\n" +
             MODELS + relay + GZIP + "}\n# END harness catalog gzip v1\n\n")
    return text.replace(RELAY, block + RELAY).encode()
