#!/usr/bin/env python3
"""Fail when a deployment's AGENT_REVISION disagrees with its pinned image comment.

Every deploy/buzz-agents/*-deployment.yaml that sets AGENT_REVISION must pin its
agent image by digest with an inline comment naming the built version, e.g.:

    image: ghcr.io/pulp/buzz-agent-pulpbot@sha256:...  # v0.1.23, registry digest

Drift between the env value and the comment (staff a6040c45, 2026-12-22) made
agents report the wrong version while running the new image. This check keeps
the two glued together.

Deployments without AGENT_REVISION (merge-bot-rh, promise-watcher-rh) are
skipped: they report their own image tags and have no revision env to compare.
"""

import re
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
DEPLOY_DIR = REPO / "deploy" / "buzz-agents"

IMAGE_RE = re.compile(
    r"^(?P<indent>\s*)image:\s*ghcr\.io/pulp/buzz-agent-(?P<slug>[\w.-]+)@sha256:[0-9a-f]{64}(?P<comment>\s*#.*)?$",
    re.MULTILINE,
)
VERSION_RE = re.compile(r"v\d+\.\d+\.\d+")
REVISION_RE = re.compile(r"value:\s*(v\d+\.\d+\.\d+)\s*$", re.MULTILINE)


def check(path: Path) -> list[str]:
    text = path.read_text()
    m = REVISION_RE.search(text)
    if not m:
        return []
    revision = m.group(1)
    problems = []
    for im in IMAGE_RE.finditer(text):
        comment = im.group("comment")
        if not comment:
            problems.append(
                f"{path.name}: buzz-agent-{im.group('slug')} image pin has no "
                f"# version comment (expected {revision})"
            )
            continue
        vm = VERSION_RE.search(comment)
        if not vm:
            problems.append(
                f"{path.name}: image comment {comment.strip()!r} has no version"
            )
        elif vm.group(0) != revision:
            problems.append(
                f"{path.name}: AGENT_REVISION {revision} != image comment "
                f"{vm.group(0)} ({comment.strip()})"
            )
    return problems


def main() -> int:
    problems = []
    for path in sorted(DEPLOY_DIR.glob("*-deployment.yaml")):
        problems.extend(check(path))
    for p in problems:
        print(f"ERROR: {p}")
    if problems:
        return 1
    print("ok: every AGENT_REVISION matches its pinned image comment")
    return 0


if __name__ == "__main__":
    sys.exit(main())
