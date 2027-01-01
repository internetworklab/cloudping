#!/usr/bin/env python3
# Loopback-only UX proxy: delay or fail only the dynamic provider API on demand.
import http.client
import json
import os
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LISTEN_HOST = os.environ.get("SSO_PROXY_LISTEN", "127.0.0.1:18085")
HUB_HOST = os.environ.get("SSO_PROXY_UPSTREAM", "127.0.0.1:18084")
FAIL_FILE = os.environ.get("SSO_PROXY_FAIL_FILE", "/tmp/globalping-sso-e2e/fail-providers")
DELAY_SECONDS = float(os.environ.get("SSO_PROXY_DELAY_SECONDS", "0.6"))

class ProxyHandler(BaseHTTPRequestHandler):
    def do_GET(self): self.proxy()
    def do_POST(self): self.proxy()
    def do_DELETE(self): self.proxy()
    def do_HEAD(self): self.proxy()

    def proxy(self):
        if self.path == "/__health":
            self.send_response(200)
            self.end_headers()
            return
        if self.path.startswith("/api/login/providers"):
            if os.path.exists(FAIL_FILE):
                body = json.dumps({"error": "simulated provider API outage"}).encode()
                self.send_response(503)
                self.send_header("Content-Type", "application/json")
                self.send_header("Cache-Control", "no-store")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                if self.command != "HEAD": self.wfile.write(body)
                return
            time.sleep(DELAY_SECONDS)
        try:
            length = int(self.headers.get("Content-Length", "0"))
            body = self.rfile.read(length) if length else None
            headers = {key: value for key, value in self.headers.items() if key.lower() not in {"host", "connection", "content-length"}}
            headers["Host"] = HUB_HOST
            connection = http.client.HTTPConnection(HUB_HOST, timeout=15)
            connection.request(self.command, self.path, body=body, headers=headers)
            response = connection.getresponse()
            payload = response.read()
            self.send_response(response.status)
            for key, value in response.getheaders():
                if key.lower() not in {"connection", "transfer-encoding", "content-length"}:
                    self.send_header(key, value)
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            if self.command != "HEAD": self.wfile.write(payload)
            connection.close()
        except Exception as error:
            payload = json.dumps({"error": f"proxy upstream failure: {type(error).__name__}"}).encode()
            self.send_response(502)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            if self.command != "HEAD": self.wfile.write(payload)

    def log_message(self, fmt, *args):
        print(f"proxy: {self.command} {self.path.split('?', 1)[0]}", flush=True)

if __name__ == "__main__":
    host, port = LISTEN_HOST.rsplit(":", 1)
    server = ThreadingHTTPServer((host, int(port)), ProxyHandler)
    print(f"SSO UX proxy listening on http://{LISTEN_HOST} -> {HUB_HOST}", flush=True)
    server.serve_forever()
