"""Tiny RFC 3161 timestamp server backed by `openssl ts -reply` (fixtures only)."""
import http.server, subprocess, sys, tempfile, os
d, port = sys.argv[1], int(sys.argv[2])
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        req = self.rfile.read(int(self.headers["Content-Length"]))
        with tempfile.TemporaryDirectory() as t:
            open(f"{t}/q", "wb").write(req)
            subprocess.run(["openssl", "ts", "-reply", "-config", f"{d}/ts.cnf", "-queryfile", f"{t}/q",
                            "-signer", f"{d}/tsa.pem", "-inkey", f"{d}/tsa.key", "-chain", f"{d}/root.pem",
                            "-out", f"{t}/r"], capture_output=True)
            if not os.path.exists(f"{t}/r"):
                sys.stderr.write(subprocess.list2cmdline(["openssl ts failed"]) + "\n")
                self.send_response(500); self.end_headers(); return
            resp = open(f"{t}/r", "rb").read()
        self.send_response(200); self.send_header("Content-Type", "application/timestamp-reply")
        self.send_header("Content-Length", str(len(resp))); self.end_headers(); self.wfile.write(resp)
    def log_message(self, *a): pass
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
