"""Unit tests of the block pack's declared scripts (packs/v3block/scripts).

The declarations run each script's text as `python3 -c <text> ARGS` on the
node; these tests run the same files as `python3 <file> ARGS` (sys.argv[1:]
is the same) against a temporary directory and a fake filer.

Run: python -m unittest discover -s packs/v3block/scripts/tests
"""

import hashlib
import http.server
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
import urllib.parse

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPTS = os.path.dirname(HERE)


def rd(path):
    with open(path, "rb") as f:
        return f.read()


def wr(path, data):
    with open(path, "wb") as f:
        f.write(data)


def run(script, *args):
    p = subprocess.run([sys.executable, "-I", os.path.join(SCRIPTS, script), *args],
                       capture_output=True, text=True, timeout=30)
    return p.returncode, p.stdout, p.stderr


class BlockFill(unittest.TestCase):
    """block_fill.py TAG PATH: the tag repeated to one 4096-byte block."""

    def test_repeats_the_tag_to_one_block(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "blk")
            code, _, err = run("block_fill.py", "v1|r1|7|", path)
            self.assertEqual(code, 0, err)
            data = rd(path)
            self.assertEqual(len(data), 4096)
            self.assertEqual(data, (b"v1|r1|7|" * 600)[:4096])

    def test_the_hash_the_runner_records(self):
        # The runner computes the same sha256 before the invoke
        # (declared.RepeatSHA); a block of another tag differs.
        with tempfile.TemporaryDirectory() as d:
            a, b = os.path.join(d, "a"), os.path.join(d, "b")
            run("block_fill.py", "v1|r1|0|", a)
            run("block_fill.py", "v1|r1|1|", b)
            want = hashlib.sha256((b"v1|r1|0|" * 600)[:4096]).hexdigest()
            self.assertEqual(hashlib.sha256(rd(a)).hexdigest(), want)
            self.assertNotEqual(rd(a), rd(b))

    def test_overwrites_a_longer_file(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "blk")
            wr(path, b"x" * 9000)
            run("block_fill.py", "t", path)
            self.assertEqual(rd(path), b"t" * 4096)

    def test_red_control_an_unwritable_path_fails(self):
        with tempfile.TemporaryDirectory() as d:
            code, _, _ = run("block_fill.py", "t", os.path.join(d, "no", "such", "dir", "blk"))
            self.assertNotEqual(code, 0)


class DeviceFsync(unittest.TestCase):
    """device_fsync.py DEV: fsync(2) of the path; exit 0 only after it returns."""

    def test_fsync_of_a_writable_file(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "dev")
            wr(path, b"x")
            code, _, err = run("device_fsync.py", path)
            self.assertEqual(code, 0, err)
            self.assertEqual(rd(path), b"x")  # opened without truncation

    def test_red_control_a_missing_device_fails(self):
        with tempfile.TemporaryDirectory() as d:
            code, _, err = run("device_fsync.py", os.path.join(d, "missing"))
            self.assertNotEqual(code, 0)
            self.assertIn("Error", err)


class FakeFiler:
    """A filer HTTP listing: tree maps a directory path to its entries
    [(name, is_dir)]; page is the listing's page size."""

    def __init__(self, tree, page=2, fail=None):
        # An entry is (name, is_dir) or (name, is_dir, {more listing fields}).
        self.tree = {d: [e if len(e) == 3 else (e[0], e[1], {}) for e in es] for d, es in tree.items()}
        self.page, self.fail, self.queries = page, fail, []
        filer = self

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                u = urllib.parse.urlparse(self.path)
                q = urllib.parse.parse_qs(u.query)
                filer.queries.append((u.path, q))
                d = urllib.parse.unquote(u.path).rstrip("/") or "/"
                if filer.fail and d == filer.fail:
                    self.send_response(500)
                    self.end_headers()
                    return
                if d not in filer.tree:
                    self.send_response(404)
                    self.end_headers()
                    return
                ents = sorted(filer.tree[d])
                pat = q.get("namePattern", [""])[0]
                if pat.endswith("*"):
                    ents = [e for e in ents if e[0].startswith(pat[:-1])]
                last = q.get("lastFileName", [""])[0]
                if last:
                    ents = [e for e in ents if e[0] > last]
                more = len(ents) > filer.page
                ents = ents[:filer.page]
                body = {"Entries": [dict({"FullPath": d.rstrip("/") + "/" + e[0], "Mode": (0o20000000000 | 0o755) if e[1] else 0o644}, **e[2]) for e in ents] or None,
                        "ShouldDisplayLoadMore": more}
                b = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = "http://127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class FilerDirs(unittest.TestCase):
    """filer_dirs.py DIR PREFIX: the sorted names under DIR starting with
    PREFIX, every page read; a missing DIR is an empty list."""

    def setUp(self):
        self.f = FakeFiler({"/chunks": [("v1-aaaa", True), ("v1-bbbb", True), ("v1-cccc", True), ("v10-dddd", True), ("v2-eeee", True)]})
        self.addCleanup(self.f.close)

    def test_every_page_and_only_the_prefix(self):
        code, out, err = run("filer_dirs.py", self.f.url + "/chunks", "v1-")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), ["v1-aaaa", "v1-bbbb", "v1-cccc"])
        self.assertGreater(len(self.f.queries), 1, "a listing longer than a page is read page by page")

    def test_a_missing_directory_is_empty(self):
        code, out, err = run("filer_dirs.py", self.f.url + "/nowhere", "v1-")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), [])

    def test_red_control_a_failing_filer_is_not_an_empty_list(self):
        f = FakeFiler({"/chunks": []}, fail="/chunks")
        self.addCleanup(f.close)
        code, out, _ = run("filer_dirs.py", f.url + "/chunks", "v1-")
        self.assertNotEqual(code, 0)
        self.assertEqual(out.strip(), "")


class FilerFiles(unittest.TestCase):
    """filer_files.py DIR: every file below DIR, as sorted paths relative to
    it, through every page and subdirectory; a missing DIR is empty."""

    def setUp(self):
        self.f = FakeFiler({
            "/chunks/v1-aaaa": [("HEAD", False), ("snap", True), ("wal 1", True), ("z", False)],
            "/chunks/v1-aaaa/snap": [("s1", False), ("s2", False), ("s3", False)],
            "/chunks/v1-aaaa/wal 1": [("seg", False)],
        })
        self.addCleanup(self.f.close)

    def test_recursive_and_paged(self):
        code, out, err = run("filer_files.py", self.f.url + "/chunks/v1-aaaa")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), ["HEAD", "snap/s1", "snap/s2", "snap/s3", "wal 1/seg", "z"])

    def test_a_missing_directory_is_empty(self):
        code, out, err = run("filer_files.py", self.f.url + "/chunks/v9-0000")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), [])

    def test_red_control_a_failing_subdirectory_fails_the_listing(self):
        f = FakeFiler({"/r": [("a", True)], "/r/a": [("x", False)]}, fail="/r/a")
        self.addCleanup(f.close)
        code, _, _ = run("filer_files.py", f.url + "/r")
        self.assertNotEqual(code, 0)


class FakeHolder:
    """A holder's GET /status/durable?volume=V answering body."""

    def __init__(self, body):
        holder = self
        self.queries = []

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                holder.queries.append(self.path)
                b = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class HolderCounters(unittest.TestCase):
    """holder_counters.py ADDR VOLUME: the holder's process identity,
    HEAD-write counters by cause and last maintenance pass, the counters
    null when the holder sent none (never zero)."""

    def holder(self, body):
        h = FakeHolder(body)
        self.addCleanup(h.close)
        return h

    def test_the_counters_and_the_last_pass(self):
        h = self.holder({"ProcessID": "p1", "Volumes": [{"VolumeID": "v1", "HeadWrites": {"clean-begin": 2}, "UnknownOutcome": {},
                                                          "Chunk": {"Maintenance": {"passesOk": 3, "lastPass": {"atNs": 5}}}}]})
        code, out, err = run("holder_counters.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"ProcessID": "p1", "HeadWrites": {"clean-begin": 2}, "UnknownOutcome": {},
                                           "LastPass": {"atNs": 5}, "PassesOk": 3, "Running": None})
        self.assertEqual(h.queries, ["/status/durable?volume=v1"])

    def test_red_control_counters_not_sent_are_null_not_zero(self):
        h = self.holder({"Volumes": [{"VolumeID": "v1"}]})
        code, out, err = run("holder_counters.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"ProcessID": None, "HeadWrites": None, "UnknownOutcome": None, "LastPass": None, "PassesOk": None, "Running": None})

    def test_a_running_pass(self):
        h = self.holder({"ProcessID": "p1", "Volumes": [{"VolumeID": "v1", "Chunk": {"Maintenance": {"passesOk": 3, "inProgress": True, "currentStartNs": 77}}}]})
        code, out, err = run("holder_counters.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)["Running"], {"inProgress": True, "currentStartNs": 77})

    def test_red_control_not_one_entry_of_the_volume_fails(self):
        for vols in ([], [{"VolumeID": "v2"}], [{"VolumeID": "v1"}, {"VolumeID": "v1"}]):
            h = self.holder({"Volumes": vols})
            code, out, _ = run("holder_counters.py", h.addr, "v1")
            self.assertNotEqual(code, 0, vols)
            self.assertEqual(out.strip(), "")


class FakeStatus:
    """A holder status listener answering GET /status/durable?volume=V with
    body (a dict), or code 404 for any other volume."""

    def __init__(self, vol, body):
        outer = self

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                u = urllib.parse.urlparse(self.path)
                q = urllib.parse.parse_qs(u.query)
                if u.path != "/status/durable" or q.get("volume") != [vol]:
                    self.send_response(404)
                    self.end_headers()
                    return
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(data)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class HolderMaintenance(unittest.TestCase):
    """holder_maintenance.py ADDR VOLUME: the holder's maintenance loop from
    GET /status/durable (Volumes[].Chunk.Maintenance of that volume), as
    {"maintenance": {...the fields..., "present": true}}; a status without
    it is {"maintenance": {"present": false}}; an unreachable or 404 status
    fails."""

    PASS = {"passesOk": 2, "inProgress": False, "currentStartNs": 0,
            "lastPass": {"atNs": 7, "planned": 9, "removed": 0, "removedRoots": 0, "removedSegments": 0, "error": ""}}

    def status(self, vol, entries):
        f = FakeStatus(vol, {"VolumeID": vol, "VolumeCount": len(entries), "Volumes": entries})
        self.addCleanup(f.close)
        return f

    def test_reads_the_volumes_maintenance(self):
        f = self.status("v1", [{"VolumeID": "v1", "Chunk": {"Maintenance": self.PASS}}])
        code, out, err = run("holder_maintenance.py", f.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"maintenance": dict(self.PASS, present=True)})

    def test_a_status_without_the_field_is_not_present(self):
        # Product main before the maintenance status: no Chunk.Maintenance.
        f = self.status("v1", [{"VolumeID": "v1", "Chunk": {}}])
        code, out, err = run("holder_maintenance.py", f.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"maintenance": {"present": False}})

    def test_red_another_volumes_entry_is_not_read(self):
        f = self.status("v1", [{"VolumeID": "v2", "Chunk": {"Maintenance": self.PASS}}])
        code, out, _ = run("holder_maintenance.py", f.addr, "v1")
        self.assertEqual(json.loads(out), {"maintenance": {"present": False}})

    def test_red_a_volume_the_host_does_not_serve_fails(self):
        f = self.status("v1", [{"VolumeID": "v1", "Chunk": {"Maintenance": self.PASS}}])
        code, _, _ = run("holder_maintenance.py", f.addr, "v9")
        self.assertNotEqual(code, 0)


class HolderServing(unittest.TestCase):
    """holder_serving.py ADDR VOLUME HOST: serving only when the holder's
    /status names VOLUME with FrontendPrimaryReady AND one process holds the
    status port, the same before and after the status read (its pid and
    start time printed, look named); nothing on the port: look
    nothing_listening; HOST echoed."""

    def setUp(self):
        import shutil
        if not os.path.exists("/proc/self/stat") or shutil.which("ss") is None:
            self.skipTest("needs /proc and ss (Linux)")

    def status(self, body):
        f = FakeStatusPath(body)
        self.addCleanup(f.close)
        return f

    def test_serving_names_the_listener(self):
        f = self.status({"VolumeID": "v1", "FrontendPrimaryReady": True})
        code, out, err = run("holder_serving.py", f.addr, "v1", "host0")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual((got["host"], got["serving"], got["pid"], got["look"]), ("host0", True, os.getpid(), "named"))
        self.assertTrue(got["start"])

    def test_red_not_ready_or_another_volume_is_not_serving(self):
        for body in ({"VolumeID": "v1", "FrontendPrimaryReady": False}, {"VolumeID": "v2", "FrontendPrimaryReady": True}):
            f = self.status(body)
            code, out, err = run("holder_serving.py", f.addr, "v1", "host1")
            self.assertEqual(code, 0, err)
            self.assertEqual((json.loads(out)["serving"], json.loads(out)["look"]), (False, "named"), body)

    def test_red_two_named_processes_are_owner_multiple(self):
        # The status port's listening socket shared with a child process
        # (inherited): ss names two pids on it. The look saw them: could not
        # look, look_reason owner_multiple (the product's), never
        # owner_unnamed (the runner blind). Linux only (ss, /proc).
        f = self.status({"VolumeID": "v1", "FrontendPrimaryReady": True})
        fd = f.srv.socket.fileno()
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"], pass_fds=(fd,))
        self.addCleanup(child.wait)
        self.addCleanup(child.kill)
        code, out, err = run("holder_serving.py", f.addr, "v1", "host1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"host": "host1", "serving": False, "pid": None, "start": None,
                                           "look": "could_not_look", "look_reason": "owner_multiple"})

    def test_red_nothing_listening_is_not_serving_and_names_no_pid(self):
        code, out, err = run("holder_serving.py", "127.0.0.1:9", "v1", "host1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"host": "host1", "serving": False, "pid": None, "start": None, "look": "nothing_listening"})


class FakeStatusPath:
    """GET /status?volume=... answering body, on a port of this process."""

    def __init__(self, body):
        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                b = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()



class HolderReady(unittest.TestCase):
    """holder_ready.py ADDR VOLUME: the holder's readiness from its own GET
    /status: ready only when the answer names VOLUME with
    FrontendPrimaryReady; NotReadyReason and MasterWait as they come; no
    answer is answered false and ready false (exit 0: a holder that does not
    answer is not ready)."""

    def status(self, body):
        f = FakeStatusPath(body)
        self.addCleanup(f.close)
        return f

    def test_ready(self):
        f = self.status({"VolumeID": "v1", "FrontendPrimaryReady": True, "AuthorityRole": "primary", "Epoch": 3})
        code, out, err = run("holder_ready.py", f.addr, "v1")
        self.assertEqual(code, 0, err)
        st = json.loads(out)["status"]
        self.assertEqual((st["answered"], st["ready"], st["not_ready_reason"], st["epoch"]), (True, True, "", 3))

    def test_a_fence_names_its_reason(self):
        mw = {"Reason": "unreachable", "SinceMs": 5}
        f = self.status({"VolumeID": "v1", "FrontendPrimaryReady": False, "NotReadyReason": "lease_not_held", "MasterWait": mw})
        code, out, err = run("holder_ready.py", f.addr, "v1")
        self.assertEqual(code, 0, err)
        st = json.loads(out)["status"]
        self.assertEqual((st["answered"], st["ready"], st["not_ready_reason"], st["master_wait"]), (True, False, "lease_not_held", mw))

    def test_red_another_volume_is_not_this_volumes_answer(self):
        # A status naming v2 while v1 is asked: not answered for v1, its
        # readiness and reason not copied, the error says why.
        f = self.status({"VolumeID": "v2", "FrontendPrimaryReady": False, "NotReadyReason": "lease_not_held"})
        code, out, _ = run("holder_ready.py", f.addr, "v1")
        st = json.loads(out)["status"]
        self.assertEqual((code, st["answered"], st["ready"], st["not_ready_reason"], st["volume_id"]), (0, False, False, None, "v2"))
        self.assertIn("names volume 'v2', not 'v1'", st["error"])

    def test_the_status_listeners_owner_is_recorded(self):
        import shutil
        if not os.path.exists("/proc/self/stat") or shutil.which("ss") is None:
            self.skipTest("needs /proc and ss (Linux)")
        f = self.status({"VolumeID": "v1", "FrontendPrimaryReady": True})
        code, out, err = run("holder_ready.py", f.addr, "v1")
        st = json.loads(out)["status"]
        # The fake listener is this test process: its pid, and its start time from /proc.
        with open("/proc/self/stat") as s:
            mine = s.read()
        self.assertEqual((st["owner_pid"], st["owner_start"]), (str(os.getpid()), mine[mine.rindex(")") + 2:].split()[19]))

    def test_red_no_answer_is_not_ready(self):
        f = self.status({})
        addr = f.addr
        f.close()
        code, out, _ = run("holder_ready.py", addr, "v1")
        st = json.loads(out)["status"]
        self.assertEqual((code, st["answered"], st["ready"]), (0, False, False))
        self.assertNotEqual(st["error"], "")


class FakeChunkStatus:
    """GET /status/chunk answering (HTTP status, raw body bytes) on a port of
    this process; any other path is 404. It records the queries."""

    def __init__(self, code, raw, ctype="application/json"):
        outer = self
        self.queries = []

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                outer.queries.append(self.path)
                c, b = (code, raw) if urllib.parse.urlparse(self.path).path == "/status/chunk" else (404, b"404 page not found\n")
                self.send_response(c)
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class HolderChunkStatus(unittest.TestCase):
    """holder_chunk_status.py ADDR VOLUME: the holder's chunk store usage
    from its own GET /status/chunk?volume=VOLUME, one request, as the typed
    object chunk. metadata_guard is the answer's field as sent, and
    metadata_guard_present says whether it was sent: the product omits it
    when the catalog ran no probe, and that absence must stay apart from an
    empty value and from no answer. Exit 0 with one JSON object always."""

    USAGE = {"snapshots": 1, "dependents": 2, "own_chunks": 3, "foreign_chunks": 4}

    def chunk(self, code, body, ctype="application/json"):
        raw = body if isinstance(body, bytes) else json.dumps(body).encode()
        f = FakeChunkStatus(code, raw, ctype)
        self.addCleanup(f.close)
        return f

    def read(self, f, vol="v1"):
        code, out, err = run("holder_chunk_status.py", f if isinstance(f, str) else f.addr, vol)
        self.assertEqual(code, 0, err)
        lines = [l for l in out.splitlines() if l.strip()]
        self.assertEqual(len(lines), 1, out)
        return json.loads(lines[0])["chunk"]

    def test_the_guard_filer_chunk_condition(self):
        body = dict(self.USAGE, metadata_guard="filer_chunk_condition")
        f = self.chunk(200, body)
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["http_status"], ch["metadata_guard"], ch["metadata_guard_present"], ch["error"]),
                         (True, 200, "filer_chunk_condition", True, ""))
        self.assertEqual(ch["body"], body)
        self.assertEqual(f.queries, ["/status/chunk?volume=v1"])

    def test_the_guard_page_reread_only(self):
        f = self.chunk(200, dict(self.USAGE, metadata_guard="page_reread_only"))
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["metadata_guard"], ch["metadata_guard_present"]), (True, "page_reread_only", True))

    def test_red_an_absent_guard_is_not_present_and_not_empty(self):
        # The catalog ran no probe: the product omits the field. Recorded
        # as not present with no value, never as the empty string, so a
        # judge reads UNKNOWN and not a guard.
        f = self.chunk(200, dict(self.USAGE))
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["metadata_guard_present"]), (True, False))
        self.assertIsNone(ch["metadata_guard"])
        self.assertEqual(ch["body"], self.USAGE)

    def test_an_empty_guard_sent_is_present_and_empty(self):
        # Not what the product sends (it omits an empty one), but if sent it
        # is recorded as sent: present, value "", apart from absent.
        f = self.chunk(200, dict(self.USAGE, metadata_guard=""))
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["metadata_guard"], ch["metadata_guard_present"]), (True, "", True))

    def test_red_a_404_for_a_volume_not_served_is_unreadable(self):
        # The product's refusal of another volume: 404 with its JSON error
        # body. Not answered, no guard taken from it, its code recorded.
        f = self.chunk(404, {"code": "volume_not_served", "message": "volume \"v1\" not served by this host (serves \"v2\")", "retryable": False})
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["http_status"], ch["code"], ch["metadata_guard"], ch["metadata_guard_present"]),
                         (False, 404, "volume_not_served", None, False))
        self.assertIn("HTTP 404", ch["error"])

    def test_red_a_route_not_there_is_unreadable(self):
        # A holder without the chunk control endpoint: the mux's plain 404.
        f = self.chunk(404, b"404 page not found\n", "text/plain")
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["http_status"], ch["code"], ch["metadata_guard"], ch["metadata_guard_present"]),
                         (False, 404, None, None, False))
        self.assertIn("HTTP 404", ch["error"])

    def test_red_a_non_json_answer_is_unreadable(self):
        f = self.chunk(200, b"<html>not json</html>", "text/html")
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["http_status"], ch["metadata_guard"], ch["metadata_guard_present"], ch["body"]),
                         (False, 200, None, False, None))
        self.assertNotEqual(ch["error"], "")

    def test_red_a_json_answer_not_an_object_is_unreadable(self):
        f = self.chunk(200, ["metadata_guard", "filer_chunk_condition"])
        ch = self.read(f)
        self.assertEqual((ch["answered"], ch["metadata_guard"], ch["metadata_guard_present"]), (False, None, False))
        self.assertIn("not a JSON object", ch["error"])

    def test_red_connection_refused_is_unreadable(self):
        f = FakeChunkStatus(200, b"{}")
        addr = f.addr
        f.close()
        ch = self.read(addr)
        self.assertEqual((ch["answered"], ch["http_status"], ch["metadata_guard"], ch["metadata_guard_present"], ch["body"]),
                         (False, None, None, False, None))
        self.assertNotEqual(ch["error"], "")


class FakeProxyControl:
    """The filer proxy's control endpoint (POST /arm, POST /disarm, GET
    /state) on a port of this process: each answer is (HTTP status, body)
    from answer(method, path, query); it records the requests."""

    def __init__(self, answer):
        outer = self
        self.requests = []

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def reply(self, method):
                u = urllib.parse.urlparse(self.path)
                q = {k: v[0] for k, v in urllib.parse.parse_qs(u.query, keep_blank_values=True).items()}
                outer.requests.append((method, u.path, q))
                c, b = answer(method, u.path, q)
                raw = b if isinstance(b, bytes) else json.dumps(b).encode()
                self.send_response(c)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def do_GET(self):
                self.reply("GET")

            def do_POST(self):
                self.reply("POST")

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


def proxy_echo(method, path, q):
    """The proxy's own answers (packs/v3block/filerproxy/main.go control)."""
    if path == "/arm":
        if method != "POST":
            return 405, {"error": "POST only"}
        if q.get("mode") not in ("hold", "strip_condition"):
            return 400, {"error": "mode must be hold or strip_condition"}
        return 200, {"outcome": "ok", "mode": q["mode"], "n": int(q["n"]), "dir": q.get("dir", ""),
                     "name": q.get("name", ""), "peer": q.get("peer", "")}
    if path == "/disarm":
        return 200, {"outcome": "ok"}
    if path == "/state":
        return 200, {"arms": [], "touched": {"hold": 1}}
    return 404, b"404 page not found\n"


class FilerProxyControl(unittest.TestCase):
    """filer_proxy.py arm|disarm|state|record: the filer fault proxy's control
    and record as typed answers, one JSON object {"proxy": {...}} and exit 0
    always. An arm is ok only when the proxy answered 200 with outcome ok and
    echoed what was asked; refused when it refused the arm (a 4xx with its
    error: nothing armed); unknown otherwise (no answer, an answer that does
    not echo the request)."""

    def control(self, answer=proxy_echo):
        f = FakeProxyControl(answer)
        self.addCleanup(f.close)
        return f

    def proxy(self, *args):
        code, out, err = run("filer_proxy.py", *args)
        self.assertEqual(code, 0, err)
        lines = [l for l in out.splitlines() if l.strip()]
        self.assertEqual(len(lines), 1, out)
        return json.loads(lines[0])["proxy"]

    def test_arm_a_hold_on_a_path_for_one_caller(self):
        f = self.control()
        p = self.proxy("arm", f.addr, "hold", "1", "UpdateEntry", "/x2/v001-0a1b2c3d", "HEAD", "cli")
        self.assertEqual((p["outcome"], p["http_status"], p["mode"], p["n"], p["dir"], p["name"], p["peer"], p["error"]),
                         ("ok", 200, "hold", 1, "/x2/v001-0a1b2c3d", "HEAD", "cli", ""))
        self.assertEqual(f.requests, [("POST", "/arm", {"mode": "hold", "n": "1", "methods": "UpdateEntry",
                                                        "dir": "/x2/v001-0a1b2c3d", "name": "HEAD", "peer": "cli"})])

    def test_arm_strip_every_condition_sends_no_filter(self):
        f = self.control()
        p = self.proxy("arm", f.addr, "strip_condition", "0", "", "", "", "")
        self.assertEqual((p["outcome"], p["mode"], p["n"], p["dir"], p["name"], p["peer"]), ("ok", "strip_condition", 0, "", "", ""))
        self.assertEqual(f.requests, [("POST", "/arm", {"mode": "strip_condition", "n": "0"})])

    def test_red_an_arm_the_proxy_refused_is_refused(self):
        f = self.control(lambda m, p, q: (400, {"error": "hold needs n >= 1"}))
        p = self.proxy("arm", f.addr, "hold", "0", "UpdateEntry", "", "", "")
        self.assertEqual((p["outcome"], p["http_status"]), ("refused", 400))
        self.assertIn("hold needs n >= 1", p["error"])

    def test_red_an_answer_that_does_not_echo_the_arm_is_unknown(self):
        f = self.control(lambda m, p, q: (200, {"outcome": "ok", "mode": "hold", "n": 1, "dir": "/other", "name": "HEAD", "peer": "cli"}))
        p = self.proxy("arm", f.addr, "hold", "1", "UpdateEntry", "/x2/v001-0a1b2c3d", "HEAD", "cli")
        self.assertEqual(p["outcome"], "unknown")
        self.assertIn("echo", p["error"])

    def test_red_no_answer_is_unknown(self):
        f = FakeProxyControl(proxy_echo)
        addr = f.addr
        f.close()
        p = self.proxy("arm", addr, "hold", "1", "UpdateEntry", "", "", "")
        self.assertEqual((p["outcome"], p["http_status"]), ("unknown", None))
        self.assertNotEqual(p["error"], "")

    def test_disarm(self):
        f = self.control()
        p = self.proxy("disarm", f.addr)
        self.assertEqual((p["outcome"], p["http_status"]), ("ok", 200))
        self.assertEqual(f.requests, [("POST", "/disarm", {})])

    def test_red_a_disarm_not_answered_ok_is_unknown(self):
        f = self.control(lambda m, p, q: (500, b"boom"))
        self.assertEqual(self.proxy("disarm", f.addr)["outcome"], "unknown")

    def test_state(self):
        f = self.control()
        p = self.proxy("state", f.addr)
        self.assertEqual((p["answered"], p["arms"], p["touched"]), (True, [], {"hold": 1}))

    def test_record_lines_as_written(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        rec = os.path.join(d.name, "proxy.jsonl")
        a = {"mode": "hold", "method": "UpdateEntry", "directory": "/x2/v001-0a1b2c3d", "name": "HEAD", "peer": "cli",
             "held": True, "applied_grpc_error": "", "applied_reply_error": "", "landed": True}
        b = {"mode": "strip_condition", "method": "UpdateEntry", "directory": "/d", "name": "HEAD", "peer": "",
             "applied_grpc_error": "", "applied_reply_error": "", "landed": True}
        wr(rec, (json.dumps(a) + "\n" + "not json\n" + json.dumps(b) + "\n").encode())
        p = self.proxy("record", rec)
        self.assertEqual((p["read"], p["lines"], p["count"], p["bad_lines"], p["truncated"]), (True, [a, b], 2, 1, False))
        p = self.proxy("record", rec, "1")
        self.assertEqual((p["read"], p["lines"], p["count"], p["truncated"]), (True, [a], 2, True))

    def test_red_a_missing_record_is_not_an_empty_one(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        p = self.proxy("record", os.path.join(d.name, "no-such-record.jsonl"))
        self.assertEqual((p["read"], p["lines"]), (False, None))
        self.assertNotEqual(p["error"], "")


BS = 4096


def fill_block(vol, rnd, lba):
    """The block chunk_fill.py (and v3_op_write) puts at lba in a round."""
    t = ("%s|%s|%d|" % (vol, rnd, lba)).encode()
    return (t * (BS // len(t) + 1))[:BS]


def fill_findings(data, chunks, cb, vol, rnd):
    """What is wrong with data as the fill of chunks chunks of cb blocks:
    each chunk's first block must be its own block, every other byte zero,
    and nothing past the chunks. The test's checker of the fill."""
    f = []
    if len(data) != chunks * cb * BS:
        f.append("size %d, want %d" % (len(data), chunks * cb * BS))
    written = []
    for i in range(len(data) // BS):
        blk = data[i * BS:(i + 1) * BS]
        if blk.count(0) != BS:
            written.append(i)
    want = [k * cb for k in range(chunks)]
    if written != want:
        f.append("blocks written at lbas %s, want %s" % (written[:8], want[:8]))
    for k in range(chunks):
        lba = k * cb
        if data[lba * BS:(lba + 1) * BS] != fill_block(vol, rnd, lba):
            f.append("chunk %d (lba %d) does not hold its block" % (k, lba))
    return f


def fill_digest(chunks, cb, vol, rnd):
    return hashlib.sha256("".join(hashlib.sha256(fill_block(vol, rnd, k * cb)).hexdigest() + "\n"
                                  for k in range(chunks)).encode()).hexdigest()


class ChunkFill(unittest.TestCase):
    """chunk_fill.py DEV CHUNKS CHUNK_BLOCKS VOLUME ROUND: one distinct block
    at the start of every chunk, nothing else, in one process; the device
    must be exactly CHUNKS chunks; stdout the digest of the blocks."""

    def device(self, d, nbytes):
        path = os.path.join(d, "dev")
        with open(path, "wb") as f:
            f.truncate(nbytes)
        return path

    def test_exactly_one_block_per_chunk(self):
        for chunks, cb in ((8, 4), (3, 1024)):
            with tempfile.TemporaryDirectory() as d:
                dev = self.device(d, chunks * cb * BS)
                code, out, err = run("chunk_fill.py", dev, str(chunks), str(cb), "v1", "p2")
                self.assertEqual(code, 0, err)
                self.assertEqual(fill_findings(rd(dev), chunks, cb, "v1", "p2"), [])
                self.assertEqual(out.strip(), fill_digest(chunks, cb, "v1", "p2"))

    def test_each_block_is_distinct_and_v3_op_writes_content(self):
        blocks = {fill_block("v1", "p2", k * 1024) for k in range(64)}
        self.assertEqual(len(blocks), 64)
        # The tag v3_op_write repeats for that lba and round (actions.json input.text).
        self.assertEqual(fill_block("v1", "p2", 2048), (b"v1|p2|2048|" * 400)[:BS])

    def test_red_control_a_missing_chunk_is_caught(self):
        # The count off: the last chunk's block not written.
        with tempfile.TemporaryDirectory() as d:
            dev = self.device(d, 8 * 4 * BS)
            run("chunk_fill.py", dev, "8", "4", "v1", "p2")
            data = bytearray(rd(dev))
            data[7 * 4 * BS:(7 * 4 + 1) * BS] = bytes(BS)
            self.assertNotEqual(fill_findings(bytes(data), 8, 4, "v1", "p2"), [])

    def test_red_control_an_offset_off_by_one_block_is_caught(self):
        with tempfile.TemporaryDirectory() as d:
            dev = self.device(d, 8 * 4 * BS)
            run("chunk_fill.py", dev, "8", "4", "v1", "p2")
            data = bytearray(rd(dev))
            blk = bytes(data[2 * 4 * BS:(2 * 4 + 1) * BS])
            data[2 * 4 * BS:(2 * 4 + 1) * BS] = bytes(BS)
            data[(2 * 4 + 1) * BS:(2 * 4 + 2) * BS] = blk
            self.assertNotEqual(fill_findings(bytes(data), 8, 4, "v1", "p2"), [])

    def test_red_control_an_extra_block_is_caught(self):
        with tempfile.TemporaryDirectory() as d:
            dev = self.device(d, 8 * 4 * BS)
            run("chunk_fill.py", dev, "8", "4", "v1", "p2")
            data = bytearray(rd(dev))
            data[3 * BS:4 * BS] = fill_block("v1", "p2", 3)
            self.assertNotEqual(fill_findings(bytes(data), 8, 4, "v1", "p2"), [])

    def test_red_control_a_device_of_another_size_is_not_written(self):
        for nbytes in (8 * 4 * BS + BS, 8 * 4 * BS - BS):
            with tempfile.TemporaryDirectory() as d:
                dev = self.device(d, nbytes)
                code, out, err = run("chunk_fill.py", dev, "8", "4", "v1", "p2")
                self.assertEqual(code, 2, err)
                self.assertEqual(out.strip(), "")
                self.assertEqual(rd(dev).count(0), nbytes, "written although the size is wrong")

    def test_red_control_no_chunks_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            dev = self.device(d, 4 * BS)
            code, _, _ = run("chunk_fill.py", dev, "0", "4", "v1", "p2")
            self.assertEqual(code, 2)
            self.assertEqual(rd(dev).count(0), 4 * BS)


class FakeRoutes:
    """A holder answering each GET path in routes (a dict: path -> body, or
    an int HTTP status), 404 for any other; it records the queries."""

    def __init__(self, routes):
        outer = self
        self.queries = []

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                outer.queries.append(self.path)
                u = urllib.parse.urlparse(self.path)
                body = routes.get(u.path, 404)
                if isinstance(body, int):
                    self.send_response(body)
                    self.end_headers()
                    return
                b = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class HolderMetrics(unittest.TestCase):
    """holder_metrics.py ADDR VOLUME: /status Memory and FormatLevel and
    /status/durable Chunk.Stats of the volume, each null with why in Unread
    when the holder did not answer or did not send it (never zero); always
    one JSON object."""

    MEM = {"HeapAllocBytes": 10, "HeapInuseBytes": 11, "HeapSysBytes": 12, "HeapReleasedBytes": 0, "SoftLimitBytes": -1, "RSSBytes": 20, "AnonymousRSSBytes": 15}
    STATS = {"CutSeq": 3, "DirtyChunks": 0, "KnownZeroChunks": 4, "LastCut": {"CandidateChunks": 2, "UploadedChunks": 1, "BarrierPauseNs": 99}}

    def holder(self, routes):
        h = FakeRoutes(routes)
        self.addCleanup(h.close)
        return h

    def test_both_sources(self):
        h = self.holder({"/status": {"Memory": self.MEM, "FormatLevel": 1}, "/status/durable": {"Volumes": [{"VolumeID": "v2"}, {"VolumeID": "v1", "Chunk": {"Stats": self.STATS}}]}})
        code, out, err = run("holder_metrics.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"Memory": self.MEM, "ChunkStats": self.STATS, "FormatLevel": 1, "Unread": {}})
        self.assertEqual(sorted(h.queries), ["/status/durable?volume=v1", "/status?volume=v1"])

    def test_red_control_a_status_without_memory_is_null_not_zero(self):
        h = self.holder({"/status": {"VolumeID": "v1"}, "/status/durable": {"Volumes": [{"VolumeID": "v1", "Chunk": {}}]}})
        code, out, err = run("holder_metrics.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertIsNone(got["Memory"])
        self.assertIsNone(got["ChunkStats"])
        self.assertIsNone(got["FormatLevel"])
        self.assertEqual(sorted(got["Unread"]), ["ChunkStats", "FormatLevel", "Memory"])

    def test_red_control_a_format_level_that_is_not_a_level_is_null(self):
        # A build before the format gate sends no FormatLevel; a value that
        # is not a non-negative integer is not read as one.
        for bad in (True, "1", -1, 1.5, None):
            h = self.holder({"/status": {"Memory": self.MEM, "FormatLevel": bad}, "/status/durable": {"Volumes": [{"VolumeID": "v1", "Chunk": {"Stats": self.STATS}}]}})
            code, out, err = run("holder_metrics.py", h.addr, "v1")
            self.assertEqual(code, 0, err)
            got = json.loads(out)
            self.assertIsNone(got["FormatLevel"], bad)
            self.assertEqual(got["Memory"], self.MEM)
            self.assertIn("FormatLevel", got["Unread"])

    def test_red_control_one_failing_route_keeps_the_other(self):
        h = self.holder({"/status": 500, "/status/durable": {"Volumes": [{"VolumeID": "v1", "Chunk": {"Stats": self.STATS}}]}})
        code, out, err = run("holder_metrics.py", h.addr, "v1")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual((got["Memory"], got["ChunkStats"]), (None, self.STATS))
        self.assertIn("/status", got["Unread"]["Memory"])

    def test_red_control_not_one_entry_of_the_volume_is_not_read(self):
        for vols in ([], [{"VolumeID": "v2", "Chunk": {"Stats": self.STATS}}], [{"VolumeID": "v1", "Chunk": {"Stats": self.STATS}}] * 2):
            h = self.holder({"/status": {"Memory": self.MEM}, "/status/durable": {"Volumes": vols}})
            code, out, err = run("holder_metrics.py", h.addr, "v1")
            self.assertEqual(code, 0, err)
            got = json.loads(out)
            self.assertIsNone(got["ChunkStats"], vols)
            self.assertIn("entries for v1", got["Unread"]["ChunkStats"])

    def test_red_control_nothing_listening(self):
        code, out, err = run("holder_metrics.py", "127.0.0.1:9", "v1")
        self.assertEqual(code, 0, err)
        got = json.loads(out)
        self.assertEqual((got["Memory"], got["ChunkStats"]), (None, None))


class FilerHeadSize(unittest.TestCase):
    """filer_head_size.py DIR: HEAD's FileSize in the filer listing of the
    volume's store directory; no directory or no HEAD: entry null; an entry
    without a FileSize: no bytes (never zero); a failing filer fails."""

    def filer(self, tree, **kw):
        f = FakeFiler(tree, **kw)
        self.addCleanup(f.close)
        return f

    def test_the_head_entrys_size(self):
        f = self.filer({"/v0/v1-0123abcd": [("HEAD", False, {"FileSize": 321}), ("VOLUME", False, {"FileSize": 90}), ("pool", True)]}, page=1000)
        code, out, err = run("filer_head_size.py", f.url + "/v0/v1-0123abcd")
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"entry": {"bytes": 321}})
        self.assertEqual(f.queries[0][1].get("namePattern"), ["HEAD"])

    def test_no_directory_or_no_head(self):
        f = self.filer({"/v0/v1-0123abcd": [("VOLUME", False, {"FileSize": 90})]})
        for d in ("/v0/v1-0123abcd", "/v0/v9-00000000"):
            code, out, err = run("filer_head_size.py", f.url + d)
            self.assertEqual(code, 0, err)
            self.assertEqual(json.loads(out), {"entry": None}, d)

    def test_red_control_a_head_without_a_size_is_not_zero(self):
        for extra in ({}, {"FileSize": None}, {"FileSize": "321"}, {"FileSize": True}):
            f = self.filer({"/v0/d": [("HEAD", False, extra)]})
            code, out, err = run("filer_head_size.py", f.url + "/v0/d")
            self.assertEqual(code, 0, err)
            self.assertEqual(json.loads(out), {"entry": {}}, extra)

    def test_red_control_a_failing_filer_fails(self):
        f = self.filer({"/v0/d": [("HEAD", False, {"FileSize": 1})]}, fail="/v0/d")
        code, out, err = run("filer_head_size.py", f.url + "/v0/d")
        self.assertNotEqual(code, 0)
        self.assertEqual(out.strip(), "")
        self.assertIn("listing", err)


def run_env(script, env, *args):
    e = dict(os.environ)
    e.update(env)
    p = subprocess.run([sys.executable, "-I", os.path.join(SCRIPTS, script), *args],
                       capture_output=True, text=True, timeout=30, env=e)
    return p.returncode, p.stdout, p.stderr


class ProcPeak(unittest.TestCase):
    """proc_peak.py LEDGER NAME ADDR MODE: VmHWM and VmRSS of this run's OWNED
    process NAME (its last ledger record), only when it is the listener on
    ADDR's port and its start time matches; reset writes 5 to its clear_refs,
    its start checked right before and after; anything else is refused
    before any write, and a value not read is null with why, never zero."""

    STAT = "%d (block volume) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 %s 20 21\n"
    SS = "import os,sys\nl=os.environ.get('FAKE_SS_PIDS','')\nprint(' '.join('users:((\"p\",pid=%s,fd=3))' % p for p in l.split()), end='')\n"

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(__import__("shutil").rmtree, self.d, True)
        self.root = os.path.join(self.d, "proc")
        os.makedirs(self.root)
        wr(os.path.join(self.root, "uptime"), b"1234.56 99.0\n")
        self.ledger = os.path.join(self.d, "owned")
        wr(self.ledger, b"100 5 weed-master\n4000 600 blockvolume-a-v1\n4242 777 blockvolume-a-v1\n")
        ss = os.path.join(self.d, "ss.py")
        wr(ss, self.SS.encode())
        self.ss = '"%s" "%s"' % (sys.executable, ss)

    def proc(self, pid, start, status):
        d = os.path.join(self.root, str(pid))
        os.makedirs(d, exist_ok=True)
        wr(os.path.join(d, "status"), status.encode())
        wr(os.path.join(d, "stat"), (self.STAT % (pid, start)).encode())
        wr(os.path.join(d, "clear_refs"), b"")
        return d

    def peak(self, mode, listeners="4242", name="blockvolume-a-v1"):
        code, out, err = run_env("proc_peak.py", {"V0_PROC_ROOT": self.root, "V0_SS": self.ss, "FAKE_SS_PIDS": listeners},
                                 self.ledger, name, "127.0.0.1:20012", mode)
        self.assertEqual(code, 0, err)
        return json.loads(out)["proc"]

    def test_read_names_the_owned_process_and_its_peak(self):
        d = self.proc(4242, "777", "Name:\tblockvolume\nVmHWM:\t  204800 kB\nVmRSS:\t  102400 kB\n")
        got = self.peak("read")
        self.assertEqual({k: got[k] for k in ("pid", "start", "VmHWMBytes", "VmRSSBytes", "reset", "why")},
                         {"pid": 4242, "start": "777", "VmHWMBytes": 204800 * 1024, "VmRSSBytes": 102400 * 1024, "reset": False, "why": ""})
        self.assertIsInstance(got["now_ticks"], int)
        self.assertEqual(rd(os.path.join(d, "clear_refs")), b"", "a read reset the peak")

    def test_reset_writes_5_to_the_owned_clear_refs(self):
        d = self.proc(4242, "777", "VmHWM:\t 10 kB\nVmRSS:\t 5 kB\n")
        got = self.peak("reset")
        self.assertTrue(got["reset"], got)
        self.assertEqual(rd(os.path.join(d, "clear_refs")), b"5")

    def test_red_control_a_foreign_listener_is_never_written(self):
        # Another process holds the port: refused before any write, and its
        # clear_refs (and the owned one's) stay untouched.
        own = self.proc(4242, "777", "VmHWM:\t 10 kB\n")
        foreign = self.proc(5555, "900", "VmHWM:\t 10 kB\n")
        for listeners in ("5555", "4242 5555", ""):
            got = self.peak("reset", listeners=listeners)
            self.assertEqual((got["pid"], got["VmHWMBytes"], got["reset"]), (None, None, False), listeners)
            self.assertIn("not the owned", got["why"])
        self.assertEqual((rd(os.path.join(foreign, "clear_refs")), rd(os.path.join(own, "clear_refs"))), (b"", b""))

    def test_red_control_a_replaced_or_reused_pid_is_never_written(self):
        # The pid listens, but its start time is not the owned one's.
        d = self.proc(4242, "999", "VmHWM:\t 10 kB\n")
        got = self.peak("reset")
        self.assertEqual((got["pid"], got["VmHWMBytes"], got["reset"]), (None, None, False))
        self.assertIn("replaced", got["why"])
        self.assertEqual(rd(os.path.join(d, "clear_refs")), b"")

    def test_red_control_unreadable_or_unowned_identity(self):
        d = self.proc(4242, "777", "VmHWM:\t 10 kB\n")
        got = self.peak("reset", name="blockmaster")   # not in the ledger
        self.assertEqual((got["pid"], got["reset"]), (None, False))
        self.assertIn("not in the ownership ledger", got["why"])
        os.remove(os.path.join(d, "stat"))
        got = self.peak("reset")
        self.assertEqual((got["pid"], got["reset"]), (None, False))
        self.assertEqual(rd(os.path.join(d, "clear_refs")), b"")

    def test_fd_count_and_threads_of_the_owned_process(self):
        # The owned process's open file descriptors (entries of /proc/PID/fd)
        # and OS threads (its status Threads line), read with its identity.
        d = self.proc(4242, "777", "Name:\tblockvolume\nThreads:\t12\nVmHWM:\t 10 kB\nVmRSS:\t 5 kB\n")
        os.makedirs(os.path.join(d, "fd"))
        for i in range(41):
            wr(os.path.join(d, "fd", str(i)), b"")
        got = self.peak("read")
        self.assertEqual((got["pid"], got["FDCount"], got["Threads"], got["why"]), (4242, 41, 12, ""))

    def test_red_control_unread_fds_or_threads_are_null_not_zero(self):
        # No fd directory and no Threads line: each null, its why in Unread;
        # the identity and the peak still read.
        self.proc(4242, "777", "VmHWM:\t 10 kB\n")
        got = self.peak("read")
        self.assertEqual((got["pid"], got["FDCount"], got["Threads"], got["VmHWMBytes"]), (4242, None, None, 10240))
        self.assertIn("FDCount", got["Unread"])
        self.assertIn("Threads", got["Unread"])
        # A refused identity reads neither.
        got = self.peak("read", name="blockmaster")
        self.assertEqual((got["FDCount"], got["Threads"]), (None, None))

    def test_identity_state_owned_absent_or_unread(self):
        # owned: the identity holds; absent: the owned process is positively
        # not there (not in the ledger, not the port's listener, its pid
        # reused); unread: the identity could not be read.
        self.proc(4242, "777", "Threads:\t3\nVmHWM:\t 10 kB\n")
        self.assertEqual(self.peak("read")["state"], "owned")
        self.assertEqual(self.peak("read", name="blockmaster")["state"], "absent")
        self.assertEqual(self.peak("read", listeners="5555")["state"], "absent")
        self.assertEqual(self.peak("read", listeners="")["state"], "absent")
        self.proc(4242, "999", "VmHWM:\t 10 kB\n")
        self.assertEqual(self.peak("read")["state"], "absent")
        os.remove(self.ledger)
        got = self.peak("read")
        self.assertEqual((got["state"], got["pid"]), ("unread", None))

    def test_red_control_no_peak_line_is_null_not_zero(self):
        d = self.proc(4242, "777", "Name:\tx\nVmRSS:\t 5 kB\n")
        got = self.peak("reset")
        self.assertEqual((got["VmHWMBytes"], got["reset"]), (None, False))
        self.assertIn("no VmHWM", got["why"])
        self.assertEqual(rd(os.path.join(d, "clear_refs")), b"", "reset without a reading")

    def test_red_control_an_unknown_mode(self):
        self.proc(4242, "777", "VmHWM:\t 10 kB\n")
        got = self.peak("clear")
        self.assertEqual((got["pid"], got["reset"]), (None, False))
        self.assertIn("mode", got["why"])

    def test_the_listener_on_linux(self):
        import shutil
        if not os.path.exists("/proc/self/stat") or shutil.which("ss") is None:
            self.skipTest("needs /proc and ss (Linux)")
        f = FakeStatusPath({})
        self.addCleanup(f.close)
        st = open("/proc/self/stat").read()
        wr(self.ledger, ("%d %s blockvolume-a-v1\n" % (os.getpid(), st[st.rindex(")") + 2:].split()[19])).encode())
        code, out, err = run("proc_peak.py", self.ledger, "blockvolume-a-v1", f.addr, "read")
        self.assertEqual(code, 0, err)
        got = json.loads(out)["proc"]
        self.assertEqual(got["pid"], os.getpid(), got)
        self.assertGreater(got["VmHWMBytes"], 0)
        code, out, err = run("proc_peak.py", self.ledger, "blockvolume-a-v1", "127.0.0.1:9", "read")
        self.assertEqual(json.loads(out)["proc"]["pid"], None)


class FakeText:
    """GET /metrics answering text (or the HTTP status code when an int)."""

    def __init__(self, text):
        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                if isinstance(text, int) or self.path != "/metrics":
                    self.send_response(text if isinstance(text, int) else 404)
                    self.end_headers()
                    return
                b = text.encode()
                self.send_response(200)
                self.send_header("Content-Type", "text/plain")
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = "http://127.0.0.1:%d/metrics" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class FilerMetrics(unittest.TestCase):
    """filer_metrics.py URL: the filer's request counters (SeaweedFS_filer*
    _total samples) by name and labels; nothing else; a failing endpoint
    fails."""

    TEXT = "\n".join([
        "# HELP SeaweedFS_filerStore_request_total Counter of filer store requests.",
        "# TYPE SeaweedFS_filerStore_request_total counter",
        'SeaweedFS_filerStore_request_seconds_bucket{store="leveldb2",type="find",le="0.0001"} 3',
        'SeaweedFS_filerStore_request_seconds_count{store="leveldb2",type="find"} 4',
        'SeaweedFS_filerStore_request_total{store="leveldb2",type="find"} 4',
        'SeaweedFS_filerStore_request_total{store="leveldb2",type="insert"} 2',
        'SeaweedFS_filer_handler_total{type="dirList"} 1',
        'SeaweedFS_filer_request_total{code="200",type="GET"} 1.0',
        'SeaweedFS_filer_in_flight_requests{type="GET"} 0',
        'SeaweedFS_volumeServer_request_total{type="GET"} 9',
        "go_goroutines 40", ""])

    def test_the_counters_only(self):
        f = FakeText(self.TEXT)
        self.addCleanup(f.close)
        code, out, err = run("filer_metrics.py", f.url)
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out), {"counters": {
            'SeaweedFS_filerStore_request_total{store="leveldb2",type="find"}': 4,
            'SeaweedFS_filerStore_request_total{store="leveldb2",type="insert"}': 2,
            'SeaweedFS_filer_handler_total{type="dirList"}': 1,
            'SeaweedFS_filer_request_total{code="200",type="GET"}': 1}})

    def test_red_control_a_failing_endpoint_fails(self):
        f = FakeText(500)
        self.addCleanup(f.close)
        code, out, err = run("filer_metrics.py", f.url)
        self.assertNotEqual(code, 0)
        self.assertEqual(out.strip(), "")
        self.assertIn("metrics", err)


if __name__ == "__main__":
    unittest.main()
