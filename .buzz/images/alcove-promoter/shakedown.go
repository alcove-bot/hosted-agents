package main

import (
	"fmt"
	"strings"
	"time"
)

// The shakedown: while suite_shakedown_slots is set, the promoter runs the
// suite's schedule checks on its own, outside any release, against the
// version staging already has. Two runs in report mode with the shakedown's
// own state file: the first records the walk's baseline, the promoter then
// waits the configured slots plus the slack, and the second judges every
// slot between the two with the deploy time set to the first run. The
// result is logged and no release state is touched: a red shakedown is a
// finding for the pin decision, never a stopped release. While the key is
// set, release runs get no fixture settings, so the schedule checks keep
// skipping and releases keep flowing.

// shakedownSlackSec is the suite's dispatch slack: a healthy run is
// dispatched inside it, and a slot's count is final once its start plus the
// slack has passed (the suite's walk uses the same number as its default).
// The shakedown waits it beside the slots so every slot between the two
// runs has a final count when the second one starts.
const shakedownSlackSec = 150

// shakedownSleep is time.Sleep; the tests stub it, because the real wait
// is the whole shakedown long.
var shakedownSleep = time.Sleep

// shakedownStateFile keeps the shakedown's walk state apart from the
// release walk's own file: the shakedown must touch no release state, the
// suite's included.
func shakedownStateFile(suiteStateFile string) string {
	return suiteStateFile + ".shakedown"
}

// shakedownWaitSec is how long the promoter waits between the two runs:
// the slots to judge plus the slack.
func shakedownWaitSec(slots, slotSec int) int {
	return slots*slotSec + shakedownSlackSec
}

// shakedownJudgeWindowSec is the judge window the shakedown runs with: the
// whole wait plus room for the first run's own settling (its schedule
// checks take up to a slot plus a run timeout) and the second run's
// newest-slot finality, so the second run's window surely contains every
// slot between the two runs whatever else the config says.
func shakedownJudgeWindowSec(slots, slotSec, timeoutSec int) int {
	return shakedownWaitSec(slots, slotSec) + 2*(shakedownSlackSec+slotSec) + timeoutSec
}

// buildSuiteRunner assembles the release suite runner. While the shakedown
// key is set, release runs get no fixture settings — the schedule checks
// keep skipping and releases keep flowing — so the settings reach release
// runs only in the pin pull request that removes the key after a green
// shakedown.
func buildSuiteRunner(cfg Config) SuiteRunner {
	r := SuiteRunner{
		RepoURL:  fmt.Sprintf("https://github.com/%s.git", cfg.GitHubRepo),
		Command:  cfg.SuiteCommand,
		Timeout:  cfg.SuiteTimeout,
		Mode:     cfg.SuiteMode,
		TestUser: cfg.SuiteTestUser,
		TestPass: cfg.SuiteTestPass,
	}
	if cfg.SuiteShakedownSlots == 0 {
		r.FixtureRepoURL = cfg.SuiteFixtureRepoURL
		r.FixtureRepoRef = cfg.SuiteFixtureRepoRef
		r.FixtureSlot = cfg.SuiteFixtureSlot
		r.FixtureTimeout = cfg.SuiteFixtureTimeout
		r.JudgeWindow = cfg.SuiteJudgeWindow
		r.StateFile = cfg.SuiteStateFile
	}
	return r
}

// shakedownRunner builds the suite runner the shakedown runs with: report
// mode (a red check is logged, never a decision), the fixture settings
// from the config, the shakedown's own state file, and a judge window that
// covers its whole wait.
func (p *Promoter) shakedownRunner() SuiteRunner {
	return SuiteRunner{
		RepoURL:        fmt.Sprintf("https://github.com/%s.git", p.Cfg.GitHubRepo),
		Command:        p.Cfg.SuiteCommand,
		Timeout:        p.Cfg.SuiteTimeout,
		Mode:           "report",
		TestUser:       p.Cfg.SuiteTestUser,
		TestPass:       p.Cfg.SuiteTestPass,
		FixtureRepoURL: p.Cfg.SuiteFixtureRepoURL,
		FixtureRepoRef: p.Cfg.SuiteFixtureRepoRef,
		FixtureSlot:    p.Cfg.SuiteFixtureSlot,
		FixtureTimeout: p.Cfg.SuiteFixtureTimeout,
		StateFile:      shakedownStateFile(p.Cfg.SuiteStateFile),
		JudgeWindow: shakedownJudgeWindowSec(p.Cfg.SuiteShakedownSlots,
			p.Cfg.SuiteFixtureSlot, int(p.Cfg.SuiteTimeout/time.Second)),
	}
}

// Shakedown runs the two suite runs. It is started in its own goroutine by
// main when suite_shakedown_slots is set, once per process, and runs
// beside the release loop. A restart mid-shakedown starts it over; the
// shakedown's state file persists, so the restarted first run continues
// the walk instead of resetting it.
func (p *Promoter) Shakedown() {
	slots := p.Cfg.SuiteShakedownSlots
	if slots <= 0 {
		return
	}
	// The version staging already has; the suite's own first check pins
	// it, so a release landing mid-shakedown fails the second run
	// honestly and the shakedown is simply run again against the new
	// version.
	var tag string
	for tag == "" {
		h, err := p.Staging.fetch()
		if err == nil && h.Status == "healthy" && h.DB && h.Version != "" {
			tag = "v" + strings.TrimPrefix(h.Version, "v")
			break
		}
		p.logf("shakedown: staging not healthy yet (%+v, %v); trying again in %s",
			h, err, p.Cfg.PollInterval)
		shakedownSleep(p.Cfg.PollInterval)
	}
	suite := p.ShakedownSuite
	if suite == nil {
		suite = p.shakedownRunner()
	}
	p.logf("shakedown: schedule checks against staging's own %s, report mode, state file %s",
		tag, shakedownStateFile(p.Cfg.SuiteStateFile))
	// The deploy time both runs judge against: the first run's start.
	deployedAt := time.Now()
	out, err := suite.Run(tag, baseURL(p.Cfg.StagingHealthURL), deployedAt)
	if strings.TrimSpace(out) != "" {
		p.logf("shakedown: first run output:\n%s", out)
	}
	if err != nil {
		p.logf("SHAKEDOWN FAILED: the first run against %s failed before any slot was judged: %v; no release was touched", tag, err)
		return
	}
	if line := reportLine(out); line != "" {
		p.logf("shakedown: first run: %s", line)
	}
	wait := time.Duration(shakedownWaitSec(slots, p.Cfg.SuiteFixtureSlot)) * time.Second
	p.logf("shakedown: waiting %s (%d slots plus the slack) before the second run", wait, slots)
	shakedownSleep(wait)
	out, err = suite.Run(tag, baseURL(p.Cfg.StagingHealthURL), deployedAt)
	if strings.TrimSpace(out) != "" {
		p.logf("shakedown: second run output:\n%s", out)
	}
	if err != nil {
		p.logf("SHAKEDOWN FAILED: the second run against %s failed: %v; no release was touched", tag, err)
		return
	}
	line := reportLine(out)
	if line == "" {
		p.logf("SHAKEDOWN FAILED: the second run against %s reported no summary line; no release was touched", tag)
		return
	}
	// Green is nothing failed and nothing skipped: a skipped schedule
	// check would also leave the count at zero failed, and a shakedown
	// that skipped what it set out to prove has not proven anything.
	if strings.Contains(line, " 0 failed, 0 skipped") {
		p.logf("SHAKEDOWN GREEN: %d slots judged on %s: %s; the pin pull request may remove suite_shakedown_slots and turn the real settings on",
			slots, tag, line)
		return
	}
	p.logf("SHAKEDOWN NOT GREEN: %s on %s; no release was touched", line, tag)
}
