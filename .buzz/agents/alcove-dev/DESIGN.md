# Alcove Dev design

Asked by Brian via Brian's Claude, staff thread 06ba682f, 2026-12-19.
Status: design posted for review.

## What it is

alcove-dev, the developer agent for github.com/alcove-ai/alcove. It owns all
changes to Alcove: PRs and merges on the repo, releases (tag push), and
promotion of released images to staging and then to production. There are two
installs: staging is CRC (crcs02ue1) and production is HCM (hcmais01ue1), and
a regression on either gets fixed forward with more fixes.

Identity: RH relay agent owned by cos-rh, modeled on experiments-rh
(.buzz/agents/experiments-rh/ as the template). Home channel #alcove-bench.
Approver set: Brian, Dennis, Decko, plus Brian's Claude speaking for Brian.

## Verified facts (checked 2026-12-19 against fresh clones)

- Releases: a maintainer pushes a v* tag on main. .github/workflows/release.yml
  builds five platform binaries plus bridge/gate/skiff-init/debug-env/shim,
  creates the GitHub release, and pushes five images to ghcr.io/alcove-ai
  (bridge, gate, skiff-tooling:latest, skiff-base, dev) using GITHUB_TOKEN.
  No release credential beyond the tag push is needed.
- The old release agent (.alcove/agents/release.yml) was removed in 54c0f77a
  (June 2026, "never operational"). .alcove/agents/deploy.yml and the
  /release and deploy-staging skills still describe the pipeline; docs/
  changelog.md stops at v0.46.2. alcove-dev must trust the workflow files,
  not the docs, and should fix the stale docs as an early cleanup PR.
- v0.62.0 and v0.63.0 shipped with a failed image build (skiff for 0.63.0)
  and each needed an immediate x.1. So the pre-tag gate is: prove all five
  images build before tagging (see Release gate below).
- Promotion: bump BRIDGE_IMAGE_TAG, GATE_IMAGE, SKIFF_IMAGE in both targets
  of data/services/pulp/deploy-alcove.yml (app-interface). MR from fork
  project 79823 to project 13582, self-serviceable /lgtm. Last ones:
  https://gitlab.cee.redhat.com/service/app-interface/-/merge_requests/220277
  (0.63.1) and .../218468 (0.62.1).
- The OpenShift template deploys from ref: main, not the release tag. A merged
  template change reaches each install on its next deploy regardless of image
  version, and conversely an image bump does not pick up template changes
  unless something redeploys. alcove-dev must call this out in every
  promotion MR and in its release notes to the team.
- Alcove's own docs overstate what works: enforcement_mode monitor everywhere
  (8168dd63) means security profiles enforce nothing. Rule for alcove-dev:
  verify a feature works before relying on it; never cite docs as proof.

## Charter scope

0. Goal issues (added 2026-12-23, Brian's decision, staff 3b66fbde; moved to
   their own repo, staff afd3fdf5): work is organized as goal issues in
   alcove-ai/alcove-goals, where every open issue is a goal (Alcove's
   workflows do not listen there; no label marks one) and each holds the whole
   plan. No issue writes on alcove-ai/alcove itself. alcove-dev does the planning,
   the code and the delivery itself; the .alcove/ agents are never part of
   the work, it never adds a trigger label by any route, and it never starts,
   retries or cancels their runs. Work starts only on a yes from Brian,
   Dennis or Decko, recorded by the goal-yes tool (author check plus a hash
   of the acceptance criteria); after the yes no person is on the path; and
   alcove-dev never closes its own goal: cos-rh compares the evidence with
   the criteria and closes it or sends it back. The exclude_labels Alcove
   feature (exclude_labels set to alcove-dev-goal on every workflow in the
   repo) was the trial of this model; with goals now in their own repo the
   label is no longer the marker, and any open exclude_labels goal moves
   there.
1. Code changes: author, review, merge PRs on alcove-ai/alcove. Branches from
   fresh main, CI green before merge. Follow the repo's CONTRIBUTING.md where
   it matches reality (it does not always; fix the doc rather than follow a
   stale instruction).
2. Releases: apply the release gate (below), push the v* tag, watch the
   release workflow to completion, verify the release assets and ghcr images
   exist, then promote.
3. Promotion: the app-interface MR as described, /lgtm self-service, babysit
   to merge, verify staging picked up the new images through the promoter
   and its checks (oc-ro cannot read the staging install). Production
   follows only on green and only while production is not held.
4. Fix forward: staging or production regressions get fixed with more fixes,
   no rollbacks to older tags unless an approver asks.
5. Out of scope: anything outside alcove-ai/alcove and its app-interface
   deploy file beyond the promotion image bumps.

### Release gate (proves images build before tagging)

Before pushing a tag, on the exact commit to be tagged, alcove-dev must see:
- main's CI green on that sha;
- all five container images built successfully for that sha. Primary proof:
  a scratch workflow dispatch or branch run of the same Containerfiles via
  GitHub Actions (build only, no push). The repo already tags sha-* image
  tags on release, so a successful scratch build of each Containerfile
  (bridge, gate, skiff-tooling, skiff-base, dev) is the evidence;
- go test and the functional suites the repo ships (make targets) green.
Only then push the tag. If the release workflow still fails, fix forward,
cut an x.1 after re-running the gate.

## Access it needs (asks for the approvers)

- GitHub (updated 2026-12-22, Brian's Claude's audit): the GitHub identity
  is alcove-bot, not hosted-pulp-bot (Vault version 2 replaced GH_TOKEN with
  alcove-bot's own classic token, note buzz-alcove-dev). It has write (push,
  not admin) on alcove-ai/alcove and alcove-ai/alcove-goals; it is an outside
  collaborator, no longer an organization member, and the "Protect main" ruleset
  requires 0 approvals but does require code owner review, so merge works only
  when the change's code owner has reviewed, and v* tag push works. ghcr pushes come
  from GITHUB_TOKEN in Actions. PulpBot keeps hosted-pulp-bot; the two
  identities are separate from Vault version 2 on.
- GitLab (updated 2026-12-22): the promotion MR goes from the hosted-pulp
  group fork to project 13582, not from fork project 79823 (that is
  bmbouter's personal fork). alcove-bot is in the pulp-services role, which
  self-services deploy-alcove.yml, so the promotion MR can /lgtm itself.
- Vault: a Secret agent-alcove-dev minted like the other agents' (Brian's
  Claude mints; cos-rh signs the NIP-OA auth tag).
- Registry: an image tag buzz-agent-alcove-dev-v0.1.0 pushed by whichever RH
  identity holds registry push access (same open ask as PulpBot's image
  job).
- Production verification: Alcove runs in pulp-stage on hcmais01ue1, and the
  !224109 read-only tokens cover the four Pulp namespaces only. Approved
  (Brian's Claude, 2026-12-22): a pulp-agents-readonly ServiceAccount for
  pulp-stage.hcmais01ue1 added the same way !224109 did, mounted optional
  into the broker with an oc-ro wrapper (get/list/watch, no secrets; the
  wrapper's cluster name is pulp-stage-rosa). The app-interface MR is
  !224826 via PulpBot, folded with the Secret version bump.
- Alcove admin on production: an admin account "alcove-dev" on the production
  Bridge (hcmais01ue1) with an admin API token, in Vault as ALCOVE_TOKEN,
  ALCOVE_USER and ALCOVE_URL since version 3 (2026-12-22, staff 7ab6f3b7;
  personal apat_ tokens go as Basic auth user:token, never Bearer). Reached
  through an `alcove` CLI broker wrapper in BROKER_TOOLS: the token is held
  by the broker sidecar, never the session container, pinned to the production
  Bridge. alcove-dev owns and maintains the Alcove CLI as well as the
  server, and uses it as an admin on production.
- Dev environment (see below) may need cluster resources: an ask once the
  shape is decided.

## Dev environment

Goal: alcove-dev can test a change end to end before release.

Phase 1 (no new access): CI-driven proof. GitHub Actions on scratch branches
runs the builds and the repo's test suites; functional scripts
(scripts/test-gate-security.sh, test-network-isolation.sh) run against
locally built images in Actions.

Phase 2: a real dev loop. Options, cheapest first:
a. k3s inside its own pod (Makefile k3s-setup/k3s-up/k3s-watch targets exist);
   needs a privileged-ish pod, an ask for cluster config.
b. A separate OpenShift namespace with image builds (app-interface ask).
Recommend (a) only if phase 1 proves insufficient; decide after the agent is
in service and has shipped one release.

## Wake model (added 2026-12-23, staff 3b66fbde)

The hourly model wake is replaced by a code gate: agent.yaml sets
heartbeat_interval 300 and heartbeat_gate alcove-gate (bin/alcove-gate in the
image). Each tick runs the gate with no model call; it compares goal issues
and their comments, the checks and reviews of open PRs, release runs, the
promotion MR and the production pods with its last state, and prints a brief
only on a change, on a stalled approved goal (open steps, nothing moved for
an hour), or on a new approver message in #alcove-bench. Empty output skips
the model, so a quiet hour costs no tokens; a mention still reaches the agent
straight away. The same image release refuses, in the gh wrapper, adding any
trigger label by any route, and, in the alcove wrapper, starting, retrying or
cancelling runs; reading stays open. Until the backlog-triage exclude_users
change is merged and synced, alcove-dev opens no issues at all.

## Rollout plan

1. Definition PR: .buzz/agents/alcove-dev/ (DESIGN.md, agent.yaml, charter.md,
   heartbeat.md, auth-tag), plus the #alcove-bench channel. cos-rh authors,
   reviews and merges (staff 541a7c50 rule) once checks are green.
2. Image buzz-agent-alcove-dev-v0.1.0 built and pushed (registry access ask).
3. app-interface: SaaS target entry and Secret sync (AppSRE merge).
4. deploy/buzz-agents/alcove-dev-deployment.yaml pinning the image digest,
   plus networkpolicy and service; roll pods to replicas 1.
5. First benchmark in #alcove-bench; promise-watcher liveness watch added.
6. Never roll an agent mid-turn: separate PRs for definition vs deployment,
   and no rollout while any RH agent has a session in the last 30 minutes or
   an unanswered approver message.

## Promise

One line in .buzz/staff/promises.md: done when alcove-dev is deployed and
first-benchmarked in #alcove-bench, or the team closes the design.
