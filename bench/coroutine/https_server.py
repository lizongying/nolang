import os
import ssl
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DELAY = float(os.environ.get("DELAY", "0.005"))
HS_DELAY = float(os.environ.get("HS_DELAY", "0"))
CLOSE = os.environ.get("CLOSE", "") not in ("", "0")
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 18914
CERT = sys.argv[2] if len(sys.argv) > 2 else "cert.pem"
KEY = sys.argv[3] if len(sys.argv) > 3 else "key.pem"


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def handle(self):
        if HS_DELAY > 0:
            time.sleep(HS_DELAY)
        super().handle()

    def do_GET(self):
        time.sleep(DELAY)
        body = b"ok"
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        if CLOSE:
            self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(body)
        if CLOSE:
            self.close_connection = True

    def log_message(self, *a):
        pass


srv = ThreadingHTTPServer(("127.0.0.1", PORT), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(CERT, KEY)
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
srv.serve_forever()
