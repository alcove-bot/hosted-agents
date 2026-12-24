#!/usr/bin/env python3
"""Tests for check-session-secrets.py.

Each case builds a minimal Deployment in a temp dir, runs the checker as a
subprocess against it, and asserts on the exit code and the reported lines.
The DEPLOY_DIR the checker scans is fixed relative to the script, so the
tests point it at a temp dir through the only seam it has: they chdir into a
sandbox repo layout and invoke the script by its real path. DEPLOY_DIR is
resolved from the script's own location at import time, so instead of relying
on the path the tests exercise session_violations() directly with the temp
deployment, plus one end-to-end run against the repo's real deployments (the
auditor-rh red and the cos-rh green are load-bearing until its rewiring).
"""
import importlib.util
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(__file__))

_spec = importlib.util.spec_from_file_location(
    "check_session_secrets", os.path.join(os.path.dirname(__file__),
                                          "check-session-secrets.py"))
check_session_secrets = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(check_session_secrets)

HERE = os.path.dirname(os.path.abspath(__file__))
REPO_DEPLOY = os.path.join(HERE, "..", "..", "deploy", "buzz-agents")

HEADER = """apiVersion: apps/v1
kind: Deployment
metadata:
  name: buzz-agent-fixture
"""


def write_deployment(dirpath, body):
    os.makedirs(dirpath, exist_ok=True)
    path = os.path.join(dirpath, "fixture-deployment.yaml")
    with open(path, "w") as f:
        f.write(HEADER + body)
    return path


SESSION_ENV_PAIR = """spec:
  template:
    spec:
      containers:
      - name: agent
        env:
        - name: ANTHROPIC_API_KEY
          valueFrom:
            secretKeyRef:
              name: maas
              key: token
        - name: BUZZ_PRIVATE_KEY
          valueFrom:
            secretKeyRef:
              name: agent-fixture
              key: nsec
"""


class SessionSecretFree(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.deploy_dir = os.path.join(self.tmp.name, "deploy")

    def check(self, body):
        path = write_deployment(self.deploy_dir, body)
        slug, violations = check_session_secrets.session_violations(path)
        return violations

    def test_clean_session(self):
        self.assertEqual(self.check(SESSION_ENV_PAIR), [])

    def test_secret_volume_mount_fails(self):
        violations = self.check(SESSION_ENV_PAIR + """        volumeMounts:
        - name: agent-secret
          mountPath: /run/secrets/agent
      volumes:
      - name: agent-secret
        secret:
          secretName: agent-fixture
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("mounts Secret volume agent-secret", violations[0])

    def test_projected_secret_volume_mount_fails(self):
        violations = self.check(SESSION_ENV_PAIR + """        volumeMounts:
        - name: projected
          mountPath: /run/secrets/projected
      volumes:
      - name: projected
        projected:
          sources:
          - secret:
              name: agent-fixture
          - configMap:
              name: some-config
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("projected Secret agent-fixture", violations[0])

    def test_projected_configmap_alone_is_clean(self):
        violations = self.check(SESSION_ENV_PAIR + """        volumeMounts:
        - name: projected
          mountPath: /etc/config
      volumes:
      - name: projected
        projected:
          sources:
          - configMap:
              name: some-config
""")
        self.assertEqual(violations, [])

    def test_env_from_secret_fails(self):
        violations = self.check(SESSION_ENV_PAIR + """        envFrom:
        - secretRef:
            name: agent-fixture
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("envFrom pulls every key of Secret agent-fixture", violations[0])

    def test_env_from_configmap_is_clean(self):
        violations = self.check(SESSION_ENV_PAIR + """        envFrom:
        - configMapRef:
            name: some-config
""")
        self.assertEqual(violations, [])

    def test_secret_key_ref_outside_pair_fails(self):
        violations = self.check("""spec:
  template:
    spec:
      containers:
      - name: agent
        env:
        - name: GH_TOKEN
          valueFrom:
            secretKeyRef:
              name: agent-fixture
              key: gh
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("outside the phase 2 pair", violations[0])

    def test_init_container_secret_mount_fails(self):
        violations = self.check(SESSION_ENV_PAIR + """      initContainers:
      - name: boot-resume
        volumeMounts:
        - name: agent-secret
          mountPath: /run/secrets/agent
      volumes:
      - name: agent-secret
        secret:
          secretName: agent-fixture
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("init container boot-resume mounts Secret volume", violations[0])

    def test_init_container_env_from_secret_fails(self):
        violations = self.check(SESSION_ENV_PAIR + """      initContainers:
      - name: boot-resume
        envFrom:
        - secretRef:
            name: agent-fixture
""")
        self.assertEqual(len(violations), 1)
        self.assertIn("init container boot-resume envFrom", violations[0])

    def test_init_container_phase2_pair_is_clean(self):
        violations = self.check(SESSION_ENV_PAIR + """      initContainers:
      - name: boot-resume
        env:
        - name: BUZZ_PRIVATE_KEY
          valueFrom:
            secretKeyRef:
              name: agent-fixture
              key: nsec
""")
        self.assertEqual(violations, [])

    def test_broker_container_mounts_are_not_checked(self):
        violations = self.check(SESSION_ENV_PAIR + """      - name: broker
        volumeMounts:
        - name: agent-secret
          mountPath: /run/secrets/agent
      volumes:
      - name: agent-secret
        secret:
          secretName: agent-fixture
""")
        self.assertEqual(violations, [])


class RealDeployments(unittest.TestCase):
    """The checker over the repo's own deployments, as CI will run it.

    cos-rh, pulpbot and experiments-rh are green on their pending pins; on
    main their sessions still carry mounts until those pins roll, and
    auditor-rh stays red until its own rewiring. What must hold on main
    today: the run completes and reports the auditor violation it always
    reported, with no new envFrom/projected/init-container violation
    anywhere (no deployment uses those today).
    """

    def test_no_new_kinds_of_violation(self):
        proc = subprocess.run(
            [sys.executable, os.path.join(HERE, "check-session-secrets.py")],
            capture_output=True, text=True)
        lines = [l for l in proc.stdout.splitlines() if l.startswith("FAIL")]
        new_kinds = [l for l in lines
                     if "envFrom" in l or "projected" in l or "init container" in l]
        self.assertEqual(new_kinds, [])
        self.assertTrue(any("auditor-rh" in l and "mounts Secret volume" in l
                            for l in lines),
                        "the auditor-rh session violation disappeared; the "
                        "checker's scope changed unexpectedly")


if __name__ == "__main__":
    unittest.main()
