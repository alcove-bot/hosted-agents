package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// errStopped is the sentinel stop() returns: a stopped release is a normal
// terminal state for the tick, not an error to log and retry.
var errStopped = errors.New("release stopped")

// Promoter drives one release at a time through the promotion flow, oldest
// unfinished release first, so a green release waiting on production is
// never orphaned by a newer one. Every step is idempotent: merge requests
// are found by title before being created, health is re-polled, and the
// staging suite runs once per release (persisted as its own phase), so a
// restart never promotes twice and never skips the tests.
type Promoter struct {
	Cfg        Config
	GH         *GitHubClient
	GL         *GitLabClient
	Staging    *HealthPoller
	Production *HealthPoller
	Suite      Suite
	State      *State
	StatePath  string
	Logf       func(format string, args ...any)
}

func (p *Promoter) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

func (p *Promoter) save() error {
	return p.State.Save(p.StatePath)
}

// Tick processes the release that still needs work, oldest first, so a
// green release waiting on production is never orphaned by a newer one.
// A release waiting behind the production hold does not block the line:
// staging keeps running new releases during a hold. A held release resumes
// only when it is the newest one, so an older held release is never
// re-promoted over a newer one already in production.
func (p *Promoter) Tick() error {
	// A wake that could not be posted when it was owed is retried on every
	// tick until it lands; GitHub statuses are the only channel that wakes
	// alcove-dev, so losing one silences the promoter for good.
	p.postOwedWake()

	rels, err := p.GH.ListReleases()
	if err != nil {
		return fmt.Errorf("list releases: %w", err)
	}
	if len(rels) == 0 {
		return nil
	}
	sort.SliceStable(rels, func(i, j int) bool {
		return compareTags(rels[i].Tag, rels[j].Tag) < 0
	})
	var held Release
	for _, rel := range rels {
		st := p.State.Get(rel.Tag)
		if st.Phase == PhaseDone || st.Phase == PhaseStopped {
			continue
		}
		if st.Phase == PhaseProdHold {
			held = rel // remember the newest held one
			continue
		}
		return p.process(rel, st.Phase)
	}
	if held.Tag != "" {
		return p.process(held, PhaseProdHold)
	}
	return nil
}

// compareTags orders vX.Y.Z tags; a non-parseable tag sorts last.
func compareTags(a, b string) int {
	pa, oka := parseTag(a)
	pb, okb := parseTag(b)
	switch {
	case oka && okb:
		for i := range pa {
			if pa[i] != pb[i] {
				if pa[i] < pb[i] {
					return -1
				}
				return 1
			}
		}
		return 0
	case oka:
		return -1
	case okb:
		return 1
	}
	return strings.Compare(a, b)
}

// newerTag reports whether a is a strictly newer release than b.
func newerTag(a, b string) bool {
	return compareTags(a, b) > 0
}

func parseTag(t string) ([3]int, bool) {
	var v [3]int
	if !strings.HasPrefix(t, "v") {
		return v, false
	}
	n, err := fmt.Sscanf(t[1:], "%d.%d.%d", &v[0], &v[1], &v[2])
	if err != nil || n != 3 {
		return v, false
	}
	return v, true
}

func (p *Promoter) setPhase(tag, phase, note string) error {
	p.State.Set(tag, ReleaseState{Phase: phase, Note: note})
	return p.save()
}

// stop ends a release for good and wakes alcove-dev: a machine-formatted
// commit status on the release commit. The status carries a short fixed
// reason code (it is public and capped at 140 characters); the detail goes
// in the state file and the pod log. Statuses are one-way signals; the
// promoter never reads them as input.
func (p *Promoter) stop(rel Release, code, detail string) error {
	p.logf("stopping %s: %s: %s", rel.Tag, code, detail)
	p.State.Set(rel.Tag, ReleaseState{Phase: PhaseStopped, Note: code + ": " + detail})
	p.oweWake(rel.Sha, "failure", "PROMOTER stopped: "+code)
	if err := p.save(); err != nil {
		return err
	}
	p.postOwedWake()
	return errStopped
}

// holdProduction puts production promotions on hold and wakes alcove-dev.
// Staging keeps running new releases; nothing is rolled back.
func (p *Promoter) holdProduction(rel Release, code, detail string) error {
	p.logf("production hold on %s: %s: %s", rel.Tag, code, detail)
	p.State.ProductionHold = true
	p.State.HoldTag = rel.Tag
	p.State.Set(rel.Tag, ReleaseState{Phase: PhaseProdHold, Note: code + ": " + detail})
	p.oweWake(rel.Sha, "failure", "PROMOTER production hold: "+code)
	if err := p.save(); err != nil {
		return err
	}
	p.postOwedWake()
	return nil
}

// oweWake records a status the promoter owes alcove-dev. It is saved to the
// state file BEFORE any post is attempted, so a post that never lands is
// retried on later ticks instead of being lost.
func (p *Promoter) oweWake(sha, state, description string) {
	p.State.WakeOwed = &WakeSignal{
		Sha:         sha,
		Context:     "alcove-promoter/wake",
		State:       state,
		Description: description,
	}
}

// postOwedWake tries to post the owed wake status; on success the debt is
// cleared and saved, on failure it stays owed for the next tick.
func (p *Promoter) postOwedWake() {
	w := p.State.WakeOwed
	if w == nil {
		return
	}
	if err := p.GH.PostStatus(w.Sha, w.Context, w.State, w.Description); err != nil {
		p.logf("wake status still owed: %v", err)
		return
	}
	p.State.WakeOwed = nil
	if err := p.save(); err != nil {
		p.logf("clearing owed wake: %v", err)
	}
}

func (p *Promoter) process(rel Release, phase string) error {
	tag := rel.Tag

	// Releases past staging keep their place: re-running the staging suite
	// every tick would hammer staging while a hold lasts, and the suite
	// already passed for this release (persisted as its own phase).
	if phase != PhaseStagingGreen && phase != PhaseProdPending && phase != PhaseProdHold {
		if err := p.staging(rel, phase); err != nil {
			if errors.Is(err, errStopped) {
				return nil
			}
			return err
		}
	}

	// A production hold set by a failure never lifts by itself: staging was
	// green for the release that broke production too. It lifts only by the
	// reviewed one-line pull request (unhold_production: <tag>), and only
	// once that named release is green on staging and strictly newer than
	// the release that broke production. The line works once; after that it
	// is ignored until it is removed.
	if p.State.ProductionHold && p.Cfg.UnholdProduction != "" {
		switch {
		case p.State.UnholdConsumed == p.Cfg.UnholdProduction:
			p.logf("unhold line for %s already used; remove the line to arm a new one",
				p.Cfg.UnholdProduction)
		case p.Cfg.UnholdProduction != tag:
			p.logf("%s is green on staging but the unhold line names %s; hold from %s stays",
				tag, p.Cfg.UnholdProduction, p.State.HoldTag)
		case p.State.HoldTag != "" && !newerTag(tag, p.State.HoldTag):
			p.logf("unhold line names %s, not newer than the broken release %s; hold stays",
				tag, p.State.HoldTag)
		default:
			p.logf("production hold from %s lifted by reviewed unhold line for %s, green on staging",
				p.State.HoldTag, tag)
			p.State.ProductionHold = false
			p.State.HoldTag = ""
			p.State.UnholdConsumed = tag
			if err := p.save(); err != nil {
				return err
			}
		}
	}

	if phase != PhaseProdPending && phase != PhaseProdHold {
		p.setPhase(tag, PhaseProdPending, "")
	}

	// --- the production gates ---
	if p.Cfg.HoldProduction {
		p.setPhase(tag, PhaseProdHold, "waiting for the first-deploy approval")
		p.logf("%s waits behind the config's first-deploy hold", tag)
		return nil
	}
	if p.State.ProductionHold {
		if st := p.State.Get(tag); st.Phase != PhaseProdHold {
			p.setPhase(tag, PhaseProdHold, "production promotions are on hold")
		}
		return nil
	}
	return p.promoteProduction(rel)
}

func (p *Promoter) staging(rel Release, phase string) error {
	tag := rel.Tag

	// Never trust a tag blindly: anyone with write access can push a v* tag
	// by hand and the release workflow will build it. Before anything is
	// promoted, the tag's commit must be on main with the required checks
	// green on it.
	sha, err := p.GH.TagCommit(tag)
	if err != nil {
		return fmt.Errorf("resolve tag %s: %w", tag, err)
	}
	rel.Sha = sha
	onMain, err := p.GH.CommitIsOnMain(sha)
	if err != nil {
		return fmt.Errorf("is %s on main: %w", sha, err)
	}
	if !onMain {
		return p.stop(rel, "not_on_main", fmt.Sprintf("%s's commit %s is not on main", tag, sha))
	}
	if err := p.GH.WaitChecksGreen(sha, p.Cfg.MRTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.stop(rel, "checks_red", err.Error())
	}
	// The release page appears before the images are built; wait for the
	// release workflow's run on the tag to have succeeded.
	if err := p.GH.WaitReleaseRun(tag, p.Cfg.ReleaseRunTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.stop(rel, "release_run_not_done", err.Error())
	}

	// --- staging merge request, idempotent ---
	mr, created, err := p.ensureMR("staging", tag, p.Cfg.StagingNamespace)
	if err != nil {
		return err
	}
	if created {
		p.logf("opened staging MR !%d for %s", mr.IID, tag)
	}
	if mr.State != "merged" {
		if err := p.waitMR(mr, p.Cfg.MRTimeout); err != nil {
			return p.stop(rel, "staging_mr_not_merged", err.Error())
		}
	}

	// --- wait for staging to run the new version ---
	if _, err := p.Staging.WaitVersion(tag, p.Cfg.HealthTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.stop(rel, "staging_never_up", err.Error())
	}
	if phase != PhaseStagingUp {
		p.setPhase(tag, PhaseStagingUp, "")
	}

	// --- the staging suite. Runs once per release; a restart before it
	// passed runs it, a restart after does not. ---
	if err := p.Suite.Run(tag, baseURL(p.Cfg.StagingHealthURL)); err != nil {
		return p.stop(rel, "suite_failed", err.Error())
	}
	p.GH.PostStatus(rel.Sha, "alcove-promoter/staging", "success",
		"staging green on "+trimV(tag))
	p.setPhase(tag, PhaseStagingGreen, "")
	return nil
}

func (p *Promoter) promoteProduction(rel Release) error {
	tag := rel.Tag
	mr, created, err := p.ensureMR("production", tag, p.Cfg.ProductionNamespace)
	if err != nil {
		return err
	}
	if created {
		p.logf("opened production MR !%d for %s", mr.IID, tag)
	}
	if mr.State != "merged" {
		if err := p.waitMR(mr, p.Cfg.MRTimeout); err != nil {
			return p.holdProduction(rel, "prod_mr_not_merged", err.Error())
		}
	}
	if _, err := p.Production.WaitVersion(tag, p.Cfg.HealthTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.holdProduction(rel, "prod_unhealthy", err.Error())
	}
	p.GH.PostStatus(rel.Sha, "alcove-promoter/production", "success",
		"production green on "+trimV(tag))
	return p.setPhase(tag, PhaseDone, "")
}

// waitMR polls until the merge request merges or the timeout runs out.
func (p *Promoter) waitMR(mr *mrInfo, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if mr.State == "merged" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("merge request !%d still %s after %s", mr.IID, mr.State, timeout)
		}
		time.Sleep(p.Cfg.MRPollInterval)
		next, err := p.GL.getMR(mr.IID)
		if err != nil {
			p.logf("poll MR !%d: %v", mr.IID, err)
			continue
		}
		mr.State = next.State
	}
}

// ensureMR finds the target's merge request by its exact title, or creates
// it: branch on the fork from the current upstream commit, bump the deploy
// file, open the merge request, /lgtm it. The self-service merge bot lands
// it; the promoter never merges. A found merge request is trusted only
// after its author, branch and changed file are verified, and its /lgtm is
// re-posted if a restart landed between the create and the note.
func (p *Promoter) ensureMR(target, tag, namespace string) (*mrInfo, bool, error) {
	title := "Promote " + tag + " to " + target
	branch := "alcove-" + tag + "-" + target
	if mr, err := p.GL.findMR(title); err != nil {
		return nil, false, err
	} else if mr != nil {
		if err := p.verifyMR(mr, branch, title); err != nil {
			return nil, false, err
		}
		ok, err := p.GL.hasLGTM(mr.IID)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			if err := p.GL.note(mr.IID, "/lgtm"); err != nil {
				return nil, false, err
			}
			p.logf("re-posted /lgtm on MR !%d after restart", mr.IID)
		}
		return mr, false, nil
	}

	raw, err := p.GL.rawFile(p.Cfg.UpstreamBranch, p.Cfg.DeployFile)
	if err != nil {
		return nil, false, err
	}
	edited, err := BumpDeployFile(raw, namespace, tag)
	if err != nil {
		return nil, false, err
	}
	if p.GL.DryRun {
		p.logf("DRY: deploy file write for %s, diff:\n%s", target, lineDiff(raw, edited))
	}
	// Branch from what upstream points at now, not from the fork's own
	// branch: forks lag, and a lagging base would leak reversions into
	// the merge request.
	ref, err := p.GL.upstreamBranchSHA()
	if err != nil {
		return nil, false, err
	}
	if err := p.GL.ensureBranch(branch, ref); err != nil {
		return nil, false, err
	}
	if err := p.GL.commitFile(branch, p.Cfg.DeployFile, edited, title); err != nil {
		return nil, false, err
	}
	mr, err := p.GL.createMR(title, branch)
	if err != nil {
		return nil, false, err
	}
	if err := p.GL.note(mr.IID, "/lgtm"); err != nil {
		return nil, false, err
	}
	return mr, true, nil
}

// verifyMR checks a merge request found by title before trusting it: same
// author as the promoter's own GitLab identity, the expected branch, and
// exactly the deploy file changed.
func (p *Promoter) verifyMR(mr *mrInfo, branch, title string) error {
	login, err := p.GL.botLogin()
	if err != nil {
		return err
	}
	if mr.Author != login {
		return fmt.Errorf("MR !%d titled %q is authored by %q, not the promoter (%s)",
			mr.IID, title, mr.Author, login)
	}
	if mr.SourceBranch != branch {
		return fmt.Errorf("MR !%d titled %q is on branch %q, expected %q",
			mr.IID, title, mr.SourceBranch, branch)
	}
	changes, err := p.GL.mrChanges(mr.IID)
	if err != nil {
		return err
	}
	if len(changes) != 1 || changes[0] != p.Cfg.DeployFile {
		return fmt.Errorf("MR !%d titled %q changes %v, expected only %s",
			mr.IID, title, changes, p.Cfg.DeployFile)
	}
	return nil
}

// Rehearse runs the whole promotion pass for the newest release with every
// write turned into a print: it reads the real GitHub, GitLab, health
// endpoints and deploy file, and reports exactly what it would write. It
// must pass on the pod for the current release before the promoter is
// allowed to write anything for real. State changes go to a scratch file,
// never to the real one, and no wake is ever owed.
func (p *Promoter) Rehearse() error {
	p.GH.DryRun = true
	p.GL.DryRun = true

	rels, err := p.GH.ListReleases()
	if err != nil {
		return fmt.Errorf("list releases: %w", err)
	}
	if len(rels) == 0 {
		return fmt.Errorf("no releases found")
	}
	rel := rels[0]
	p.logf("rehearsing the promotion of %s with every write printed and none performed", rel.Tag)

	// Scratch state: the real file is never touched, and the release is run
	// from the top so every step is exercised.
	p.StatePath = p.StatePath + ".rehearse"
	p.State.Set(rel.Tag, ReleaseState{})
	p.State.WakeOwed = nil
	p.State.ProductionHold = false
	p.State.HoldTag = ""

	if err := p.process(rel, PhaseNew); err != nil {
		return err
	}
	if ph := p.State.Get(rel.Tag).Phase; ph != PhaseDone {
		return fmt.Errorf("rehearsal stopped at phase %q (note %q)",
			ph, p.State.Get(rel.Tag).Note)
	}
	return os.Remove(p.StatePath)
}

// lineDiff renders changed lines between two texts as a minus/plus diff.
func lineDiff(oldText, newText string) string {
	var out []string
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")
	for i := 0; i < len(oldLines) || i < len(newLines); i++ {
		switch {
		case i >= len(oldLines):
			out = append(out, "+ "+newLines[i])
		case i >= len(newLines):
			out = append(out, "- "+oldLines[i])
		case oldLines[i] != newLines[i]:
			out = append(out, "- "+oldLines[i], "+ "+newLines[i])
		}
	}
	return strings.Join(out, "\n")
}
