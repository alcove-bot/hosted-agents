package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scenarios Brian's Claude asked for, run against fakes: a failed test,
// a version that never comes up, an unhealthy production, a restart in the
// middle of a promotion, and two releases close together. A restart must
// never promote twice and never skip the tests.

func TestHappyPathPromotesToProduction(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseDone {
		t.Fatalf("want done, got %q (note %q)", ph, s.state.Get("v0.1.0").Note)
	}
	for _, title := range []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"} {
		if s.gl.mrByTitle(title) == nil {
			t.Fatalf("missing MR %q; have %v", title, s.gl.titles())
		}
	}
	// The staging and production deploy files carry the new version and ref.
	for branch, want := range map[string]string{
		"alcove-v0.1.0-staging":    "pulp-stage.a.yml",
		"alcove-v0.1.0-production": "pulp-stage.b.yml",
	} {
		section := sectionFor(s.gl.FileContents[branch], want)
		if !strings.Contains(section, "ref: v0.1.0") {
			t.Fatalf("%s: ref not pinned to the tag:\n%s", branch, section)
		}
		if strings.Contains(section, "0.0.9") {
			t.Fatalf("%s: old version still present:\n%s", branch, section)
		}
	}
}

func TestFailedSuiteStopsRelease(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging"}
	s.suite.Err = errors.New("health check failed")
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseStopped {
		t.Fatalf("want stopped, got %q", ph)
	}
	if s.gl.mrByTitle("Promote v0.1.0 to production") != nil {
		t.Fatal("a failed suite must never reach production")
	}
	// The wake status went out.
	found := false
	for _, st := range s.gh.statuses() {
		if strings.HasPrefix(st, "alcove-promoter/wake failure PROMOTER stopped:") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no wake status; got %v", s.gh.statuses())
	}
	// A stopped release is never retried.
	calls := s.suite.Calls
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if s.suite.Calls != calls {
		t.Fatal("stopped release was retried")
	}
}

func TestVersionNeverComesUpStopsRelease(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging"}
	// Staging keeps reporting an older version; the merge rolled out nothing.
	s.staging.set("0.0.9")
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	st := s.state.Get("v0.1.0")
	if st.Phase != PhaseStopped || !strings.Contains(st.Note, "staging never came up") {
		t.Fatalf("want stopped on staging never coming up, got %+v", st)
	}
	if s.suite.Calls != 0 {
		t.Fatal("suite ran although the version never came up")
	}
}

func TestUnhealthyProductionHolds(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	s.prod.setUnhealthy()
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	st := s.state.Get("v0.1.0")
	if st.Phase != PhaseProdHold {
		t.Fatalf("want prod_hold, got %+v", st)
	}
	if !s.state.ProductionHold || s.state.HoldTag != "v0.1.0" {
		t.Fatalf("production hold not recorded: %+v", s.state)
	}
	found := false
	for _, stat := range s.gh.statuses() {
		if strings.HasPrefix(stat, "alcove-promoter/wake failure PROMOTER production hold:") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no hold wake status; got %v", s.gh.statuses())
	}
}

func holdStack(t *testing.T) *stack {
	// v0.1.0 lands in production unhealthy: hold.
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	s.prod.setUnhealthy()
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if !s.state.ProductionHold {
		t.Fatal("want a production hold after the unhealthy deploy")
	}
	return s
}

func releaseGreenOnStaging(t *testing.T, s *stack) {
	s.gh.set("v0.1.1", "sha456")
	s.staging.set("0.1.1")
	s.prod.set("0.1.1")
	s.prod.Status = "healthy"
	s.prod.DB = true
	s.gl.MergeTitles = append(s.gl.MergeTitles, "Promote v0.1.1 to staging", "Promote v0.1.1 to production")
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
}

func TestHoldDoesNotLiftOnGreenStagingAlone(t *testing.T) {
	// Staging was green for the release that broke production too, so a
	// newer green release must not lift the hold by itself.
	s := holdStack(t)
	releaseGreenOnStaging(t, s)
	if !s.state.ProductionHold {
		t.Fatal("hold must stay when no unhold line exists")
	}
	if ph := s.phase("v0.1.1"); ph != PhaseProdHold {
		t.Fatalf("want v0.1.1 waiting on hold, got %q", ph)
	}
	// v0.1.0 stays where it stopped: nothing was rolled back.
	if ph := s.phase("v0.1.0"); ph != PhaseProdHold {
		t.Fatalf("v0.1.0 must stay on hold, got %q", ph)
	}
}

func TestHoldLiftedByReviewedUnholdLine(t *testing.T) {
	// The one-line pull request names v0.1.1; once v0.1.1 is green on
	// staging the hold lifts and it deploys.
	s := holdStack(t)
	s.cfg.UnholdProduction = "v0.1.1"
	s.reload() // the reviewed one-line pull request, loaded at restart
	releaseGreenOnStaging(t, s)
	if s.state.ProductionHold {
		t.Fatal("hold must lift once the named release passes staging")
	}
	if ph := s.phase("v0.1.1"); ph != PhaseDone {
		t.Fatalf("want v0.1.1 done, got %q (note %q)", ph, s.state.Get("v0.1.1").Note)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseProdHold {
		t.Fatalf("v0.1.0 must stay on hold, got %q", ph)
	}
}

func TestUnholdLineNamingAnotherTagDoesNotLift(t *testing.T) {
	s := holdStack(t)
	s.cfg.UnholdProduction = "v0.2.0"
	s.reload()
	releaseGreenOnStaging(t, s)
	if !s.state.ProductionHold {
		t.Fatal("hold must stay: the unhold line names a different release")
	}
	if ph := s.phase("v0.1.1"); ph != PhaseProdHold {
		t.Fatalf("want v0.1.1 waiting on hold, got %q", ph)
	}
}

func TestRestartMidPromotion(t *testing.T) {
	// Half a promotion on disk: the staging MR is merged, staging reports
	// the new version, and the pod dies before the suite runs.
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	s.gl.merge("Promote v0.1.0 to staging")
	s.state.Set("v0.1.0", ReleaseState{Phase: PhaseStagingUp})
	if err := s.state.Save(s.cfg.StateFile); err != nil {
		t.Fatal(err)
	}
	suiteCallsBeforeRestart := s.suite.Calls // a fresh fake, but keep the shape explicit

	// Restart: fresh promoter, same state file, same fakes.
	s.reload()
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}

	// The tests ran (never skipped), exactly once.
	if s.suite.Calls != suiteCallsBeforeRestart+1 {
		t.Fatalf("suite must run after restart, ran %d times", s.suite.Calls)
	}
	// The staging MR was found by title, not created again.
	stagingMRs := 0
	for _, title := range s.gl.titles() {
		if title == "Promote v0.1.0 to staging" {
			stagingMRs++
		}
	}
	if stagingMRs != 1 {
		t.Fatalf("staging MR must exist exactly once, have %v", s.gl.titles())
	}
	if ph := s.phase("v0.1.0"); ph != PhaseDone {
		t.Fatalf("want done after restart, got %q (note %q)", ph, s.state.Get("v0.1.0").Note)
	}

	// A second restart must not promote twice.
	prodMRs := 0
	for _, title := range s.gl.titles() {
		if title == "Promote v0.1.0 to production" {
			prodMRs++
		}
	}
	if prodMRs != 1 {
		t.Fatalf("production MR must exist exactly once, have %v", s.gl.titles())
	}
	s.reload()
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if s.suite.Calls != suiteCallsBeforeRestart+1 {
		t.Fatal("a done release must not re-run the suite")
	}
	for _, title := range s.gl.titles() {
		if strings.HasPrefix(title, "Promote v0.1.0 to") {
			if s.gl.mrByTitle(title) == nil {
				t.Fatal("impossible")
			}
		}
	}
}

func TestTwoReleasesCloseTogether(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseDone {
		t.Fatalf("v0.1.0 want done, got %q", ph)
	}

	// v0.1.1 lands while the promoter is idle between ticks.
	s.gh.set("v0.1.1", "sha456")
	s.staging.set("0.1.1")
	s.prod.set("0.1.1")
	s.gl.MergeTitles = append(s.gl.MergeTitles, "Promote v0.1.1 to staging", "Promote v0.1.1 to production")
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.1"); ph != PhaseDone {
		t.Fatalf("v0.1.1 want done, got %q (note %q)", ph, s.state.Get("v0.1.1").Note)
	}
	// Each release has exactly one staging and one production MR.
	for _, tag := range []string{"v0.1.0", "v0.1.1"} {
		for _, target := range []string{"staging", "production"} {
			n := 0
			for _, title := range s.gl.titles() {
				if title == "Promote "+tag+" to "+target {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%s %s MR: want exactly 1, have %v", tag, target, s.gl.titles())
			}
		}
	}
	// The suite ran against each release.
	if s.suite.Calls != 2 {
		t.Fatalf("suite must run per release, ran %d times", s.suite.Calls)
	}
}

func TestConfigHoldBlocksProduction(t *testing.T) {
	s := newStack(t, "v0.1.0", func(c *Config) { c.HoldProduction = true })
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging"}
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseProdHold {
		t.Fatalf("want prod_hold behind the config hold, got %q", ph)
	}
	if s.gl.mrByTitle("Promote v0.1.0 to production") != nil {
		t.Fatal("the config hold must keep production untouched")
	}
}

// --- the pre-promotion gate ---

func TestTagCommitNotOnMainStops(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gh.CompareStatus = "diverged"
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	st := s.state.Get("v0.1.0")
	if st.Phase != PhaseStopped || !strings.Contains(st.Note, "not on main") {
		t.Fatalf("want stopped for off-main tag, got %+v", st)
	}
	if len(s.gl.titles()) != 0 {
		t.Fatalf("an off-main tag must not open any MR, have %v", s.gl.titles())
	}
}

func TestChecksNotGreenOnTagStop(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gh.setChecks(t, "failure", "functional-tests-k8s")
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	st := s.state.Get("v0.1.0")
	if st.Phase != PhaseStopped || !strings.Contains(st.Note, "not green") {
		t.Fatalf("want stopped on red checks, got %+v", st)
	}
	if len(s.gl.titles()) != 0 {
		t.Fatalf("red checks must not open any MR, have %v", s.gl.titles())
	}
}

func TestAnnotatedTagResolvesToCommit(t *testing.T) {
	s := newStack(t, "v0.1.0", nil)
	s.gh.TagObjectType = "tag" // the ref points at a tag object, not a commit
	s.gl.MergeTitles = []string{"Promote v0.1.0 to staging", "Promote v0.1.0 to production"}
	if err := s.p.Tick(); err != nil {
		t.Fatal(err)
	}
	if ph := s.phase("v0.1.0"); ph != PhaseDone {
		t.Fatalf("annotated tag must resolve to its commit, got %q (note %q)",
			ph, s.state.Get("v0.1.0").Note)
	}
}

// --- the GitLab deploy-file bump ---

func TestBumpDeployFile(t *testing.T) {
	out, err := BumpDeployFile(deployFileSample, "pulp-stage.a.yml", "v0.2.3")
	if err != nil {
		t.Fatal(err)
	}
	a := sectionFor(out, "pulp-stage.a.yml")
	if !strings.Contains(a, "ref: v0.2.3") || strings.Contains(a, "0.0.9") {
		t.Fatalf("staging block not bumped:\n%s", a)
	}
	b := sectionFor(out, "pulp-stage.b.yml")
	if !strings.Contains(b, "ref: main") || !strings.Contains(b, "0.0.9") {
		t.Fatalf("production block must stay untouched:\n%s", b)
	}
}

func TestBumpDeployFileBadLayoutFails(t *testing.T) {
	if _, err := BumpDeployFile("ref: main\n", "pulp-stage.a.yml", "v0.2.3"); err == nil {
		t.Fatal("a deploy file without the expected edits must fail loudly")
	}
}

func sectionFor(content, namespace string) string {
	lines := strings.Split(content, "\n")
	var out []string
	in := false
	for _, ln := range lines {
		if strings.Contains(ln, "/namespaces/") {
			in = strings.HasSuffix(strings.TrimSpace(strings.Fields(ln)[len(strings.Fields(ln))-1]), "/namespaces/"+namespace)
			continue
		}
		if strings.TrimSpace(ln) == "" && !in {
			continue
		}
		if in {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// --- state file behavior ---

func TestStateSaveAtomicAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	st, _ := LoadState(path)
	st.Set("v1.0.0", ReleaseState{Phase: PhaseDone})
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}
	again, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Get("v1.0.0").Phase != PhaseDone {
		t.Fatalf("state did not round-trip: %+v", again)
	}
	if err := again.Save(filepath.Join(t.TempDir(), "missing", "state.json")); err != nil {
		t.Fatalf("save must create the directory: %v", err)
	}
}

func TestStateFormatExample(t *testing.T) {
	// The state file's shape is what a person debugging a stuck promoter
	// reads first; keep it readable.
	st, _ := LoadState(filepath.Join(t.TempDir(), "state.json"))
	st.Set("v0.1.0", ReleaseState{Phase: PhaseStopped, Note: "staging tests failed"})
	st.ProductionHold = true
	st.HoldTag = "v0.1.0"
	path := filepath.Join(t.TempDir(), "state.json")
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"stopped", "staging tests failed", "production_hold", "hold_tag"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("state file missing %q:\n%s", want, data)
		}
	}
	fmt.Println(string(data))
}
