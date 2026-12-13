"""Exercise the installed CLI, kill a standalone spider mid-request, then resume."""
import http.server
import json
import os
import pathlib
import signal
import subprocess
import sys
import tempfile
import threading

cli = pathlib.Path(sys.argv[1]).resolve()
waiting = threading.Event()
release = threading.Event()
hits = []

class Site(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        hits.append(self.path)
        if self.path == "/robots.txt":
            self.send_error(404)
            return
        if self.path == "/second" and not release.is_set():
            waiting.set()
            release.wait(15)
        data = b"<h1>Second</h1>" if self.path == "/second" else b'<h1>First</h1><a href="/second">More</a>'
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

with tempfile.TemporaryDirectory() as tmp, http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site) as site:
    threading.Thread(target=site.serve_forever, daemon=True).start()
    work = pathlib.Path(tmp)
    spec = work / "spider.yaml"
    spec.write_text(f"""version: 1
name: smoke
contact: team@example.invalid
seeds: [http://127.0.0.1:{site.server_port}/]
fields: {{title: {{css: h1, required: true}}}}
follow: a[href]
limits: {{delay: 5ms}}
""")
    binary = work / "spider"
    environment = dict(os.environ, STILETTO_STATE=str(work/"state.sqlite"), STILETTO_PROXY="", STILETTO_CONTACT="")
    subprocess.run([cli, "build", spec, "--output", binary], check=True, env=environment)
    assert json.loads(subprocess.check_output([binary, "--version"]))["spider"] == "smoke"
    spec.unlink()
    proc = subprocess.Popen([binary], cwd=work, env=environment)
    try:
        assert waiting.wait(15), "second page was never requested"
        proc.send_signal(signal.SIGKILL)
        proc.wait(timeout=5)
    finally:
        release.set()
        if proc.poll() is None:
            proc.kill()
            proc.wait()
    def run(*args):
        return subprocess.check_output([binary, *args], cwd=work, env=environment, text=True)
    output = work / "records.jsonl"
    assert json.loads(run("--output", output))["changed"] == 1
    assert len(output.read_text().splitlines()) == 2
    count = len(hits)
    assert json.loads(run())["pages_processed"] == 0 and len(hits) == count
    site.shutdown()
    assert len(run("--from-archive").splitlines()) == 2
    assert hits.count("/") == 1
    print("Standalone build, SIGKILL recovery, repeat run and offline replay passed.")
