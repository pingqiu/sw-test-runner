"""Unit tests of b6_account.py against a fake nft and a fake weed.

Run: python -m unittest discover -s scenarios/v3block -p "test_b6_account.py"
"""

import json
import os
import subprocess
import sys
import tempfile
import textwrap
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "b6_account.py")

# A fake nft: its state is one file (STATE); `-f -` stores the ruleset text,
# `list table` succeeds only when stored, `-j list` prints counters from
# COUNTERS (json {"tx": [bytes, packets], "rx": [...]}), `delete` removes it.
FAKE_NFT = textwrap.dedent('''
    import json, os, sys
    st = os.environ["STATE"]; a = sys.argv[1:]
    if a[:2] == ["-f", "-"]:
        if os.environ.get("FAIL_LOAD"): print("syntax error", file=sys.stderr); sys.exit(1)
        open(st, "w").write(sys.stdin.read()); sys.exit(0)
    if a[:1] == ["-j"]:
        if not os.path.exists(st): sys.exit(1)
        c = json.load(open(os.environ["COUNTERS"]))
        rules = [{"rule": {"comment": k, "expr": [{"match": {}}, {"counter": {"bytes": v[0], "packets": v[1]}}]}} for k, v in c.items()]
        print(json.dumps({"nftables": [{"metainfo": {}}] + rules})); sys.exit(0)
    if a[:1] == ["list"]: sys.exit(0 if os.path.exists(st) else 1)
    if a[:1] == ["delete"]:
        if not os.path.exists(st): sys.exit(1)
        os.remove(st); sys.exit(0)
    sys.exit(2)
''')

FAKE_WEED = textwrap.dedent('''
    import sys
    cmd = sys.stdin.read()
    if cmd.startswith("fs.du"):
        print("block:          3\\tbyte:       4096\\t/b6/v1/a")
        print("block:         12\\tbyte:    1048576\\t/b6")
    elif cmd.startswith("volume.list"):
        print("Topology volumeSizeLimit:1024 MB hdd(volume:2/30 active:2 free:28 remote:0)")
        print("        volume id:1  size:2000000  collection:\\"\\"  file_count:4")
        print("        volume id:2  size:500  collection:\\"\\"  file_count:1")
        print("        volume id:1  size:1999000  collection:\\"\\"  file_count:4")
''')


def run(args, env):
    p = subprocess.run([sys.executable, SCRIPT] + args, capture_output=True, text=True, env=env, timeout=60)
    assert p.returncode == 0, p.stderr
    return json.loads(p.stdout)


class B6AccountTest(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        nft = os.path.join(self.d, "nft.py")
        open(nft, "w").write(FAKE_NFT)
        self.counters = os.path.join(self.d, "counters.json")
        json.dump({"tx": [1000, 10], "rx": [5000, 20]}, open(self.counters, "w"))
        self.env = dict(os.environ, B6_NFT="%s %s" % (sys.executable, nft),
                        STATE=os.path.join(self.d, "state"), COUNTERS=self.counters)

    def test_setup_read_teardown(self):
        out = run(["net-setup", "b6_r1", "9333,18888,8080"], self.env)
        self.assertTrue(out["ok"], out)
        self.assertEqual(out["ports"], [8080, 9333, 18888])
        rules = open(self.env["STATE"]).read()
        self.assertIn("tcp dport { 8080, 9333, 18888 } counter comment \"tx\"", rules)
        self.assertIn("tcp sport { 8080, 9333, 18888 } counter comment \"rx\"", rules)
        out = run(["net-read", "b6_r1"], self.env)
        self.assertEqual((out["tx_bytes"], out["rx_bytes"], out["why"]), (1000, 5000, ""))
        self.assertTrue(run(["net-teardown", "b6_r1"], self.env)["ok"])
        self.assertFalse(os.path.exists(self.env["STATE"]))

    def test_address_restricts_both_counters(self):
        out = run(["net-setup", "b6_r1", "9333", "10.0.0.7"], self.env)
        self.assertTrue(out["ok"], out)
        rules = open(self.env["STATE"]).read()
        self.assertIn("ip daddr 10.0.0.7 tcp dport { 9333 } counter comment \"tx\"", rules)
        self.assertIn("ip saddr 10.0.0.7 tcp sport { 9333 } counter comment \"rx\"", rules)

    def test_bad_address_is_refused_before_nft(self):
        for addr in ("10.0.0", "300.1.1.1", "store;x", "::1"):
            out = run(["net-setup", "b6_r1", "9333", addr], self.env)
            self.assertFalse(out["ok"])
            self.assertIn("IPv4", out["why"])
        self.assertFalse(os.path.exists(self.env["STATE"]))

    def test_existing_table_is_refused(self):
        open(self.env["STATE"], "w").write("someone else's")
        out = run(["net-setup", "b6_r1", "9333"], self.env)
        self.assertFalse(out["ok"])
        self.assertIn("exists", out["why"])
        self.assertEqual(open(self.env["STATE"]).read(), "someone else's")

    def test_bad_ports_and_names_are_refused_before_nft(self):
        for args in (["net-setup", "b6_r1", "9333,x"], ["net-setup", "b6_r1", "70000"],
                     ["net-setup", "B6;rm", "9333"], ["net-read", "../x"]):
            out = run(args, self.env)
            self.assertFalse(out.get("ok", False))
            self.assertTrue(out["why"], args)
        self.assertFalse(os.path.exists(self.env["STATE"]))

    def test_missing_counter_is_null_with_why(self):
        run(["net-setup", "b6_r1", "9333"], self.env)
        json.dump({"tx": [7, 1]}, open(self.counters, "w"))
        out = run(["net-read", "b6_r1"], self.env)
        self.assertEqual(out["tx_bytes"], 7)
        self.assertIsNone(out["rx_bytes"])
        self.assertIn("rx_bytes", out["why"])

    def test_unreadable_table_is_null(self):
        out = run(["net-read", "b6_r1"], self.env)
        self.assertIsNone(out["tx_bytes"])
        self.assertIn("nft list", out["why"])

    def test_store_local_and_seaweedfs(self):
        root = os.path.join(self.d, "root")
        os.makedirs(os.path.join(root, "sub"))
        open(os.path.join(root, "a"), "wb").write(b"x" * 100)
        open(os.path.join(root, "sub", "b"), "wb").write(b"y" * 50)
        fake = os.path.join(self.d, "weed.py")
        open(fake, "w").write(FAKE_WEED)
        weed = "%s %s" % (sys.executable, fake)
        out = run(["store", root, weed, "127.0.0.1:9333", "/b6/"], self.env)
        self.assertEqual((out["local_apparent_bytes"], out["local_files"]), (150, 2))
        self.assertEqual((out["seaweedfs_blocks"], out["seaweedfs_bytes"]), (12, 1048576))
        # volume 1 listed twice (two replicas): its larger size counts once
        self.assertEqual((out["seaweedfs_volumes"], out["seaweedfs_volume_bytes"]), (2, 2000500))
        if hasattr(os.lstat(root), "st_blocks"):
            self.assertIsNotNone(out["local_allocated_bytes"])
            self.assertEqual(out["why"], {})
        else:
            self.assertIsNone(out["local_allocated_bytes"])
            self.assertEqual(set(out["why"]), {"local_allocated"})

    def test_store_without_total_line_is_null(self):
        fake = os.path.join(self.d, "weed.py")
        open(fake, "w").write("import sys; sys.stdin.read(); print('nothing')\n")
        out = run(["store", self.d, "%s %s" % (sys.executable, fake), "m:1", "/b6"], self.env)
        self.assertIsNone(out["seaweedfs_bytes"])
        self.assertIsNone(out["seaweedfs_volume_bytes"])
        self.assertIn("seaweedfs", out["why"])
        self.assertIn("seaweedfs_volumes", out["why"])
        out = run(["store", os.path.join(self.d, "absent")], self.env)
        self.assertIsNone(out["local_apparent_bytes"])
        self.assertIn("local", out["why"])


    def test_cgroup_totals_and_children(self):
        d = os.path.join(self.d, "cg")
        for sub, usage in (("", 900), ("daemons", 600), ("daemons/v1", 400), ("tools", 300)):
            p = os.path.join(d, sub) if sub else d
            os.makedirs(p, exist_ok=True)
            open(os.path.join(p, "cpu.stat"), "w").write("usage_usec %d\nuser_usec %d\nsystem_usec 10\nnr_periods 0\n" % (usage, usage - 10))
            open(os.path.join(p, "memory.current"), "w").write("4096\n")
        open(os.path.join(d, "memory.peak"), "w").write("8192\n")
        out = run(["cgroup", d], self.env)
        self.assertEqual(out["total"]["usage_usec"], 900)
        self.assertEqual(out["total"]["memory_peak"], 8192)
        self.assertEqual(sorted(out["children"]), ["daemons", "daemons/v1", "tools"])
        self.assertEqual(out["children"]["daemons/v1"]["usage_usec"], 400)
        # a file not there is null with its why, never zero
        self.assertIsNone(out["children"]["tools"]["memory_peak"])
        self.assertIn("memory.peak", out["children"]["tools"]["why"])
        out = run(["cgroup", os.path.join(self.d, "absent")], self.env)
        self.assertIsNone(out["total"])
        self.assertIn("not a directory", out["why"])


if __name__ == "__main__":
    unittest.main()
