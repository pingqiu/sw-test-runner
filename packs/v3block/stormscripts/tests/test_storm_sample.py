"""storm_sample.py HOLDERS OUT DURATION INTERVAL [METRICS_URL]: the storm's
sampler. A holder's values are its own only while its pid has the recorded
start time and holds its status port (checked before and after the reads);
anything not read, not sent or not valid is null with why, never zero; every
SeaweedFS_filer* family is kept by name, and a missing one stays missing;
each sweep has the interval as its budget, and holders it does not reach are
skipped, never read late under the sweep's timestamp."""

import http.server
import json
import os
import shutil
import socket
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "..", "scripts", "tests"))  # the pack scripts' fakes
import test_scripts  # noqa: E402
from test_scripts import FakeRoutes, FakeText, wr  # noqa: E402

SCRIPT = os.path.join(HERE, "..", "storm_sample.py")


def run_env(env, *args):
    e = dict(os.environ)
    e.update(env)
    p = test_scripts.subprocess.run([sys.executable, "-I", SCRIPT, *args], capture_output=True, text=True, timeout=60, env=e)
    return p.returncode, p.stdout, p.stderr

STAT = "%d (block volume) S 1 2 3 4 5 6 7 8 9 10 300 200 13 14 15 16 17 18 %s 20 21\n"
# The fake listener read: FAKE_SS_PIDS, or with FAKE_SS_SEQ (a file of lines)
# each call takes the next line (the last one repeats): a port handed over.
SS = """import os
l = os.environ.get('FAKE_SS_PIDS', '')
seq = os.environ.get('FAKE_SS_SEQ')
if seq:
    lines = open(seq).read().split()
    l = lines[0]
    if len(lines) > 1:
        open(seq, 'w').write(' '.join(lines[1:]))
print(' '.join('users:(("p",pid=%s,fd=3))' % p for p in l.split()), end='')
"""

DURABLE = {"Volumes": [{"VolumeID": "v001", "FrontierKnown": True, "HeadLSN": 41, "RetainedLSN": 40,
                        "Chunk": {"Stats": {"CutsOK": 7, "CutsFailed": 0, "CutsRefused": {"cut_busy": 2}, "CutsAborted": {},
                                            "CASUnknown": 0, "DirtyChunks": 3, "LastCutNs": 123, "LastCut": {"Uploaded": 1}}}}]}

METRICS = """# HELP x
SeaweedFS_filerStore_request_total{store="leveldb2",type="find"} 30
SeaweedFS_filerStore_request_total{store="leveldb2",type="insert"} 12
SeaweedFS_filerStore_request_seconds_bucket{store="leveldb2",type="find",le="0.001"} 20
SeaweedFS_filerStore_request_seconds_bucket{store="leveldb2",type="find",le="+Inf"} 30
SeaweedFS_filerStore_request_seconds_bucket{store="leveldb2",type="insert",le="0.001"} 2
SeaweedFS_filerStore_request_seconds_bucket{store="leveldb2",type="insert",le="+Inf"} 12
SeaweedFS_filerStore_request_seconds_sum{store="leveldb2",type="find"} 0.5
SeaweedFS_filerStore_request_seconds_count{store="leveldb2",type="find"} 30
SeaweedFS_volumeServer_request_total{type="read"} 99
"""


class SlowDurable:
    """A status server whose durable answer takes delay seconds."""

    def __init__(self, delay):
        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                time.sleep(delay)
                b = json.dumps(DURABLE).encode()
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b)

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class DribbleDurable:
    """A status server that sends its durable answer a few bytes at a time,
    every pause seconds: each read returns well within a socket timeout while
    the whole answer takes far longer than a sweep's read budget."""

    def __init__(self, pause, pieces):
        outer = self
        self.sent = 0  # pieces written before the client went away
        self.done = threading.Event()

        class H(http.server.BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                b = json.dumps(DURABLE).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                step = max(1, len(b) // pieces)
                try:
                    for i in range(0, len(b), step):
                        self.wfile.write(b[i:i + step])
                        self.wfile.flush()
                        outer.sent += 1
                        time.sleep(pause)
                except OSError:
                    pass
                outer.done.set()

        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.addr = "127.0.0.1:%d" % self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def close(self):
        self.srv.shutdown()
        self.srv.server_close()


class RawDribble:
    """A raw TCP server that sends head (complete, at once) and then tail one
    byte every pause seconds: every socket read returns well within a read
    timeout while the whole answer takes far longer than the sweep's read
    budget. It counts the tail bytes sent before the client went away."""

    def __init__(self, head, tail, pause):
        self.sent = 0
        self.done = threading.Event()
        self.lsock = socket.socket()
        self.lsock.bind(("127.0.0.1", 0))
        self.lsock.listen(4)
        self.addr = "127.0.0.1:%d" % self.lsock.getsockname()[1]
        self.total = len(tail)

        def serve():
            try:
                conn, _ = self.lsock.accept()
            except OSError:
                return
            with conn:
                try:
                    conn.recv(65536)  # the request
                    conn.sendall(head)
                    for i in range(len(tail)):
                        conn.sendall(tail[i:i + 1])
                        self.sent += 1
                        time.sleep(pause)
                except OSError:
                    pass
            self.done.set()

        threading.Thread(target=serve, daemon=True).start()

    def close(self):
        self.lsock.close()


class StormSample(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d, True)
        self.root = os.path.join(self.d, "proc")
        os.makedirs(self.root)
        wr(os.path.join(self.root, "stat"), b"cpu  100 0 100 700 100 0 0 0 0 0\n")
        wr(os.path.join(self.root, "meminfo"), b"MemTotal: 1000 kB\nMemAvailable: 400 kB\n")
        ss = os.path.join(self.d, "ss.py")
        wr(ss, SS.encode())
        self.ss = '"%s" "%s"' % (sys.executable, ss)

    def proc(self, pid, start):
        d = os.path.join(self.root, str(pid))
        os.makedirs(os.path.join(d, "fd"), exist_ok=True)
        wr(os.path.join(d, "stat"), (STAT % (pid, start)).encode())
        wr(os.path.join(d, "status"), b"Name:\tblockvolume\nVmRSS:\t  2048 kB\nThreads:\t12\n")
        for i in range(5):
            wr(os.path.join(d, "fd", str(i)), b"")

    def sample(self, holders, listeners="4242", metrics="", dur="6.0", every="6.0", env=None):
        # One sweep (the next would start past the duration), with an interval
        # whose budget covers two listener reads on a loaded machine.
        hp, out = os.path.join(self.d, "holders.json"), os.path.join(self.d, "out.jsonl")
        if os.path.exists(out):
            os.remove(out)
        wr(hp, json.dumps(holders).encode())
        args = [hp, out, dur, every] + ([metrics] if metrics else [])
        code, stdout, err = run_env(dict({"V0_PROC_ROOT": self.root, "V0_SS": self.ss, "FAKE_SS_PIDS": listeners}, **(env or {})), *args)
        self.assertEqual(code, 0, err)
        lines = [json.loads(l) for l in open(out)]
        self.assertTrue(lines[-1].get("end"), lines[-1])
        return lines[:-1], lines[-1]

    def holder(self, addr, pid="4242", start="777"):
        return [{"volume": "v001", "pid": pid, "start": start, "status": addr}]

    def test_reads_the_owned_holder_and_the_filer_families(self):
        self.proc(4242, "777")
        st, m = FakeRoutes({"/status/durable": DURABLE}), FakeText(METRICS)
        self.addCleanup(st.close)
        self.addCleanup(m.close)
        ticks, end = self.sample(self.holder(st.addr), metrics=m.url, dur="7.0")  # two sweeps
        h = ticks[0]["holders"]["v001"]
        self.assertEqual({k: h[k] for k in ("rss_bytes", "threads", "fds", "frontier_known", "wal_span", "cuts_ok", "cuts_refused")},
                         {"rss_bytes": 2048 * 1024, "threads": 12, "fds": 5, "frontier_known": True, "wal_span": 2, "cuts_ok": 7, "cuts_refused": {"cut_busy": 2}})
        self.assertEqual(h["cpu_s"], 5.0)
        f = ticks[0]["filer"]
        self.assertEqual(f["SeaweedFS_filerStore_request_total"]["value"], 42.0)
        self.assertEqual(f["SeaweedFS_filerStore_request_seconds"]["buckets"], {"0.001": 22.0, "+Inf": 42.0})
        self.assertNotIn("SeaweedFS_volumeServer_request_total", f)
        self.assertGreaterEqual(end["samples"], 2)

    def test_red_a_reused_pid_reads_nothing(self):
        self.proc(4242, "999")  # another process now holds the pid
        st = FakeRoutes({"/status/durable": DURABLE})
        self.addCleanup(st.close)
        ticks, _ = self.sample(self.holder(st.addr))
        h = ticks[0]["holders"]["v001"]
        self.assertTrue(all(v is None for v in h.values()), h)
        self.assertIn("replaced", ticks[0]["absent"]["v001"]["identity"])

    def test_red_a_foreign_listener_reads_nothing(self):
        self.proc(4242, "777")
        st = FakeRoutes({"/status/durable": DURABLE})
        self.addCleanup(st.close)
        ticks, _ = self.sample(self.holder(st.addr), listeners="5555")
        self.assertTrue(all(v is None for v in ticks[0]["holders"]["v001"].values()))
        self.assertIn("held by", ticks[0]["absent"]["v001"]["identity"])

    def test_red_durable_evidence_must_be_the_volumes_and_typed(self):
        self.proc(4242, "777")
        other = dict(DURABLE["Volumes"][0], VolumeID="v002")
        for name, body, field, why in [
            ("another volume first", {"Volumes": [other]}, "durable", "0 durable entries"),
            ("two entries", {"Volumes": [DURABLE["Volumes"][0], DURABLE["Volumes"][0]]}, "durable", "2 durable entries"),
            ("frontier not a boolean", {"Volumes": [dict(DURABLE["Volumes"][0], FrontierKnown="yes")]}, "durable", "not a boolean"),
            ("retained past head", {"Volumes": [dict(DURABLE["Volumes"][0], HeadLSN=10, RetainedLSN=40)]}, "wal_span", "ordered pair"),
            ("a counter missing", {"Volumes": [dict(DURABLE["Volumes"][0], Chunk={"Stats": {"CutsOK": 1}})]}, "cuts_failed", "not sent"),
        ]:
            with self.subTest(name):
                st = FakeRoutes({"/status/durable": body})
                ticks, _ = self.sample(self.holder(st.addr))
                st.close()
                a = ticks[0]["absent"]["v001"]
                self.assertIn(why, a.get(field, ""), a)
                if field != "durable":
                    self.assertIsNone(ticks[0]["holders"]["v001"][field])

    def test_red_missing_or_malformed_metrics_stay_null(self):
        self.proc(4242, "777")
        st = FakeRoutes({"/status/durable": DURABLE})
        self.addCleanup(st.close)
        for name, text, check in [
            ("no filer family", "SeaweedFS_volumeServer_request_total 3\n", lambda t: t["filer"] == {} and "no SeaweedFS_filer" in t["absent"]["filer"]["filer"]),
            ("unrelated text", "hello\n", lambda t: t["filer"] == {}),
            ("a malformed number", 'SeaweedFS_filerStore_request_total{type="find"} 1e\n', lambda t: t["filer"]["SeaweedFS_filerStore_request_total"] is None),
            ("a valid zero", "SeaweedFS_filerStore_request_total 0\n", lambda t: t["filer"]["SeaweedFS_filerStore_request_total"] == {"value": 0.0}),
            ("no answer", 500, lambda t: t["filer"] is None and "filer" in t["absent"]["filer"]),
        ]:
            with self.subTest(name):
                m = FakeText(text)
                ticks, _ = self.sample(self.holder(st.addr), metrics=m.url)
                m.close()
                self.assertTrue(check(ticks[0]), ticks[0])

    def test_red_a_port_handed_over_during_the_read_credits_nothing(self):
        # The holder (pid 4242, start unchanged) holds the port before the
        # read; another process holds it after: the answer may be the other's.
        self.proc(4242, "777")
        srv = SlowDurable(0)
        self.addCleanup(srv.close)
        seq = os.path.join(self.d, "ss.seq")
        wr(seq, b"4242 9999")
        ticks, _ = self.sample(self.holder(srv.addr), dur="2.0", env={"FAKE_SS_SEQ": seq})
        h = ticks[0]["holders"]["v001"]
        self.assertTrue(all(v is None for v in h.values()), h)
        self.assertIn("after the read", ticks[0]["absent"]["v001"]["identity"])

    def test_red_a_dribbling_answer_is_cut_at_its_deadline_and_not_credited(self):
        # 20 pieces 0.25 s apart: 5 s for the whole answer, each read 0.25 s.
        self.proc(4242, "777")
        srv = DribbleDurable(0.25, 20)
        self.addCleanup(srv.close)
        ticks, _ = self.sample(self.holder(srv.addr))
        t = ticks[0]
        self.assertIsNone(t["holders"]["v001"]["frontier_known"], t)
        self.assertIn("deadline", t["absent"]["v001"]["durable"])
        # The client cut the answer at its 2 s deadline: the server could not
        # send all 20 pieces (it would after 5 s to a client reading to the end).
        self.assertTrue(srv.done.wait(10), "the server never finished")
        self.assertLess(srv.sent, 18, "the whole answer was read: %d pieces" % srv.sent)

    def test_red_a_dribbling_status_line_or_chunk_framing_is_cut_at_its_deadline(self):
        # Each case would take 6 s (30 bytes 0.2 s apart) inside http.client's
        # own buffered line reads; the watchdog cuts it at the 2 s deadline.
        self.proc(4242, "777")
        body = json.dumps(DURABLE).encode()
        for name, head, tail in [
            ("status line and headers", b"", b"HTTP/1.1 200 OK\r\nX-Slow: " + b"a" * 30),
            ("chunk framing", b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", b"0" * 30 + b"%x\r\n" % len(body) + body + b"\r\n0\r\n\r\n"),
        ]:
            with self.subTest(name):
                srv = RawDribble(head, tail, 0.2)
                self.addCleanup(srv.close)
                ticks, _ = self.sample(self.holder(srv.addr))
                t = ticks[0]
                self.assertIsNone(t["holders"]["v001"]["frontier_known"], t)
                self.assertIn("deadline", t["absent"]["v001"]["durable"])
                self.assertTrue(srv.done.wait(15), "the server never finished")
                self.assertLess(srv.sent, 25, "the client read on past its deadline: %d of %d bytes" % (srv.sent, srv.total))

    def test_a_chunked_answer_within_its_deadline_is_read(self):
        self.proc(4242, "777")
        body = json.dumps(DURABLE).encode()
        srv = RawDribble(b"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n" + b"%x\r\n" % len(body) + body + b"\r\n0\r\n\r\n", b"", 0)
        self.addCleanup(srv.close)
        ticks, _ = self.sample(self.holder(srv.addr))
        self.assertIs(ticks[0]["holders"]["v001"]["frontier_known"], True, ticks[0])

    def test_red_a_slow_sweep_skips_and_counts_missed_ticks(self):
        self.proc(4242, "777")
        slow = SlowDurable(3.5)
        self.addCleanup(slow.close)
        holders = [dict(self.holder(slow.addr)[0], volume="v%03d" % i) for i in range(1, 5)]
        ticks, end = self.sample(holders, dur="7.0", every="3.0")
        self.assertTrue(any(t["skipped"] for t in ticks), [t["skipped"] for t in ticks])
        for t in ticks:  # a sweep never runs past its budget's end by more than a read
            self.assertLess((t["t_end"] - t["t"]) / 1e9, 3.0 + 2.1)


if __name__ == "__main__":
    unittest.main()
