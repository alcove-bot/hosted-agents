# A definition repo move (pulp-service to pulp/hosted-agents, 2026-12-16): the
# state PVC still held a clone whose origin was the old repo, so the entrypoint
# fetched the old repo's main, which no longer had .buzz/agents/<slug>, and every
# agent crash looped on "no definition". The entrypoint must notice that the
# saved clone's origin is not AGENT_DEFINITION_REPO and clone the new repo.
# Same harness as test_entrypoint_nsec.py.
import os
import subprocess
import unittest

from test_entrypoint_nsec import NsecTest


class RepoMoveTest(NsecTest):
    def test_old_clone_with_another_origin_is_replaced(self):
        w = self.w_path
        env = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
               "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
               "PATH": os.environ["PATH"]}
        # The old repo once held the agent, then deleted it, like pulp-service#1924.
        old = os.path.join(w, "old")
        subprocess.run(["git", "-c", "init.defaultBranch=main", "init", "-q", old], check=True, env=env)
        with open(os.path.join(old, "README"), "w") as f:
            f.write("old\n")
        subprocess.run(["git", "-C", old, "add", "-A"], check=True, env=env)
        subprocess.run(["git", "-C", old, "commit", "-qm", "old"], check=True, env=env)
        subprocess.run(["git", "clone", "-q", "file://" + old, os.path.join(w, "state", "definition")],
                       check=True, env=env)
        with open(os.path.join(w, "sec", "nsec"), "w") as f:
            f.write("nsec-after-move")
        self.wait_for_nseen(self.start({}), "nsec-after-move")
        url = subprocess.run(["git", "-C", os.path.join(w, "state", "definition"), "remote", "get-url", "origin"],
                             check=True, capture_output=True, text=True).stdout.strip()
        self.assertEqual(url, "file://" + self.repo)


# Only this class's own test runs from this module; NsecTest runs from its own file.
def load_tests(loader, tests, pattern):
    return loader.loadTestsFromName("test_old_clone_with_another_origin_is_replaced", RepoMoveTest)


if __name__ == "__main__":
    unittest.main()
