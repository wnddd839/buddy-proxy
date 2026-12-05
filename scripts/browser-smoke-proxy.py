#!/usr/bin/env python3
"""browser-smoke 的本地反向代理：给每个请求注入 Basic Auth。

为什么需要它：Chrome 的 --dump-dom 不支持自定义请求头，而把
user:pass@ 写进 URL 会让页面里的 fetch() 全部失败（Chrome 拒绝
从带凭据的 URL 构造 Request）。所以让 Chrome 访问本地 HTTP 代理，
由代理把 Authorization 加到转发给管理台的请求上。

只做 GET/HEAD（smoke 只读）；POST 不转发，避免误触写接口。
"""
import base64
import http.client
import http.server
import os
import sys
import urllib.parse

TARGET = os.environ.get("CBP_TARGET", "").rstrip("/")
USER = os.environ.get("CBP_ADMIN_USER", "admin")
PASSWORD = os.environ.get("CBP_ADMIN_PASS", "")
PORT = int(os.environ.get("CBP_PROXY_PORT", "0"))
BIND = os.environ.get("CBP_PROXY_BIND", "127.0.0.1")

if not TARGET:
    print("CBP_TARGET is required", file=sys.stderr)
    raise SystemExit(2)

parsed = urllib.parse.urlsplit(TARGET)
if parsed.scheme not in ("http", "https") or not parsed.hostname:
    print(f"invalid CBP_TARGET: {TARGET}", file=sys.stderr)
    raise SystemExit(2)

AUTH = "Basic " + base64.b64encode(f"{USER}:{PASSWORD}".encode()).decode()
SKIP_AUTH = os.environ.get("CBP_SKIP_AUTH") == "1"

HOP_BY_HOP = {
    "connection",
    "keep-alive",
    "proxy-authenticate",
    "proxy-authorization",
    "te",
    "trailers",
    "transfer-encoding",
    "upgrade",
    "host",
    "authorization",
    "accept-encoding",
    "content-length",
}


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # noqa: A003 - silence access logs
        pass

    def _forward(self):
        if self.command not in ("GET", "HEAD"):
            self.send_error(405, "smoke proxy is read-only")
            return
        headers = {
            k: v
            for k, v in self.headers.items()
            if k.lower() not in HOP_BY_HOP
        }
        if not SKIP_AUTH:
            headers["Authorization"] = AUTH
        headers["Accept-Encoding"] = "identity"

        try:
            if parsed.scheme == "https":
                conn = http.client.HTTPSConnection(
                    parsed.hostname, parsed.port or 443, timeout=30
                )
            else:
                conn = http.client.HTTPConnection(
                    parsed.hostname, parsed.port or 80, timeout=30
                )
            conn.request(self.command, self.path, headers=headers)
            resp = conn.getresponse()
            body = resp.read()
            conn.close()
        except Exception as exc:  # noqa: BLE001 - surface as 502
            msg = f"upstream error: {exc}".encode()
            self.send_response(502)
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.send_header("Content-Length", str(len(msg)))
            self.send_header("Connection", "close")
            self.end_headers()
            if self.command != "HEAD":
                self.wfile.write(msg)
            return

        self.send_response(resp.status)
        for key, value in resp.getheaders():
            if key.lower() in HOP_BY_HOP or key.lower() == "content-encoding":
                continue
            self.send_header(key, value)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Connection", "close")
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)
        self.close_connection = True

    do_GET = _forward
    do_HEAD = _forward


class Server(http.server.ThreadingHTTPServer):
    allow_reuse_address = True


def main():
    srv = Server((BIND, PORT), Handler)
    host, port = srv.server_address[:2]
    print(f"{host}:{port}", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
