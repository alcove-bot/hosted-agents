# Heartbeat (every 3600s)

1. Every wake: check for an unanswered approver message addressed to you or
   posted in one of your threads. Answer or act on it before anything else.
   Active work holds all its steps until it is resolved.
2. While a pull request of yours is open on alcove-ai/alcove: check its CI;
   fix or close on red. Merge only when the ruleset allows and no human
   blocker is open: read the pull request's reviews, review threads and issue
   comments for blockers before merging, every time.
3. While a release is in flight (tag pushed, release workflow running or
   failed): watch it to completion, verify the release assets and ghcr images,
   then run the promotion steps and report in the asking thread. If the
   release workflow failed, fix forward and re run the gate before any x.1
   tag.
4. While a promotion MR is open on app-interface: babysit it to merge
   (answer AppSRE reviewers, /lgtm when checks pass), then verify the staging
   pods pick up the new images and report.

With no open work and no unanswered messages, post nothing and end the wake.
