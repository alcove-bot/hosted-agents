# The leak-proofing proof for the agent images (goal item 2, the build-test
# half): every credential-holding wrapper must forward to the secret-broker
# sidecar (exec broker-client) BEFORE its first secret-path reference, so a
# session that runs one can never reach a mounted file, and BROKER_MODE must
# gate the local path. cos-tick must read no token file itself. Run by
# test-broker-stubs.yml whenever any agent image's wrappers change.
import os
import subprocess
import unittest

IMAGES = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


def wrapper(image, name):
    path = os.path.join(IMAGES, image, "bin", name)
    with open(path) as f:
        return f.read(), path


class ForwardingTest(unittest.TestCase):
    def check(self, image, name, stdio=False):
        src, path = wrapper(image, name)
        self.assertIn("BROKER_MODE", src, f"{path} has no BROKER_MODE guard")
        guard = src.index("BROKER_MODE")
        fwd = src.index("exec broker-client")
        self.assertLess(guard, fwd, f"{path}: the guard must come first")
        if stdio:
            self.assertIn("--stdio", src[guard:fwd + 40], f"{path} must use the stdio bridge")
        # A secret reference before the guard would run in the session
        # container: forbidden. After it is the sidecar's local path.
        secret = src.find("/run/secrets")
        if secret != -1:
            self.assertLess(fwd, secret, f"{path} touches a secret path before forwarding")

    def test_cos_rh(self):
        self.check("buzz-agent-cos-rh", "github-api")

    def test_auditor_rh(self):
        self.check("buzz-agent-auditor-rh", "transcripts-get")

    def test_pulpbot(self):
        for name in ("sumo-search", "cloudwatch-logs", "pulp-api", "gabi-query",
                     "reach-selftest", "rds-pi", "oc-ro", "gh", "glitchtip"):
            self.check("buzz-agent-pulpbot", name)
        self.check("buzz-agent-pulpbot", "jira-mcp", stdio=True)
        # jira-selftest is python; its guard execs broker-client too.
        src, path = wrapper("buzz-agent-pulpbot", "jira-selftest")
        self.assertIn('os.execvp("broker-client"', src, path)
        self.assertLess(src.index("os.execvp"), src.index("/run/secrets"), path)

    def test_experiments_rh(self):
        for name in ("sumo-search", "cloudwatch-logs", "clearance-watch",
                     "rds-pi", "oc-ro", "gh"):
            self.check("buzz-agent-experiments-rh", name)
        self.check("buzz-agent-experiments-rh", "jira-mcp", stdio=True)
        src, path = wrapper("buzz-agent-experiments-rh", "jira-selftest")
        self.assertIn('os.execvp("broker-client"', src, path)
        self.assertLess(src.index("os.execvp"), src.index("/run/secrets"), path)

    def test_alcove_dev(self):
        for name in ("gh", "glab", "alcove", "oc-ro"):
            self.check("buzz-agent-alcove-dev", name)

    def test_alcove_stub_guards_and_pins_the_bridge(self):
        src, path = wrapper("buzz-agent-alcove-dev", "alcove")
        # Refusals run before any secret read in the sidecar path.
        for refused in ("login|logout|config|profile", "--server|--server=*",
                        "--username|--username=*", "--password|--password=*"):
            self.assertIn(refused, src, path)
        guard = src.index("BROKER_MODE")
        self.assertLess(guard, src.index("$SEC/ALCOVE_TOKEN"), path)
        # The token only ever reaches the staging Bridge host, as Basic auth
        # credentials mapped onto the CLI's env vars.
        self.assertIn("alcove-bridge-pulp-stage.apps.rosa.hcmais01ue1.s9m2.p3.openshiftapps.com", src, path)
        self.assertIn("ALCOVE_SERVER", src, path)
        self.assertIn("exec /usr/bin/alcove", src, path)

    def test_alcove_dev_oc_ro_is_single_cluster(self):
        # alcove-dev's oc-ro is the shared tool narrowed to the one cluster
        # its charter names: the four Pulp namespace tokens are absent.
        src, path = wrapper("buzz-agent-alcove-dev", "oc-ro")
        # The only case the cluster switch accepts is pulp-stage-rosa, and
        # the four Pulp clusters appear nowhere, not even in a comment.
        self.assertIn("  pulp-stage-rosa)", src, path)
        for cluster in ("pulp-prod", "pulp-prod-workers", "pulp-stage-workers",
                        "crcp01ue1", "pulpp01ue1", "crcs02ue1", "pulps01ue1"):
            self.assertNotIn(cluster, src, path)

    def test_cos_tick_reads_no_token_file(self):
        src, path = wrapper("buzz-agent-cos-rh", "cos-tick")
        self.assertNotIn("GITHUB_TOKEN_FILE", src, path)
        self.assertIn("github-api", src, path)

    def test_gh_stubs(self):
        for image in ("buzz-agent-pulpbot", "buzz-agent-experiments-rh", "buzz-agent-alcove-dev"):
            src, path = wrapper(image, "gh")
            self.assertIn("BROKER_MODE", src, path)
            guard = src.index("BROKER_MODE")
            fwd = src.index("exec broker-client")
            self.assertLess(guard, fwd, f"{path}: the guard must come first")
            # The sidecar path runs the real gh and reads the token only
            # after BROKER_MODE is set, pinned to github.com.
            self.assertIn("exec /usr/bin/gh", src, path)
            self.assertLess(guard, src.index("/usr/bin/gh"), path)
            self.assertLess(fwd, src.index("$SEC/GH_TOKEN"), path)
            self.assertIn("GH_HOST", src, path)

    def test_alcove_dev_gh_refuses_trigger_labels_before_the_forward(self):
        # staff 3b66fbde: adding a trigger label starts a .alcove/ agent, and
        # those agents are never part of alcove-dev's work. The guard runs
        # before the forward, so both paths refuse.
        src, path = wrapper("buzz-agent-alcove-dev", "gh")
        call = src.index("gh-label-guard")
        fwd = src.index("exec broker-client")
        self.assertLess(call, fwd, f"{path}: the label guard must run before the forward")

    def test_gh_label_guard(self):
        path = os.path.join(IMAGES, "buzz-agent-alcove-dev", "bin", "gh-label-guard")

        def guard(*args):
            return subprocess.run(["python3", path, *args], capture_output=True, text=True)

        # Refused: every route that would add a trigger label.
        for args in (
            ("issue", "create", "--label", "needs-planning"),
            ("issue", "edit", "7", "--add-label", "ready-for-sdlc-v2"),
            ("pr", "create", "--label=ready-for-dev"),
            ("pr", "edit", "9", "--add-label=routing-test-triage"),
            ("api", "repos/o/r/issues/7/labels", "-f", "labels[]=needs-planning"),
            ("api", "-X", "PUT", "repos/o/r/issues/7/labels/ready-for-dev"),
        ):
            p = guard(*args)
            self.assertEqual(p.returncode, 2, f"{args}: must refuse, got {p.returncode} {p.stderr}")
            self.assertIn("3b66fbde", p.stderr, f"{args}: the refusal names the decision")
        # Allowed: reads, removals, non-trigger labels, the goal label.
        for args in (
            ("issue", "create", "--label", "bug"),
            ("issue", "edit", "7", "--remove-label", "needs-planning"),
            ("issue", "edit", "7", "--add-label", "alcove-dev-goal"),
            ("pr", "view", "9", "--json", "labels"),
            ("api", "repos/o/r/issues/7/labels/needs-planning"),
            ("api", "-X", "DELETE", "repos/o/r/issues/7/labels/needs-planning"),
            ("run", "list"),
        ):
            p = guard(*args)
            self.assertEqual(p.returncode, 0, f"{args}: must allow, got {p.returncode} {p.stderr}")
        self.assertEqual(guard("--test").returncode, 0, "the built-in self test passes")

    def test_alcove_stub_refuses_run_control(self):
        # staff 3b66fbde: never start, retry or cancel the .alcove/ agents'
        # runs. Both paths (before and after the forward) refuse.
        src, path = wrapper("buzz-agent-alcove-dev", "alcove")
        for refused in ("run|cancel|retry",
                        "workflows:run|workflows:cancel|workflows:retry",
                        "agents:run|agents:cancel|agents:retry"):
            self.assertIn(refused, src, path)
        fwd = src.index("exec broker-client")
        self.assertLess(src.index("workflows:run|workflows:cancel"), fwd,
                        f"{path}: the session path must refuse too")

    def test_alcove_gate_and_goal_yes(self):
        # The gate and the yes recorder are plain session-side tools: no
        # BROKER_MODE, no secret path, everything reached through the broker
        # stubs (gh, glab, oc-ro) and the buzz CLI. Their self tests pass.
        for name, selftest_env in (("alcove-gate", "GATE_SELFTEST"), ("goal-yes", "GOAL_YES_SELFTEST")):
            src, path = wrapper("buzz-agent-alcove-dev", name)
            self.assertNotIn("/run/secrets", src, path)
            self.assertNotIn("GH_TOKEN", src, path)
            env = dict(os.environ, **{selftest_env: "1"})
            p = subprocess.run(["python3", path], capture_output=True, text=True, env=env)
            self.assertEqual(p.returncode, 0, f"{path} self test: {p.stdout} {p.stderr}")
            self.assertIn("ok", p.stdout, path)


    def test_glab_stubs(self):
        for image in ("buzz-agent-pulpbot", "buzz-agent-experiments-rh", "buzz-agent-alcove-dev"):
            src, path = wrapper(image, "glab")
            self.assertIn("BROKER_MODE", src, path)
            guard = src.index("BROKER_MODE")
            fwd = src.index("exec broker-client")
            self.assertLess(guard, fwd, f"{path}: the guard must come first")
            # The sidecar path runs the real glab, not the stub, and reads the
            # token only after BROKER_MODE is set.
            self.assertIn("exec /usr/bin/glab", src, path)
            self.assertLess(guard, src.index("/usr/bin/glab"), path)
            self.assertLess(fwd, src.index("$SEC/GITLAB_TOKEN"), path)

    def test_broker_start_exports_auth_tag(self):
        with open(os.path.join(IMAGES, "agent-base", "broker-start")) as f:
            src = f.read()
        self.assertIn("BUZZ_AUTH_TAG", src)
        tag = src.index("BUZZ_AUTH_TAG")
        self.assertIn("$SEC/auth-tag", src)
        self.assertLess(tag, src.index("leak-alarm &"),
                        "broker-start: the tag must be exported before leak-alarm starts")

    def test_git_credential_broker_guard(self):
        with open(os.path.join(IMAGES, "agent-base", "git-credential-broker")) as f:
            src = f.read()
        self.assertIn("BROKER_MODE", src)
        guard = src.index("BROKER_MODE")
        fwd = src.index("exec broker-client")
        self.assertLess(guard, fwd, "the guard must come first")
        # The session-side stub reads no token: the first token read (env or
        # file) comes only after the forward. The doc comment may name the
        # paths, so pin the reads themselves.
        self.assertLess(fwd, src.index("tok=$GH_TOKEN"), "token read before forwarding")
        self.assertLess(fwd, src.index('tok=$(cat "$SEC/GH_TOKEN")'),
                        "token file read before forwarding")

    def test_entrypoints_write_no_credential_store(self):
        # PR 2.5 of the leak-proofing goal: git push asks the sidecar through
        # git-credential-broker, so no entrypoint writes .git-credentials and
        # each one configures the helper.
        shims = [
            ("buzz-agent-cos-rh", "staff-entrypoint"),
            ("buzz-agent-auditor-rh", "staff-entrypoint"),
            ("buzz-agent-pulpbot", "pulpbot-entrypoint"),
            ("buzz-agent-experiments-rh", "experiments-entrypoint"),
            ("buzz-agent-alcove-dev", "alcove-entrypoint"),
        ]
        for image, name in shims:
            src, path = wrapper(image, name)
            self.assertNotIn(".git-credentials", src, path)
            self.assertNotIn("credential.helper store", src, path)
            self.assertIn("credential.helper /usr/local/bin/git-credential-broker", src, path)
        # The two agents whose standing tokens used to be exported into the
        # session environment no longer export them: the broker stubs hold them.
        for image, name in shims[2:]:
            src, path = wrapper(image, name)
            self.assertNotIn("export_secret GITLAB_TOKEN", src, path)
            self.assertNotIn("export_secret GH_TOKEN", src, path)


if __name__ == "__main__":
    unittest.main()
