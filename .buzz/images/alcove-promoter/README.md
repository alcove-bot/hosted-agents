# alcove-promoter

A small ordinary program with no model in it. It watches the product repo's
releases and promotes each one: staging first, then the staging suite, then
production only on green.

Flow per release, oldest unfinished release first (a green release waiting
on production is never orphaned by a newer one; a release waiting behind the
production hold does not block the line):

1. Verify the tag's commit is on main and its required checks are green
   (only GitHub Actions runs count, newest run per name decides, skipped is
   not green), and that the release workflow's run on the tag has succeeded
   (the release page appears before the images are built). Anything else
   stops the release.
2. Open (or find, by exact title) the staging merge request on the
   app-interface fork path, /lgtm it, and let the self-service merge bot
   land it. The branch is cut from the current upstream commit, never from
   the lagging fork. A merge request found by title is trusted only after
   its author, branch and changed file are verified, and a missing /lgtm
   (a restart between create and note) is re-posted.
3. Wait for staging's `/api/v1/health` to report the new version, then run
   the staging suite from the repo at the tag, once per release; the suite
   gets the install base URL, never the health endpoint, and nothing else
   from the environment besides PATH and HOME.
4. On green, the same for production. On failure, stop the release for good.

Failures and production holds post a machine-formatted commit status on the
release commit (`PROMOTER stopped: <code>`, `PROMOTER production hold:
<code>` with a short fixed reason code; detail goes to the pod log) that
wakes alcove-dev. The wake is persisted as owed before the first post
attempt and retried on every tick until it lands. Statuses are one-way: the
promoter never reads them as input. A production hold never lifts by
itself: staging was green for the release that broke production too. It
ends with a reviewed one-line pull request (`unhold_production: <tag>` in
the config), effective only once that named release — strictly newer than
the one that broke production — is green on staging. The line works once.
Nothing is ever rolled back. When the release the unhold line names stays
slow, the promoter does not go back to an older held release: a person
decides — get that merge request merged, or name a newer release.

Every step is idempotent: state persists atomically per release phase, merge
requests are found by title before being created, and a restart never
promotes twice and never skips the tests. `hold_production: true` in the
config is the one-line gate that keeps production untouched until the first
deploy is approved.

Before the promoter is allowed to write anything on the pod, a rehearsal
(`-rehearse`) of the current release must pass: every read goes against the
real GitHub, GitLab, health endpoints and deploy file, every write is
printed instead (with the full deploy file diff), and nothing is persisted.

Credentials: `GH_TOKEN` and `GITLAB_TOKEN` env vars from single-key Secret
mounts. No Bridge credentials; the health endpoints answer without login.

See `config.example.yaml` for every key; the real values live only in the
pod's config. Tests (`go test ./...`) cover the promotion scenarios against
strict fakes (unknown parameters, wrong types and overlong status texts are
rejected): failed suite, version never comes up, unhealthy production,
restart mid-promotion, two releases close together, the off-main and
red-checks gates, the release-run gate, the deploy-file bump against golden
files, the hold rules, the wake retry, and the rehearsal.
