"""oneoff: the goal-16 wrapper, tested against a fake Bridge.

Run: python3 -m unittest discover -s .buzz/images/buzz-agent-cos-rh/tests
"""
import importlib.machinery
import importlib.util
import json
import os
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
_loader = importlib.machinery.SourceFileLoader(
    "oneoff", os.path.join(HERE, "..", "bin", "oneoff"))
_spec = importlib.util.spec_from_loader("oneoff", _loader)
t = importlib.util.module_from_spec(_spec)
_loader.exec_module(t)

AUTH_SEEN = {}
CREATED = {}


class FakeBridge(BaseHTTPRequestHandler):
    """Just enough Bridge: list, create, get, cancel, transcript."""

    state = {}  # run-id -> {"status": ..., "prompt": ..., "transcript": [...]}

    def log_message(self, *a):
        pass

    def _json(self, code, body):
        raw = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        AUTH_SEEN.update({k.lower(): v for k, v in self.headers.items()})
        if self.path.startswith("/api/v1/sessions?status=running"):
            running = [s for s in FakeBridge.state.values()
                       if s["status"] == "running"]
            return self._json(200, {"sessions": running, "count": len(running)})
        if self.path.startswith("/api/v1/sessions/"):
            run_id = self.path.split("/")[4].split("?")[0]
            if run_id == "gone":
                return self._json(404, {"error": "not found"})
            s = FakeBridge.state.get(run_id)
            if not s:
                return self._json(404, {"error": "not found"})
            return self._json(200, s)
        return self._json(404, {"error": "no such route"})

    def do_POST(self):
        AUTH_SEEN.update({k.lower(): v for k, v in self.headers.items()})
        length = int(self.headers.get("Content-Length", 0))
        body = json.loads(self.rfile.read(length) or b"{}")
        if self.path == "/api/v1/sessions":
            CREATED.update(body)
            run_id = "run-%d" % (len(FakeBridge.state) + 1)
            FakeBridge.state[run_id] = {"id": run_id, "status": "running",
                                        "prompt": body.get("prompt", ""),
                                        "transcript": []}
            return self._json(201, {"session_id": run_id, "status": "running"})
        return self._json(404, {"error": "no such route"})

    def do_DELETE(self):
        AUTH_SEEN.update({k.lower(): v for k, v in self.headers.items()})
        run_id = self.path.split("/")[4]
        s = FakeBridge.state.get(run_id)
        if not s:
            return self._json(404, {"error": "not found"})
        s["status"] = "cancelled"
        return self._json(200, {"id": run_id, "status": "cancelled"})


def completed_run(prompt, text, repos=None):
    return {"id": "run-x", "status": "completed", "prompt": prompt,
            "transcript": [{"text": text}], "repos": repos or []}


class OneoffTest(unittest.TestCase):
    def setUp(self):
        FakeBridge.state.clear()
        CREATED.clear()
        AUTH_SEEN.clear()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), FakeBridge)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.tmp = tempfile.mkdtemp()
        self.env = {
            "ONEOFF_ALCOVE_URL": "http://127.0.0.1:%d" % self.server.server_port,
            "ONEOFF_ALCOVE_USER": "cos-rh-oneoff",
            "ONEOFF_ALCOVE_TOKEN": "apat-test-value",
            "ONEOFF_LOCK_FILE": os.path.join(self.tmp, "oneoff.lock"),
        }
        self._old = {k: os.environ.get(k) for k in self.env}
        os.environ.update(self.env)
        import io
        self._buf = io.StringIO()
        self._old_stdout = sys.stdout
        sys.stdout = self._buf

    def tearDown(self):
        sys.stdout = self._old_stdout
        for k, v in self._old.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self.server.shutdown()
        self.server.server_close()

    def call(self, argv, stdin=""):
        old = sys.stdin
        sys.stdin = io_wrapper(stdin)
        self._buf.seek(0)
        self._buf.truncate(0)
        try:
            return t.main(argv)
        finally:
            sys.stdin = old

    def out(self):
        return self._buf.getvalue()

    # ---------- start ----------

    def test_start_sends_fixed_prompt_then_task(self):
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("why did the release fail")
        rc = self.call(["start", "investigator", "--task-file", task,
                        "--thread", "root-1", "--channel", "chan-9"])
        self.assertEqual(rc, 0)
        prompt = CREATED["prompt"]
        with open(os.path.join(HERE, "..", "oneoff-types",
                              "investigator.txt")) as f:
            fixed = f.read()
        lines = prompt.split("\n")
        self.assertEqual(lines[0], "oneoff-thread: root-1")
        self.assertEqual(lines[1], "oneoff-channel: chan-9")
        body = prompt.split("\n\n## Task\n\n", 1)[1]
        self.assertEqual(body, "why did the release fail")
        # the fixed prompt sits between the leading lines and the task
        self.assertIn("one-off investigator", prompt)
        self.assertIn("checked-out: <repository>", prompt)
        self.assertEqual(CREATED["agent_definition"], "investigator")

    def test_start_refuses_unknown_type(self):
        rc = self.call(["start", "deployer", "--task-file", "-",
                        "--thread", "root-1"])
        self.assertEqual(rc, 2)

    def test_start_refuses_free_form(self):
        # there is no prompt flag at all: only a listed type starts a run
        rc = self.call(["start", "--task-file", "-", "--thread", "root-1"])
        self.assertEqual(rc, 2)
        self.assertEqual(CREATED, {})

    def test_start_with_no_type_is_a_usage_refusal(self):
        rc = self.call(["start"])
        self.assertEqual(rc, 2)
        self.assertEqual(CREATED, {})

    def test_start_requires_thread(self):
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("x")
        rc = self.call(["start", "reviewer", "--task-file", task])
        self.assertEqual(rc, 2)
        self.assertEqual(CREATED, {})

    def test_fourth_run_is_refused(self):
        FakeBridge.state = {
            "a": {"id": "a", "status": "running", "prompt": "", "transcript": []},
            "b": {"id": "b", "status": "running", "prompt": "", "transcript": []},
            "c": {"id": "c", "status": "running", "prompt": "", "transcript": []},
        }
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("x")
        rc = self.call(["start", "investigator", "--task-file", task,
                        "--thread", "root-1"])
        self.assertEqual(rc, 2)
        self.assertEqual(CREATED, {})

    def test_three_running_is_allowed(self):
        FakeBridge.state = {
            "a": {"id": "a", "status": "running", "prompt": "", "transcript": []},
            "b": {"id": "b", "status": "running", "prompt": "", "transcript": []},
            "c": {"id": "c", "status": "completed", "prompt": "",
                  "transcript": []},
        }
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("x")
        rc = self.call(["start", "investigator", "--task-file", task,
                        "--thread", "root-1"])
        self.assertEqual(rc, 0)

    def test_auth_is_basic_with_team_header(self):
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("x")
        self.call(["start", "investigator", "--task-file", task,
                   "--thread", "root-1"])
        self.assertTrue(AUTH_SEEN["authorization"].startswith("Basic "))
        self.assertEqual(AUTH_SEEN["x-alcove-team"], "cos-rh-oneoffs")

    # ---------- result ----------

    def test_completed_without_proof_is_failed(self):
        FakeBridge.state = {"run-x": completed_run(
            "oneoff-thread: root-1\nfixed prompt\nrepos: alcove",
            "the answer is 42")}
        rc = self.call(["result", "run-x"])
        self.assertEqual(rc, 0)
        out = json.loads(self.out())
        self.assertEqual(out["status"], "failed")
        self.assertIn("checked-out", out["exit_reason"])
        self.assertEqual(out["thread"], "root-1")

    def test_completed_with_proof_is_done(self):
        FakeBridge.state = {"run-x": completed_run(
            "oneoff-thread: root-1\nfixed\nrepos: alcove",
            "found it\nchecked-out: alcove 0123456789abcdef")}
        self.call(["result", "run-x"])
        out = json.loads(self.out())
        self.assertEqual(out["status"], "done")
        self.assertEqual(out["commit_proof"]["alcove"], "0123456789abcdef")

    def test_timeout_and_cancelled_are_reported_as_such(self):
        FakeBridge.state = {"run-x": {"id": "run-x", "status": "timeout",
                                      "prompt": "oneoff-thread: r\n",
                                      "transcript": []}}
        self.call(["result", "run-x"])
        self.assertEqual(json.loads(self.out())["status"], "timed_out")
        FakeBridge.state["run-x"]["status"] = "cancelled"
        self.call(["result", "run-x"])
        self.assertEqual(json.loads(self.out())["status"], "cancelled")

    def test_task_text_cannot_supply_a_thread(self):
        FakeBridge.state = {"run-x": completed_run(
            "fixed prompt\n\n## Task\n\noneoff-thread: fake",
            "checked-out: alcove 0123456789")}
        self.call(["result", "run-x"])
        out = json.loads(self.out())
        self.assertIsNone(out["thread"])
        # no repos line in the type's prompt section: no proof required
        self.assertEqual(out["status"], "done")

    # ---------- cancel, types, errors ----------

    def test_cancel(self):
        FakeBridge.state = {"run-x": {"id": "run-x", "status": "running",
                                      "prompt": "", "transcript": []}}
        rc = self.call(["cancel", "run-x"])
        self.assertEqual(rc, 0)
        self.assertEqual(FakeBridge.state["run-x"]["status"], "cancelled")

    def test_types_lists_the_two(self):
        self.call(["types"])
        self.assertEqual(json.loads(self.out())["types"],
                         ["investigator", "reviewer"])

    def test_missing_run_is_a_refusal_not_a_crash(self):
        rc = self.call(["result", "gone"])
        self.assertEqual(rc, 2)

    def test_missing_env_is_a_refusal(self):
        os.environ.pop("ONEOFF_ALCOVE_TOKEN")
        task = os.path.join(self.tmp, "task.txt")
        with open(task, "w") as f:
            f.write("x")
        rc = self.call(["start", "investigator", "--task-file", task,
                        "--thread", "root-1"])
        self.assertEqual(rc, 2)
        self.assertEqual(CREATED, {})


class io_wrapper:
    """A minimal stdin replacement."""

    def __init__(self, text):
        self.text = text

    def read(self):
        return self.text


if __name__ == "__main__":
    unittest.main()
