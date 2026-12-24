# alcove-promoter

A small ordinary program with no model in it. It watches the product repo's
releases and promotes each one: staging first, then the staging suite, then
production only on green.

Flow per release:

1. Verify the tag's commit is on main and its required checks are green
   (only GitHub Actions runs count, newest run per name decides, skipped is
   not green). Anything else stops the release.
2. Open (or find, by exact title) the staging merge request on the
   app-interface fork path, /lgtm it, and let the self-service merge bot
   land it.
3. Wait for staging's `/api/v1/health` to report the new version, then run
   the staging suite from the repo at the tag.
4. On green, the same for production. On failure, stop the release for good.

Failures and production holds post a machine-formatted commit status on the
release commit (`PROMOTER stopped: ...`, `PROMOTER production hold: ...`)
that wakes alcove-dev. Statuses are one-way: the promoter never reads them
as input. A production hold never lifts by itself: staging was green for the
release that broke production too. It ends with a reviewed one-line pull
request (`unhold_production: <tag>` in the config), effective only once that
named release is green on staging. Nothing is ever rolled back.

Every step is idempotent: state persists atomically per release phase, merge
requests are found by title before being created, and the suite always runs
again after a restart, so a restart never promotes twice and never skips the
tests. `hold_production: true` in the config is the one-line gate that keeps
production untouched until the first deploy is approved.

Credentials: `GH_TOKEN` and `GITLAB_TOKEN` env vars from single-key Secret
mounts. No Bridge credentials; the health endpoints answer without login.

See `config.example.yaml` for every key; the real values live only in the
pod's config. Tests (`go test ./...`) cover the promotion scenarios against
fakes: failed suite, version never comes up, unhealthy production, restart
mid-promotion, two releases close together, the off-main and red-checks
gates, the deploy-file bump, and the hold rules: green staging alone does
not lift a hold, the unhold line naming the release does, and the unhold
line naming another release does not.
