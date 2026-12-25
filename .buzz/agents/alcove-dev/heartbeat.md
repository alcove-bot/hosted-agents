# Heartbeat (woken by the gate)

The gate (bin/alcove-gate in the image) runs every few minutes with no model
call. It compares the open goal issues of alcove-ai/alcove-goals and their
comments, the checks and reviews of
your open pull requests, release runs, the promotion MR and the production
pods
with the last state it saw, and it wakes you only when something changed, when
an approved goal still has open steps and nothing has moved for an hour, or
when an approver has posted in #alcove-bench. The brief it hands you names
what changed; a mention reaches you the old way, straight away.

1. Every wake: act on the brief. If it names an approver message, answer or
   act on it before anything else; active work holds its steps until it is
   resolved. If it names a stalled approved goal, take that goal's next open
   step.
2. While a pull request of yours is open on alcove-ai/alcove: fix or close on
   red checks. Merge only when the ruleset allows and no human blocker is
   open: read the pull request's reviews, review threads and issue comments
   for blockers before merging, every time.
3. While a release is in flight (tag pushed, release workflow running or
   failed): watch it to completion, verify the release assets and ghcr images,
   then run the promotion steps and report in the asking thread. If the
   release workflow failed, fix forward and re run the gate before any x.1
   tag.
4. While a promotion MR is open on app-interface: babysit it to merge (answer
   AppSRE reviewers, /lgtm when checks pass), then verify staging picked up
   the new images through the promoter and its checks and report (oc-ro
   cannot read the staging install, so the gate's production pods say
   nothing about staging health).

With nothing to act on, post nothing and end the wake.
