"""Offline evidence-derived checks for the full CLI. Run in an isolated container."""
from argparse import ArgumentParser
from contextlib import ExitStack, contextmanager
from hashlib import sha256, shake_256
from http.client import HTTPConnection
from pathlib import Path
from tempfile import TemporaryDirectory
import os
import re
import socket
import subprocess
import sys
import time


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def exercise(binary, tmp, *, webdav_only=False, probe=False, server_binary=None):
    config = tmp / "empty.conf"
    config.touch()
    env = dict(HOME=str(tmp), PATH=os.environ["PATH"], RCLONE_CONFIG=str(config),
               AWS_EC2_METADATA_DISABLED="true", NO_PROXY="*", LANG="C.UTF-8")
    cli = [binary, "--retries", "1", "--low-level-retries", "1", "--timeout", "12s"]

    def run(*args, data=b"", reject=None):
        result = subprocess.run([*cli, *args], cwd=tmp, env=env, input=data,
                                capture_output=True, timeout=60)
        error = result.stderr.decode(errors="replace")
        if reject:
            require(result.returncode and reject.lower() in error.lower(),
                    f"{args}: expected {reject}, got {result.returncode} {error}")
        else:
            require(result.returncode == 0, f"{args}: {error}")
        return result.stdout

    @contextmanager
    def serve(kind, root, *options):
        log = tmp / (kind + ".log")
        with log.open("wb") as stream:
            server = server_binary if server_binary and kind != "webdav" else binary
            proc = subprocess.Popen([server, *cli[1:], "serve", kind, root, "--addr", "127.0.0.1:0",
                                     "--dir-cache-time", "0s", *options],
                                    cwd=tmp, env=env, stdout=stream, stderr=subprocess.STDOUT)
            try:
                for _ in range(300):
                    prefix = {"webdav": b"WebDav Server started", "sftp": b"SFTP server listening",
                              "s3": b"Starting s3 server"}[kind]
                    match = re.search(prefix + rb".*?127\.0\.0\.1:(\d+)", log.read_bytes())
                    if match and proc.poll() is None:
                        yield int(match[1])
                        return
                    if proc.poll() is not None:
                        break
                    time.sleep(.05)
                raise RuntimeError(log.read_text())
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(5)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()

    for key in ("host", "client"):
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key],
                       env=env, cwd=tmp, check=True)
    sizes = (0, 1, 50, 51, 1000)
    disk = {"sftp": tmp / "lab", "s3": tmp / "objects" / "bucket"}
    for root in disk.values():
        for size in sizes:
            folder = root / f"list-{size}"
            folder.mkdir(parents=True)
            for i in range(size):
                (folder / f"{i:04}.bin").touch()

    failures = []

    @contextmanager
    def case(label):
        try:
            yield
            print("PASS", label, flush=True)
        except Exception as exc:
            failures.append(label)
            print("FAIL", label, str(exc)[:500], flush=True)

    with ExitStack() as stack:
        ssh = stack.enter_context(serve("sftp", disk["sftp"], "--key", tmp / "host",
                                        "--authorized-keys", tmp / "client.pub"))
        s3 = stack.enter_context(serve("s3", disk["s3"].parent))
        (tmp / "known").write_text(f"[127.0.0.1]:{ssh} " + (tmp / "host.pub").read_text())
        config = tmp / "test.conf"
        config.write_text(f"""[lab]
type = sftp
host = 127.0.0.1
port = {ssh}
user = test
known_hosts_file = {tmp}/known
key_file = {tmp}/client
shell_type = none
disable_hashcheck = true
[objects]
type = s3
provider = Other
endpoint = http://127.0.0.1:{s3}
region = us-east-1
no_check_bucket = true
force_path_style = true
list_chunk = 50
upload_cutoff = 5Mi
chunk_size = 5Mi
""")
        env["RCLONE_CONFIG"] = str(config)
        source = tmp / "source"
        source.mkdir()
        payload = shake_256(b"edge").digest(11 * 1024**2 + 17)
        print("payload", len(payload), sha256(payload).hexdigest(), flush=True)
        (source / "large").write_bytes(payload)
        (source / "empty").touch()
        (source / "子目录").mkdir()
        (source / "子目录" / "实验 #1 + 50% 🧪.dat").write_bytes(b"special")
        for backend, base in (("sftp", "lab:/"), ("s3", "objects:bucket/")):
            root = disk[backend]
            if probe:
                with serve("webdav", base, "--vfs-cache-mode", "off") as port:
                    probe_overwrites(port, root, backend, payload, base, run, tmp)
                continue
            if webdav_only:
                from webdav_remotes import check_dav
                with serve("webdav", base, "--vfs-cache-mode", "off") as port:
                    check_dav(port, root, backend, payload, case)
                    for length in (5, 102399, 102400, 102401, 1024**2 + 17, 6 * 1024**2 + 17):
                        with case(f"{backend} early EOF {length}"):
                            early_eof(port, root, length, payload, allow_loss=backend == "sftp" and length >= 102400)
                continue
            for size in sizes:
                with case(f"{backend} ST-010-T {size}"):
                    names = run("lsf", base + f"list-{size}", "--files-only").splitlines()
                    require(sorted(names) == [f"{i:04}.bin".encode() for i in range(size)],
                            f"unexpected listing, received {len(names)} entries")
            with case(f"{backend} ST-001-T ST-008-T ST-013-T ST-014-F tree"):
                run("copy", source, base + "tree")
                run("check", source, base + "tree", "--download")
                require((root / "tree/large").read_bytes() == payload, "disk mismatch")
                require((root / "tree/empty").read_bytes() == b"", "empty file mismatch")
                require(run("cat", base + "tree/子目录/实验 #1 + 50% 🧪.dat") == b"special", "name mismatch")
            with case(f"{backend} ST-008-T unknown"):
                run("rcat", base + "stream", "--streaming-upload-cutoff", "64Ki", data=payload)
                require(run("cat", base + "stream") == payload, "stream mismatch")
            with case(f"{backend} ST-009-T ranges"):
                for start in (0, 5 * 1024**2 - 9, 10 * 1024**2 - 13, len(payload) - 31):
                    got = run("cat", base + "tree/large", "--offset", str(start), "--count", "31")
                    require(got == payload[start:start+31], f"range mismatch at {start}")
            with case(f"{backend} ST-011-F nonempty"):
                # S3 uses virtual prefixes. Rmdir is a no-op without directory markers.
                run("rmdir", base + "tree", reject="not empty" if backend == "sftp" else None)
                run("check", source, base + "tree", "--download")
            with case(f"{backend} ST-006-T same-size"):
                local = tmp / "version"
                local.write_bytes(b"A" * 4096)
                target = base + "version"
                run("copyto", local, target)
                local.write_bytes(b"B" * 4096)
                require(run("cat", target) == b"A" * 4096, "initial write failed")
                run("copyto", local, target, "--ignore-times")
                require(run("cat", target) == local.read_bytes(), "new version mismatch")
            with case(f"{backend} ST-013-F copyto --ignore-existing"):
                local = tmp / "skip"
                target = base + "skip"
                local.write_bytes(b"old")
                run("copyto", local, target)
                local.write_bytes(b"new-longer")
                run("copyto", local, target, "--ignore-existing")
                require(run("cat", target) == b"old", "existing file replaced")
            for name, replacement, flags in (("larger", b"new-longer", []),
                                             ("forced", b"new", ["--ignore-times"])):
                with case(f"{backend} ST-013-F copyto --immutable {name}"):
                    local = tmp / "conflict"
                    target = base + name
                    local.write_bytes(b"old")
                    run("copyto", local, target)
                    local.write_bytes(replacement)
                    result = subprocess.run([*cli, "copyto", local, target, "--immutable", *flags],
                                            cwd=tmp, env=env, capture_output=True, timeout=30)
                    got = run("cat", target)
                    require(got == (root / name).read_bytes(), "remote/disk diverged")
                    require(result.returncode != 0 and b"immutable" in result.stderr.lower() and got == b"old",
                            f"exit={result.returncode} readback={got!r}")
            with case(f"{backend} ST-013-F directory --immutable"):
                folder = tmp / "guard"
                folder.mkdir(exist_ok=True)
                (folder / "item").write_bytes(b"old")
                run("copy", folder, base + "guard")
                (folder / "item").write_bytes(b"new-longer")
                run("copy", folder, base + "guard", "--immutable", reject="immutable")
                require(run("cat", base + "guard/item") == b"old", "overwrite")
            with serve("webdav", base, "--vfs-cache-mode", "off") as port:
                for length in (5, 102399, 102400, 102401, 1024**2 + 17, 6 * 1024**2 + 17):
                    with case(f"{backend} ST-008-F WebDAV early EOF {length}"):
                        early_eof(port, root, length, payload, allow_loss=backend == "sftp" and length >= 102400)
            if backend == "sftp":
                with case("sftp ST-008-F early EOF 6291473 cutoff 8Mi"):
                    with serve("webdav", base, "--vfs-cache-mode", "off",
                               "--streaming-upload-cutoff", "8Mi") as port:
                        early_eof(port, root, 6 * 1024**2 + 17, payload, "-buffered")
        transfers = (("lab:/tree", "objects:bucket/from-lab"), ("objects:bucket/tree", "lab:/from-s3"))
        for src, dst in ([] if webdav_only or probe else transfers):
            with case(f"{src} -> {dst} cross-backend"):
                run("copy", src, dst)
                run("check", source, dst, "--download")
                require(run("cat", dst + "/large") == payload, "round trip mismatch")
    if failures:
        sys.exit(f"{len(failures)} failed cases")


def probe_overwrites(port, root, backend, payload, base, run, tmp):
    """Report actual outcomes, including on versions predating the guards."""
    for kind in ("chunked", "short"):
        for n in (5, 102400, 1024**2 + 17, 6 * 1024**2 + 17):
            name = f"{kind}-{n}"
            conn = HTTPConnection("127.0.0.1", port, timeout=20)
            try:
                conn.request("PUT", "/" + name, b"original")
                response = conn.getresponse()
                require(response.status == 201, "initial PUT failed")
                response.read()
                conn.close()
                if kind == "chunked":
                    conn.request("PUT", "/" + name, iter([payload[:n]]),
                                 {"X-Expected-Entity-Length": str(n + 94)}, encode_chunked=True)
                else:
                    conn.request("PUT", "/" + name, payload[:n], {"Content-Length": str(n + 94)})
                    conn.sock.shutdown(socket.SHUT_WR)
                response = conn.getresponse()
                response.read()
            finally:
                conn.close()
            path = root / name
            data = path.read_bytes() if path.exists() else None
            outcome = {None: "missing", b"original": "old", payload[:n]: "prefix"}.get(data, "other")
            print(backend, kind, n, response.status, outcome, flush=True)
    for name, data, flags in (("larger", b"new-longer", []), ("forced", b"new", ["--ignore-times"])):
        src = tmp / "immutable"
        src.write_bytes(b"old")
        run("copyto", src, base + name)
        src.write_bytes(data)
        try:
            run("copyto", src, base + name, "--immutable", *flags)
            outcome = "accepted"
        except AssertionError as exc:
            if "immutable file modified" not in str(exc):
                raise
            outcome = "refused"
        print(backend, "immutable", name, outcome, (root / name).read_bytes(), flush=True)


def early_eof(port, root, length, payload, suffix="", *, allow_loss=False):
    old, new = f"/old-{length}{suffix}", f"/new-{length}{suffix}"

    def request(method, path, data=None, headers=None):
        conn = HTTPConnection("127.0.0.1", port, timeout=15)
        try:
            conn.request(method, path, data, headers or {}, encode_chunked=True)
            res = conn.getresponse()
            return res.status, res.read()
        finally:
            conn.close()

    require(request("PUT", old, b"original")[0] == 201, "initial PUT failed")
    for path in (old, new):
        status, _ = request("PUT", path, iter([payload[:length]]),
                            {"X-Expected-Entity-Length": str(length + 94)})
        require(status == 400, f"short PUT returned {status}")
    code, body = request("GET", old)
    new_code = request("HEAD", new)[0]
    old_file, new_file = root / old[1:], root / new[1:]
    old_disk = old_file.read_bytes() if old_file.exists() else None
    new_size = new_file.stat().st_size if new_file.exists() else None
    # SFTP streams directly into existing files. Reject prefixes even when
    # cancellation removed the old file. Buffered and S3 paths must retain it.
    preserved = code == 200 and body == old_disk == b"original"
    removed = allow_loss and old_disk is None and code == 404
    require((preserved or removed) and new_code == 404 and new_size is None,
            f"both PUT=400, old GET={code} bytes={len(body)} disk={None if old_disk is None else len(old_disk)}, "
            f"new HEAD={new_code} disk={new_size}")
    # A successful retry must still replace the original with all bytes.
    if length == 6 * 1024**2 + 17 and not suffix:
        status, _ = request("PUT", old, iter([payload[:length]]),
                            {"X-Expected-Entity-Length": str(length)})
        require(200 <= status < 300, f"retry failed: {status}")
        require(old_file.read_bytes() == payload[:length], "retry content mismatch")


if __name__ == "__main__":
    parser = ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--probe-overwrites", action="store_true", help="Report outcomes without enforcing policy")
    mode.add_argument("--webdav-only", action="store_true", help="Drive both remotes through WebDAV")
    parser.add_argument("--fixture-binary", type=Path, help="Pin the SFTP and S3 servers for comparisons")
    args = parser.parse_args()
    with TemporaryDirectory(prefix="tbox-edges-") as folder:
        exercise(args.binary.resolve(), Path(folder), webdav_only=args.webdav_only, probe=args.probe_overwrites,
                 server_binary=args.fixture_binary.resolve() if args.fixture_binary else None)
