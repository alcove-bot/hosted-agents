# promise-watcher-rh

The RH org's promise automation, copied from Personal's promise-watcher (bmbouter/cluster `images/promise-watcher`)
for RH parity phase C. The code is copied; nothing is shared with Personal at runtime.

What it does, by code and with no model:

- Reads `.buzz/staff/promises.md`, `.buzz/config/org-chart.yaml`, `.buzz/config/freshness.yaml` and every
  `.buzz/agents/<slug>/agent.yaml` from pulp/hosted-agents main through the GitHub API, polling (no webhooks).
- Who is above whom comes from the org chart. Since cos-rh reports to Brian and Brian's Claude (staff 89074cb7,
  2026-12-18), and Brian's Claude to all three equals, a cos-rh promise's `verified`, `blocked:`/`withdrawn:`
  and escalations may come from, or reach, Brian, Brian's Claude, Dennis or Decko.
- Resolves `blocked:` refs (`promise`, `pr pulp/hosted-agents#<n>`, `github`, `until`) and posts `unblocked:` in the
  promise's thread. `decision` refs are refused: RH has no board.
- Checks `| check: pr pulp/hosted-agents#<n> merged` and `| check: file pulp/hosted-agents <path> contains|lacks <text>`
  and posts `verified` when one holds.
- Waits (`wait: <ref> | then: ...`, where a ref may also be `ci pulp/hosted-agents <sha>`, read from GitHub statuses
  and check runs) get `woke:`. Asks (`Waiting on <name>: ...`) get a `reminder:` at 4 h (Dennis and Decko: 24 h) and
  an `escalated:` up the org chart at 24 h, never to a person. Nothing posts to or mentions Brian, and a promise
  line owned by a person (Brian, Dennis, Decko) is invalid: the watcher leaves it alone and never mentions them for it.
- Outputs declared in freshness.yaml or an agent.yaml `outputs:` get `stale:` and `fresh:` posts. Liveness outputs
  add `max_unread` (20m): a crash-looping agent's sidecar refuses connections and its tick never ages, so the
  unread window is what reaches #staff, within an hour of a hard outage (staff 93f3221b, 2026-12-17). Freshness
  escalation may reach a person, unlike the asks: a liveness output is owned by the CoS, whose steps up are
  Brian, Brian's Claude, and through it Dennis and Decko, and a silent stale liveness is exactly what they must
  hear about; STALE_ESCALATE_S (4 h) of owner silence brings one `escalated: stale` mentioning them.
- Escalation of stale agents (Brian, 2026-12-17, after every RH agent and cos-rh crash looped for about 22 hours
  while the only reader of the stale: posts was cos-rh): each agent's liveness is its check-in, and past its max gap
  (freshness.yaml `escalation:` max_gap, default 6h, or `gaps: {<role>: <age>}`) it is stale here. One top level
  #staff post `escalation: stale <roles> (<why>)` mentions Brian's Claude (key from the org chart) when cos-rh is
  stale, when at least half the agents are, or when a stale: alert went an hour with no word from cos-rh in its
  thread; an hour later with no word from Brian's Claude in that thread, one reply `escalation: to Brian ...`
  mentions Brian. One incident at a time, closed by a `resolved:` reply once every agent named checks in again.
  A `drill: {role, max_gap}` entry watches a made up agent that never checks in, for a live check.

- Serves each owner's wakes at `GET /wakes/<role>.json` on the Service `promise-watcher-rh:8080`, for the heartbeat
  gate's promise-check in agent-base. The namespace admits every pod in it, so there is no /hook (a POST gets 405).

Its posts and wakes carry event ids and refs, plus a wait's own `then:` step shown back to its owner. Nothing
here writes to the repository, and pulp/hosted-agents is public, so no message content belongs in it.

Credentials: only its own Buzz key and owner tag, from the vault-secret `agent-promise-watcher-rh`
(app-interface/pulp/stage/agents/agent-promise-watcher-rh, keys `nsec` and `auth-tag`). It holds no GitHub credential:
pulp/hosted-agents is public, so files come from raw.githubusercontent.com (outside the API limit) and API reads
(PR state, CI, commit history) are anonymous. GitHub's anonymous limit is 60 an hour per egress IP, shared with other
tenants, and a conditional 304 counts against it too, so the watcher spends at most 40 API calls in any rolling hour
(API_BUDGET); a ref that needs one past that reads as unknown until a later pass. Full passes run every 30 minutes,
and a new `blocked:`, `withdrawn:`, `promise:` or `wait:` post from someone else brings one forward, at most one every
5 minutes. Its own posts never trigger a pass. It never writes to GitHub.

Run the tests: `python3 -m unittest discover -s .buzz/images/promise-watcher-rh/tests`.
Release: tag `promise-watcher-rh-v<x.y.z>`, then pin the digest the build prints in
`deploy/buzz-agents/promise-watcher-rh-deployment.yaml` before raising replicas.
