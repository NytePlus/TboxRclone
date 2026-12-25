"""WebDAV client checks for remote_edges.py --webdav-only."""
from http.client import HTTPConnection
from urllib.parse import quote, unquote, urlsplit
from xml.etree import ElementTree as ET


def check_dav(port, root, backend, payload, case):
    def request(method, path, status, data=None, headers=None, expected=None):
        conn = HTTPConnection("127.0.0.1", port, timeout=30)
        try:
            conn.request(method, quote(path), data, headers or {}, encode_chunked=True)
            res = conn.getresponse()
            body = res.read()
            print("HTTP", backend, method, path, res.status, flush=True)
            if res.status not in status:
                raise AssertionError(f"{method} {path}: HTTP {res.status}, expected {status}")
            if expected is not None and body != expected:
                raise AssertionError(f"{method} {path}: wrong bytes, got {len(body)}")
            return res, body
        finally:
            conn.close()

    def verify(path, data):
        request("GET", path, [200], expected=data)
        if (root / path.lstrip("/")).read_bytes() != data:
            raise AssertionError(f"backing file mismatch for {path}")

    def absent(path):
        request("HEAD", path, [404])
        if (root / path.lstrip("/")).exists():
            raise AssertionError(f"backing file still present for {path}")

    def test(name):
        return case(f"{backend} WebDAV {name}")

    def dest(name, overwrite):
        return {"Destination": f"http://127.0.0.1:{port}/{name}", "Overwrite": overwrite}

    with test("OPTIONS"):
        res, _ = request("OPTIONS", "/", [200])
        if "PROPFIND" not in res.getheader("Allow", ""):
            raise AssertionError("missing PROPFIND")
    for size in (1, 50, 51, 1000):
        with test(f"PROPFIND {size}"):
            prefix = f"/list-{size}/"
            _, body = request("PROPFIND", prefix, [207], headers={"Depth": "1"})
            paths = [unquote(urlsplit(node.text).path) for node in ET.fromstring(body).findall("{DAV:}response/{DAV:}href")]
            if sorted(paths) != [prefix] + [prefix + f"{i:04}.bin" for i in range(size)]:
                raise AssertionError(f"missing or duplicate href, count {len(paths)}")
    with test("empty PUT"):
        request("PUT", "/empty", [201], b"")
        verify("/empty", b"")
    with test("Unicode and escaped names"):
        name = "/实验 #1 + 50% 🧪.dat"
        request("PUT", name, [201], b"special")
        verify(name, b"special")
    with test("MKCOL nested PUT"):
        request("MKCOL", "/folder", [201])
        request("PUT", "/folder/item", [201], b"keep")
        verify("/folder/item", b"keep")
    with test("nonrecursive DELETE"):
        request("DELETE", "/folder", [405])
        verify("/folder/item", b"keep")
    with test("large Content-Length PUT"):
        request("PUT", "/large", [201], payload)
        verify("/large", payload)
    with test("HEAD"):
        res, _ = request("HEAD", "/large", [200], expected=b"")
        if res.getheader("Content-Length") != str(len(payload)):
            raise AssertionError("wrong Content-Length")
    for start in (0, 5*1024**2 - 13, 10*1024**2 - 13, len(payload) - 31):
        with test(f"Range {start}"):
            end = start + 30
            res, _ = request("GET", "/large", [206], headers={"Range": f"bytes={start}-{end}"},
                             expected=payload[start:end+1])
            if res.getheader("Content-Range") != f"bytes {start}-{end}/{len(payload)}":
                raise AssertionError("wrong Content-Range")
    with test("conditional PUT rejected"):
        request("PUT", "/large", [412], b"bad", {"If-None-Match": "*"})
        request("PUT", "/large", [412], b"bad", {"If-Match": '"mismatch"'})
        verify("/large", payload)
    for size in (102399, 102400, 102401, len(payload)):
        with test(f"overwrite {size}"):
            data = payload[:size][::-1]
            request("PUT", "/large", [201, 204], data)
            verify("/large", data)
    with test("chunked overwrite unknown length"):
        request("PUT", "/large", [201, 204], iter([payload[:100], payload[100:]]))
        verify("/large", payload)
    with test("COPY new"):
        request("COPY", "/large", [201], headers=dest("dup", "F"))
        verify("/dup", payload)
        verify("/large", payload)
    with test("COPY and MOVE no overwrite"):
        request("PUT", "/protected", [201], b"keep")
        for method in ("COPY", "MOVE"):
            request(method, "/large", [412], headers=dest("protected", "F"))
            verify("/protected", b"keep")
            verify("/large", payload)
    with test("COPY overwrite"):
        request("COPY", "/large", [204], headers=dest("protected", "T"))
        verify("/protected", payload)
    with test("MOVE new"):
        request("MOVE", "/dup", [201], headers=dest("moved", "F"))
        absent("/dup")
        verify("/moved", payload)
    with test("MOVE overwrite"):
        request("PUT", "/move-source", [201], b"replacement")
        request("MOVE", "/move-source", [204], headers=dest("protected", "T"))
        absent("/move-source")
        verify("/protected", b"replacement")
    with test("LOCK write UNLOCK"):
        request("PUT", "/locked", [201], b"original")
        lock = (b'<D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope>'
                b'<D:locktype><D:write/></D:locktype></D:lockinfo>')
        res, _ = request("LOCK", "/locked", [200], lock,
                         {"Content-Type": "application/xml", "Depth": "0", "Timeout": "Second-60"})
        token = res.getheader("Lock-Token")
        if not token:
            raise AssertionError("no lock token")
        request("PUT", "/locked", [423], b"denied")
        verify("/locked", b"original")
        request("PUT", "/locked", [201, 204], payload, {"If": f"({token})"})
        request("UNLOCK", "/locked", [204], headers={"Lock-Token": token})
        verify("/locked", payload)
    with test("truncate to zero"):
        request("PUT", "/large", [201, 204], b"")
        verify("/large", b"")
    with test("DELETE file"):
        request("DELETE", "/empty", [204])
        absent("/empty")
