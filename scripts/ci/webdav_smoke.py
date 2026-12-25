"""Exercise the compiled CLI over HTTP using only a temporary local remote."""

from http.client import HTTPConnection
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
import time


def server_port(process, log):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"WebDAV exited during startup ({process.returncode})")
        match = re.search(rb"WebDav Server started on \[http://127\.0\.0\.1:(\d+)/", log.read_bytes())
        if match:
            return int(match.group(1))
        time.sleep(0.1)
    raise TimeoutError("WebDAV did not report a loopback listener within 30s")


def exercise(port):
    def request(method, path, expected, body=None, headers=None, *, chunked=False, data=None):
        client = HTTPConnection("127.0.0.1", port, timeout=15)
        try:
            client.request(method, path, body, headers or {}, encode_chunked=chunked)
            response = client.getresponse()
            payload = response.read()
            print(method, path, response.status, flush=True)
            if response.status != expected:
                raise AssertionError(f"expected HTTP {expected}, got {response.status} {payload[:200]!r}")
            if data is not None and payload != data:
                raise AssertionError(f"{method} {path} returned unexpected bytes")
        finally:
            client.close()

    path = "/lab/item.bin"
    original = bytes(range(256)) * 32
    request("OPTIONS", "/", 200)
    request("PROPFIND", "/", 207, headers={"Depth": "0"})
    request("MKCOL", "/lab", 201)
    request("PUT", path, 201, original)
    request("GET", path, 200, data=original)
    request("GET", path, 206, headers={"Range": "bytes=7-24"}, data=original[7:25])
    request("PUT", path, 412, b"collision", {"If-None-Match": "*"})
    request("GET", path, 200, data=original)

    # Finder can end a chunked PUT cleanly before its promised length on cancel.
    for target in (path, "/lab/partial.bin"):
        request("PUT", target, 400, iter([b"short"]), {"X-Expected-Entity-Length": "99"}, chunked=True)
    request("GET", path, 200, data=original)
    request("HEAD", "/lab/partial.bin", 404)
    request("PUT", "/lab/partial.bin", 201, original)
    request("GET", "/lab/partial.bin", 200, data=original)
    request("DELETE", "/lab/partial.bin", 204)
    request("DELETE", path, 204)
    request("HEAD", path, 404)
    request("DELETE", "/lab", 204)


def bridge(client, root, port, env):
    config = root / "client.conf"
    config.write_text(f"[drive]\ntype = webdav\nvendor = other\nurl = http://127.0.0.1:{port}/\n")
    source = root / "source"
    source.mkdir()
    payload = bytes(range(256)) * 257
    (source / "sample.bin").write_bytes(payload)

    def run(*args):
        subprocess.run([str(client), "--config", str(config), "--retries", "1", *args],
                       cwd=root, env=env, check=True, timeout=30)

    run("copy", str(source), "drive:models", "--immutable")
    run("check", str(source), "drive:models", "--download")
    run("copyto", "drive:models/sample.bin", str(root / "result.bin"))
    if (root / "result.bin").read_bytes() != payload:
        raise RuntimeError("WebDAV copyto returned different content")


def main(binary, client=None):
    with TemporaryDirectory(prefix="tbox-webdav-") as tmp:
        root = Path(tmp)
        files = root / "files"
        files.mkdir()
        config = root / "empty.conf"
        config.touch()
        log = root / "server.log"
        command = [
            str(binary.resolve()), "serve", "webdav", str(files),
            "--addr", "127.0.0.1:0", "--config", str(config),
            "--cache-dir", str(root / "cache"), "--vfs-cache-mode", "off",
            "--no-recursive-delete", "--log-level", "NOTICE",
        ]
        env = {k: v for k, v in os.environ.items() if not k.upper().startswith(("RCLONE_", "TBOX_"))}
        with log.open("wb") as stream:
            process = subprocess.Popen(command, cwd=tmp, env=env, stdout=stream, stderr=subprocess.STDOUT)
            try:
                port = server_port(process, log)
                exercise(port)
                if client:
                    bridge(client, root, port, env)
                if process.poll() is not None:
                    raise RuntimeError(f"WebDAV exited unexpectedly ({process.returncode})")
            except Exception:
                print(log.read_text(encoding="utf-8", errors="replace"), file=sys.stderr)
                raise
            finally:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


if __name__ == "__main__":
    main(Path(sys.argv[1]), Path(sys.argv[2]).resolve() if len(sys.argv) > 2 else None)
