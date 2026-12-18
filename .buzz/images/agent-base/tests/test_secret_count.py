# Tests for secret-count, the transcript-leak decider asked by Brian's Claude
# (staff b15fa26a, 2026-12-18): it must count every mounted AWS secret access
# key's occurrences across the pod's transcripts and print only names and
# counts, never a value, a hash prefix or a matching line. The real wrapper
# runs with BROKER_MODE=1 against fake Secrets at the real mount paths
# (/run/secrets/... needs sudo on the CI runner; without root the suite
# skips) and fake transcript trees passed with --transcripts. The fake
# values are planted in the transcripts on purpose: the asserts prove the
# output reports them as counts while never carrying the value itself.
import os
import subprocess
import tempfile
import unittest

IMAGES = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
try:
    HAVE_SUDO = subprocess.run(["sudo", "-n", "true"], capture_output=True).returncode == 0
except FileNotFoundError:
    HAVE_SUDO = False  # no sudo binary at all (a plain container)

FAKE = {
    "/run/secrets/cloudwatch-logs": {
        "aws_access_key_id": "AKIAFAKECWLKEY1234",
        "aws_secret_access_key": "fake-cloudwatch-secret-value-abc123",
        "aws_region": "us-east-1",
    },
    "/run/secrets/performance-insights-prod": {
        "aws_access_key_id": "AKIAFAKEPRODKEY1234",
        "aws_secret_access_key": "fake-prod-pi-secret-value-def456",
        "aws_session_token": "fake-prod-session-token-very-long-value-789",
        "aws_region": "us-east-1",
    },
}


class TestSecretCount(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not HAVE_SUDO:
            raise unittest.SkipTest("no passwordless sudo: cannot create /run/secrets fake mounts")
        for mount, files in FAKE.items():
            subprocess.run(["sudo", "mkdir", "-p", mount], check=True)
            for name, value in files.items():
                subprocess.run(["sudo", "tee", os.path.join(mount, name)],
                               input=value + "\n", text=True, check=True,
                               stdout=subprocess.DEVNULL)
        # test_ro_wrappers may have created /run/secrets/performance-insights-stage
        # in the same job, so absence is proven with a mount of our own that
        # nothing else creates; it must be reported, not crash the scan.
        cls.mounts = ":".join(list(FAKE) + ["/run/secrets/secret-count-absent"])
        cls.values = [v for files in FAKE.values() for k, v in files.items()
                      if k != "aws_region"]

    def transcripts(self, planted):
        """A fake state PVC: <root>/rh/claude/projects/<proj>/x.jsonl, with
        the planted values written into it like a leak would be."""
        root = tempfile.mkdtemp(prefix="secret-count-t-")
        proj = os.path.join(root, "rh", "claude", "projects", "p")
        os.makedirs(proj)
        with open(os.path.join(proj, "session.jsonl"), "w") as f:
            for v in planted:
                f.write('{"line": "contains %s inside a jsonl record"}\n' % v)
        return root

    def run_tool(self, image, root):
        path = os.path.join(IMAGES, image, "bin", "secret-count")
        env = dict(os.environ, BROKER_MODE="1", SECRET_COUNT_MOUNTS=self.mounts)
        return subprocess.run([path, "--transcripts", root],
                              capture_output=True, text=True, env=env)

    def check_all(self, image):
        root = self.transcripts(self.values)
        proc = self.run_tool(image, root)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        # Names and counts only: no value, no hash, no matching line.
        for v in self.values:
            self.assertNotIn(v, proc.stdout, f"full secret value in stdout: {v!r}")
            self.assertNotIn(v, proc.stderr, f"full secret value in stderr: {v!r}")
        # Each planted secret value appears once in one file: count 1 in 1.
        self.assertIn("cloudwatch-logs/aws_secret_access_key: 1 occurrences in 1 transcript files",
                      proc.stdout)
        self.assertIn("performance-insights-prod/aws_secret_access_key: 1 occurrences in 1 transcript files",
                      proc.stdout)
        self.assertIn("performance-insights-prod/aws_session_token: 1 occurrences in 1 transcript files",
                      proc.stdout)
        self.assertIn("cloudwatch-logs/aws_access_key_id: 1 occurrences in 1 transcript files",
                      proc.stdout)
        # The absent mount is reported, and the region file is not counted
        # (it is not a credential).
        self.assertIn("secret-count-absent: NOT MOUNTED", proc.stdout)
        self.assertNotIn("aws_region", proc.stdout)

    def test_pulpbot_counts_and_names_only(self):
        self.check_all("buzz-agent-pulpbot")

    def test_experiments_rh_counts_and_names_only(self):
        self.check_all("buzz-agent-experiments-rh")

    def test_zero_when_transcripts_are_clean(self):
        root = self.transcripts([])
        proc = self.run_tool("buzz-agent-pulpbot", root)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("cloudwatch-logs/aws_secret_access_key: 0 occurrences in 0 transcript files",
                      proc.stdout)
        self.assertIn("performance-insights-prod/aws_secret_access_key: 0 occurrences in 0 transcript files",
                      proc.stdout)

    def test_guard_forwards_before_any_secret_path(self):
        # The leak-proofing invariant, in the test_broker_stubs style: the
        # BROKER_MODE guard and its broker-client exec must precede the first
        # secret path reference, in both images' copies.
        for image in ("buzz-agent-pulpbot", "buzz-agent-experiments-rh"):
            path = os.path.join(IMAGES, image, "bin", "secret-count")
            with open(path) as f:
                src = f.read()
            guard = src.index("BROKER_MODE")
            fwd = src.index('os.execvp("broker-client"')
            secret = src.index("/run/secrets")
            self.assertLess(guard, fwd, f"{path}: the guard must come first")
            self.assertLess(fwd, secret, f"{path} touches a secret path before forwarding")


if __name__ == "__main__":
    unittest.main()
