# Tests for the leak alarm: the pattern list catches every credential shape
# Brian named (and their plain neighbors), presigned URL credentials are not
# hits while the same key id outside a URL is, the incremental scan follows a
# growing transcript and resets on rotation, a hit posts once per value (never
# the value itself), a failed post retries, and the offsets and reported
# values survive a restart through the JSON state file, so a reboot does not
# re-alarm on transcripts already reported. All without ever putting a real
# credential in a message: the fake post function records what would be sent
# and the tests assert the value never appears in it.
import importlib.machinery
import importlib.util
import os
import sys
import tempfile
import unittest

BASE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def load(name):
    """The executable files carry no .py extension, so import them by path."""
    path = os.path.join(BASE, name)
    spec = importlib.util.spec_from_file_location(name, path,
                                                  loader=importlib.machinery.SourceFileLoader(name, path))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


alarm_mod = load("leak-alarm")


class FakePost:
    """Records every attempted post; can be made to fail."""

    def __init__(self, fail=False):
        self.sent = []
        self.fail = fail

    def __call__(self, content):
        if self.fail:
            return False
        self.sent.append(content)
        return True


class PatternsTest(unittest.TestCase):
    def test_every_named_pattern_hits(self):
        samples = {
            "ghp_ (GitHub classic token)": "token ghp_0123456789abcdefghijklm",
            "github_pat_ (GitHub fine-grained token)": "github_pat_11ABCDEFG0123456789_abc",
            "gho_ (GitHub OAuth token)": "gho_0123456789abcdefghijklm",
            "AKIA (AWS access key id)": "AKIAIOSFODNN7EXAMPLE",
            "ASIA (AWS temporary access key id)": "ASIAIOSFODNN7EXAMPLE",
            "nsec1 (Nostr private key)": "nsec1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq",
            "xoxb- (Slack bot token)": "xoxb-1234567890-abcdef",
            "glpat- (GitLab token)": "glpat-AbCdEf123456",
            "ATATT (Atlassian API token)": "ATATT3xFfGF0abcdef123456",
            "Bearer <long token>": "Authorization: Bearer abcdef1234567890abcd",
        }
        for name, sample in samples.items():
            hits = dict(alarm_mod.find_patterns(sample))
            self.assertIn(name, hits, f"pattern {name} did not match {sample!r}")

    def test_ordinary_text_is_quiet(self):
        self.assertEqual(alarm_mod.find_patterns("curl -s https://example.com | jq .count"), [])
        # Short bearer words and short AKIA-like strings do not count.
        self.assertEqual(alarm_mod.find_patterns("Bearer abc AKIA short"), [])
        self.assertEqual(alarm_mod.find_patterns("ghp_short"), [])

    def test_presigned_url_credential_is_not_a_hit(self):
        # The X-Amz-Credential= parameter carries a key id that is public by
        # construction; the alarm must not fire on it (staff b15fa26a).
        url = ("https://bucket.s3.us-east-1.amazonaws.com/report.html"
               "?X-Amz-Credential=AKIAIOSFODNN7EXAMPLE/20261022/us-east-1/s3/aws4_request"
               "&X-Amz-Signature=deadbeef")
        self.assertEqual(alarm_mod.find_patterns(url), [])

    def test_key_id_outside_a_presigned_url_still_hits(self):
        # Only the parameter text is stripped: the same key id printed
        # verbatim (a report, a config line) still matches.
        text = ("see X-Amz-Credential=AKIAIOSFODNN7EXAMPLE/20261022/us-east-1/s3/aws4_request"
                " but the bare id AKIAIOSFODNN7EXAMPLE is a hit")
        hits = dict(alarm_mod.find_patterns(text))
        self.assertIn("AKIA (AWS access key id)", hits)


class ScanTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = self.tmp.name
        self.proj = os.path.join(self.root, "agent", "claude", "projects", "p")
        os.makedirs(self.proj)
        self.path = os.path.join(self.proj, "session.jsonl")
        self.state_file = os.path.join(self.tmp.name, "state.json")
        self.post = FakePost()
        self.alarm = alarm_mod.Alarm(post_fn=self.post, state_file=self.state_file)
        self.alarm_root = alarm_mod.ROOT
        alarm_mod.ROOT = self.root

    def tearDown(self):
        alarm_mod.ROOT = self.alarm_root
        self.tmp.cleanup()

    def new_alarm(self, post=None):
        """A fresh instance sharing this test's state file: a pod restart."""
        return alarm_mod.Alarm(post_fn=post or FakePost(),
                               state_file=self.state_file)

    def write(self, text):
        with open(self.path, "a") as f:
            f.write(text)

    def test_incremental_scan_reports_each_hit_once(self):
        self.write('{"line": "harmless"}\n')
        self.assertEqual(self.alarm.scan_once(), [])
        # A leaked token appended after the first scan is still caught.
        self.write('{"line": "the token is ghp_0123456789abcdefghijklm"}\n')
        hits = self.alarm.scan_once()
        self.assertEqual(len(hits), 1)
        self.assertEqual(hits[0][1], "ghp_ (GitHub classic token)")
        self.alarm.report(hits)
        self.assertEqual(len(self.post.sent), 1)
        # The same token again in the same file: reported once, not spammed.
        self.write('{"line": "again ghp_0123456789abcdefghijklm"}\n')
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)

    def test_same_value_in_a_new_file_posts_once(self):
        # The noise case from 2026-12-18: channel history re-echoed into a
        # fresh session's transcript. One distinct value, one post.
        self.alarm.report(self.alarm.scan_once())  # record the clean pass
        self.write("AKIAIOSFODNN7EXAMPLE\n")
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)
        other = os.path.join(self.proj, "new-session.jsonl")
        with open(other, "w") as f:
            f.write("history echo AKIAIOSFODNN7EXAMPLE\n")
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)

    def test_value_never_in_the_post(self):
        self.write('the token is ghp_0123456789abcdefghijklm\n')
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)
        self.assertNotIn("ghp_0123456789", self.post.sent[0])
        self.assertIn("ghp_", self.post.sent[0])

    def test_value_never_in_the_state_file(self):
        self.write("AKIAIOSFODNN7EXAMPLE\n")
        self.alarm.report(self.alarm.scan_once())
        with open(self.state_file) as f:
            state_text = f.read()
        self.assertNotIn("AKIAIOSFODNN7EXAMPLE", state_text)
        self.assertIn(alarm_mod.value_hash("AKIAIOSFODNN7EXAMPLE"), state_text)

    def test_failed_post_retries(self):
        self.write("AKIAIOSFODNN7EXAMPLE\n")
        self.post.fail = True
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(self.post.sent, [])
        self.post.fail = False
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)

    def test_rotation_reads_the_new_file_from_zero(self):
        self.write("old content, no tokens\n")
        self.alarm.scan_once()
        # Claude Code rotates: a fresh inode with the same name.
        os.remove(self.path)
        self.write("fresh nsec1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq\n")
        hits = self.alarm.scan_once()
        self.assertEqual(len(hits), 1)
        self.assertEqual(hits[0][1], "nsec1 (Nostr private key)")

    def test_inode_reuse_rereads_from_start(self):
        # Linux (ext4) often hands a removed transcript's inode number to
        # the replacement file, so the rotation above can land on the same
        # inode; the file's head must be the identity, not the inode.
        # Reproduce that deterministically by keeping the inode.
        self.write("old content, no tokens\n" * 20)
        self.alarm.scan_once()
        ino = os.stat(self.path).st_ino
        with open(self.path, "w") as f:
            f.write("fresh nsec1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq at head\n" + "pad\n" * 30)
        self.assertEqual(os.stat(self.path).st_ino, ino)
        hits = self.alarm.scan_once()
        self.assertEqual(len(hits), 1)
        self.assertEqual(hits[0][1], "nsec1 (Nostr private key)")

    def test_restart_does_not_realarm_on_reported_transcripts(self):
        # The 2026-12-18 noise: every boot re-alarmed on old files. With the
        # state file, a fresh instance skips already scanned bytes and values.
        self.write("old content with AKIAIOSFODNN7EXAMPLE\n")
        self.alarm.report(self.alarm.scan_once())
        self.assertEqual(len(self.post.sent), 1)
        restarted = self.new_alarm()
        restarted.report(restarted.scan_once())
        self.assertEqual(len(restarted.post_fn.sent), 0)
        # And appending the same old value to a growing file stays quiet,
        # while a new value still posts.
        self.write("echo again AKIAIOSFODNN7EXAMPLE\n")
        self.write("a new one ASIAIOSFODNN7EXAMPLE\n")
        restarted.report(restarted.scan_once())
        self.assertEqual(len(restarted.post_fn.sent), 1)
        self.assertIn("ASIA", restarted.post_fn.sent[0])

    def test_state_file_disabled_runs_in_memory(self):
        alarm = alarm_mod.Alarm(post_fn=FakePost(), state_file="")
        alarm.report(alarm.scan_once())  # must not raise on a missing dir


if __name__ == "__main__":
    unittest.main()
