"""Tests for the one-off agent definitions and their security profile.

These load .alcove/agents/investigator.yml, .alcove/agents/reviewer.yml and
.alcove/security-profiles/oneoff-read-only.yml from the repository root and
check the invariants cos-rh's one-off runs rely on: enforce mode, no
credentials, exactly the two public repositories, a dated model, and a
profile whose rules allow no push and no other write. The Bridge's
ParseSecurityProfile requires a non-empty tools map; the test pins the
profile's tools entry to stay empty so it grants nothing and asks for no
credential.
"""

import os
import re
import unittest

import yaml

REPO_ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "..", "..", ".."))
AGENTS_DIR = os.path.join(REPO_ROOT, ".alcove", "agents")
PROFILES_DIR = os.path.join(REPO_ROOT, ".alcove", "security-profiles")

EXPECTED_REPOS = [
    "https://github.com/alcove-ai/alcove.git",
    "https://github.com/pulp/hosted-agents.git",
]

# The eight git clone/fetch paths the profile allows on github.com: GET
# info/refs and POST git-upload-pack for each repository, with and without
# the .git suffix. git-receive-pack (push) is deliberately absent.
EXPECTED_GITHUB_PATHS = {
    ("GET", "/alcove-ai/alcove/info/refs"),
    ("GET", "/alcove-ai/alcove.git/info/refs"),
    ("POST", "/alcove-ai/alcove/git-upload-pack"),
    ("POST", "/alcove-ai/alcove.git/git-upload-pack"),
    ("GET", "/pulp/hosted-agents/info/refs"),
    ("GET", "/pulp/hosted-agents.git/info/refs"),
    ("POST", "/pulp/hosted-agents/git-upload-pack"),
    ("POST", "/pulp/hosted-agents.git/git-upload-pack"),
}

EXPECTED_API_PREFIXES = (
    "/repos/alcove-ai/alcove",
    "/repos/pulp/hosted-agents",
)


def load_yaml(path):
    with open(path) as f:
        return yaml.safe_load(f)


class TestOneoffDefinitions(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.investigator = load_yaml(os.path.join(AGENTS_DIR, "investigator.yml"))
        cls.reviewer = load_yaml(os.path.join(AGENTS_DIR, "reviewer.yml"))
        cls.profile = load_yaml(os.path.join(PROFILES_DIR, "oneoff-read-only.yml"))
        cls.defs = {"investigator": cls.investigator, "reviewer": cls.reviewer}

    def test_enforce_mode(self):
        for name, d in self.defs.items():
            self.assertEqual(d.get("enforcement_mode"), "enforce", name)

    def test_no_credentials(self):
        for name, d in self.defs.items():
            self.assertNotIn("credentials", d, name)

    def test_exactly_the_two_repositories(self):
        for name, d in self.defs.items():
            urls = [r["url"] for r in d["repos"]]
            self.assertEqual(sorted(urls), sorted(EXPECTED_REPOS), name)

    def test_budget_and_time_limit_are_pinned(self):
        # Goal 16 criterion 4: every run has a time limit and a budget.
        # Without budget_usd nothing in the chain supplies a cap, so the
        # number must sit in the definition, pinned here like the timeout.
        expected = {"investigator": (3600, 3), "reviewer": (1800, 2)}
        for name, d in self.defs.items():
            timeout, budget = expected[name]
            self.assertEqual(d["timeout"], timeout, name)
            self.assertEqual(d["budget_usd"], budget, name)

    def test_dated_model(self):
        # A date in the name is required: the provider refuses undated
        # model names, so a model without @YYYYMMDD (or -YYYYMMDD) fails
        # at run time.
        for name, d in self.defs.items():
            self.assertRegex(d["model"], r"@\d{8}$", name)

    def test_no_dev_container(self):
        # The agents only read: no Go toolchain is needed, and its module
        # downloads would not pass the Gate anyway.
        for name, d in self.defs.items():
            self.assertNotIn("dev_container", d, name)

    def test_definitions_name_the_profile(self):
        for name, d in self.defs.items():
            self.assertEqual(d.get("profiles"), ["oneoff-read-only"], name)

    def test_profile_tools_grant_nothing_and_request_no_credential(self):
        tools = self.profile["tools"]
        self.assertEqual(list(tools), ["github"])
        self.assertEqual(tools["github"], {})

    def test_profile_rules_allow_no_push_or_other_write(self):
        github_paths = set()
        for rule in self.profile["rules"]:
            self.assertEqual(list(rule), ["allow"], "rules carry only allow entries")
            allow = rule["allow"]
            method = allow["method"]
            host = allow["host"]
            path = allow["path"]
            self.assertIn(method, ("GET", "POST"), "only read methods")
            if host == "github.com":
                self.assertNotIn("git-receive-pack", path)
                if method == "POST":
                    self.assertIn(path, [p for m, p in EXPECTED_GITHUB_PATHS if m == "POST"],
                                  "the only allowed POST is git-upload-pack")
                github_paths.add((method, path))
            elif host == "api.github.com":
                self.assertEqual(method, "GET", "the API is read only")
                self.assertTrue(path.startswith(EXPECTED_API_PREFIXES),
                                "API reads stay below the two repositories: %s" % path)
            else:
                self.fail("unexpected host %s" % host)
        self.assertEqual(github_paths, EXPECTED_GITHUB_PATHS)

    def test_profile_covers_both_repositories_clone_paths(self):
        # Every repository a definition names must be clonable through the
        # profile: both URL spellings (with and without .git) of the repo
        # path, for both info/refs and git-upload-pack.
        for repo in EXPECTED_REPOS:
            path_base = "/" + repo.split("github.com/")[1]
            for suffix in (path_base, path_base[:-4] if path_base.endswith(".git") else path_base):
                for leaf in ("info/refs", "git-upload-pack"):
                    method = "POST" if leaf == "git-upload-pack" else "GET"
                    self.assertIn((method, "%s/%s" % (suffix, leaf)), EXPECTED_GITHUB_PATHS)


if __name__ == "__main__":
    unittest.main()
