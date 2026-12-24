package main

import (
	"fmt"
	"time"
)

// Promoter drives one release at a time through the promotion flow. Every
// step is idempotent: merge requests are found by title before being
// created, health is re-polled, and the staging suite runs again after any
// restart, so a restart never promotes twice and never skips the tests.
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

// Tick processes the latest release if it still needs work.
func (p *Promoter) Tick() error {
	rel, err := p.GH.LatestRelease()
	if err != nil {
		return fmt.Errorf("latest release: %w", err)
	}
	st := p.State.Get(rel.Tag)
	if st.Phase == PhaseDone || st.Phase == PhaseStopped {
		return nil
	}
	return p.process(rel, st.Phase)
}

func (p *Promoter) setPhase(tag, phase, note string) error {
	p.State.Set(tag, ReleaseState{Phase: phase, Note: note})
	return p.save()
}

// stop ends a release for good and wakes alcove-dev: a machine-formatted
// commit status on the release commit. Statuses are one-way signals; the
// promoter never reads them as input.
func (p *Promoter) stop(rel Release, reason string) error {
	if err := p.setPhase(rel.Tag, PhaseStopped, reason); err != nil {
		return err
	}
	p.GH.PostStatus(rel.Sha, "alcove-promoter/staging", "failure", "staging failed")
	return p.GH.PostStatus(rel.Sha, "alcove-promoter/wake", "failure",
		"PROMOTER stopped: "+reason)
}

func (p *Promoter) process(rel Release, phase string) error {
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
		return p.stop(rel, fmt.Sprintf("%s's commit %s is not on main; refusing to promote", tag, sha))
	}
	if err := p.GH.WaitChecksGreen(sha, p.Cfg.MRTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.stop(rel, err.Error())
	}

	// --- staging merge request, idempotent ---
	mr, created, err := p.ensureMR("staging", tag, p.Cfg.StagingNamespace)
	if err != nil {
		return err
	}
	if created {
		p.logf("opened staging MR !%d for %s", mr.IID, tag)
		p.setPhase(tag, PhaseStagingMR, "")
	}
	if mr.State != "merged" {
		if err := p.waitMR(mr, p.Cfg.MRTimeout); err != nil {
			return p.stop(rel, fmt.Sprintf("staging MR for %s did not merge: %v", tag, err))
		}
	}

	// --- wait for staging to run the new version ---
	if _, err := p.Staging.WaitVersion(tag, p.Cfg.HealthTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.stop(rel, fmt.Sprintf("staging never came up on %s: %v", tag, err))
	}
	p.setPhase(tag, PhaseStagingUp, "")

	// --- the staging suite. Runs again after every restart. ---
	if err := p.Suite.Run(tag, p.Cfg.StagingHealthURL); err != nil {
		return p.stop(rel, fmt.Sprintf("staging tests failed on %s: %v", tag, err))
	}
	p.GH.PostStatus(rel.Sha, "alcove-promoter/staging", "success",
		"staging green on "+trimV(tag))

	// A production hold set by a failure never lifts by itself: staging was
	// green for the release that broke production too. It lifts only by the
	// reviewed one-line pull request (unhold_production: <tag>), and only
	// once that named release is green on staging.
	if p.State.ProductionHold && p.Cfg.UnholdProduction != "" {
		if p.Cfg.UnholdProduction == tag {
			p.logf("production hold from %s lifted by reviewed unhold line for %s, green on staging",
				p.State.HoldTag, tag)
			p.State.ProductionHold = false
			p.State.HoldTag = ""
			if err := p.save(); err != nil {
				return err
			}
		} else {
			p.logf("%s is green on staging but the unhold line names %s; hold from %s stays",
				tag, p.Cfg.UnholdProduction, p.State.HoldTag)
		}
	}

	p.setPhase(tag, PhaseProdPending, "")

	// --- the production gates ---
	if p.Cfg.HoldProduction {
		p.setPhase(tag, PhaseProdHold, "waiting for the first-deploy approval")
		p.logf("%s waits behind the config's first-deploy hold", tag)
		return nil
	}
	if p.State.ProductionHold {
		p.setPhase(tag, PhaseProdHold, "production promotions are on hold")
		return nil
	}
	return p.promoteProduction(rel)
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
			return p.holdProduction(rel, fmt.Sprintf("production MR for %s did not merge: %v", tag, err))
		}
	}
	if _, err := p.Production.WaitVersion(tag, p.Cfg.HealthTimeout, p.Cfg.HealthPollInterval); err != nil {
		return p.holdProduction(rel, fmt.Sprintf("production unhealthy after %s: %v", tag, err))
	}
	p.GH.PostStatus(rel.Sha, "alcove-promoter/production", "success",
		"production green on "+trimV(tag))
	return p.setPhase(tag, PhaseDone, "")
}

// holdProduction puts production promotions on hold and wakes alcove-dev.
// Staging keeps running new releases; nothing is rolled back.
func (p *Promoter) holdProduction(rel Release, reason string) error {
	p.State.ProductionHold = true
	p.State.HoldTag = rel.Tag
	if err := p.save(); err != nil {
		return err
	}
	p.setPhase(rel.Tag, PhaseProdHold, reason)
	return p.GH.PostStatus(rel.Sha, "alcove-promoter/wake", "failure",
		"PROMOTER production hold: "+reason)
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
// it: branch on the fork, bump the deploy file, open the merge request,
// /lgtm it. The self-service merge bot lands it; the promoter never merges.
func (p *Promoter) ensureMR(target, tag, namespace string) (*mrInfo, bool, error) {
	title := "Promote " + tag + " to " + target
	if mr, err := p.GL.findMR(title); err != nil {
		return nil, false, err
	} else if mr != nil {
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
	branch := "alcove-" + tag + "-" + target
	if err := p.GL.ensureBranch(branch); err != nil {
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
