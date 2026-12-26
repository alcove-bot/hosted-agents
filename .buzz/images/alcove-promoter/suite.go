package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// errSuiteMissing reports that the release tag predates the staging suite:
// the clone at that tag has no suite file to run. Only a rehearsal may
// assume its result; a real promotion still fails on it.
var errSuiteMissing = errors.New("tag predates the staging suite")

// SuiteRunner clones the product repo at the release tag and runs the
// staging suite from it. The suite decides pass or fail; the promoter never
// second-guesses it, and after a restart it runs the suite again.
type SuiteRunner struct {
	// RepoURL is the public clone URL of the product repo.
	RepoURL string
	// Command runs with cwd = the cloned repo, e.g. "./staging-tests/run.sh".
	Command string
	// TargetURL is passed to the suite as ALCOVE_TARGET_URL.
	TargetURL string
	// Timeout bounds one suite run.
	Timeout time.Duration
	// SuiteMode is passed as ALCOVE_SUITE_MODE: report (work checks only
	// report) or decide (they fail the suite). Flipping it is a reviewed
	// config change, not a secret write.
	Mode string
	// TestUser and TestPass are the ordinary staging test login, passed as
	// ALCOVE_STAGING_TEST_USERNAME/PASSWORD. The suite gets only these two
	// values: the runner's own tokens stay out of its environment below.
	TestUser string
	TestPass string
}

// Run clones the tag and runs the suite. Exit 0 is pass; anything else,
// including a clone failure, is a failed suite. It returns the suite's whole
// output (the suite masks its own credentials before printing) so the caller
// can log it and carry its REPORT summary into the staging status text.
func (s SuiteRunner) Run(tag, targetURL string) (string, error) {
	dir, err := os.MkdirTemp("", "alcove-suite-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)

	clone := exec.Command("git", "clone", "--quiet", "--depth", "1", "--branch", tag, s.RepoURL, dir)
	if out, err := clone.CombinedOutput(); err != nil {
		return "", fmt.Errorf("clone %s at %s: %v: %s", s.RepoURL, tag, err, out)
	}

	// A tag older than the suite directory has no file to run: report that
	// as errSuiteMissing instead of a bare exec failure, so the caller can
	// tell an old release from a broken suite.
	cmdPath := strings.Fields(s.Command)
	if len(cmdPath) == 0 {
		return "", fmt.Errorf("empty suite command")
	}
	if _, err := os.Stat(filepath.Join(dir, cmdPath[0])); err != nil {
		return "", fmt.Errorf("%w: %s has no %s", errSuiteMissing, tag, s.Command)
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Command)
	cmd.Dir = dir
	// The suite gets a minimal environment on purpose: this pod's tokens
	// (GITLAB_TOKEN, GH_TOKEN, the internal config) must never reach the
	// suite script. Only the path, the home the tools need, the suite's
	// own variables and the test login pass. The test login is an ordinary
	// non-admin staging user, and it is all the suite holds: the promoter
	// keeps its own identities to itself.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"ALCOVE_TARGET_URL=" + targetURL,
		"ALCOVE_EXPECTED_VERSION=" + trimV(tag),
		"ALCOVE_SUITE_MODE=" + s.Mode,
		"ALCOVE_STAGING_TEST_USERNAME=" + s.TestUser,
		"ALCOVE_STAGING_TEST_PASSWORD=" + s.TestPass,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("staging suite failed: %v: %s", err, out)
	}
	return string(out), nil
}

func trimV(tag string) string {
	if len(tag) > 0 && tag[0] == 'v' {
		return tag[1:]
	}
	return tag
}

// Suite is one run of the staging suite against a target. The returned
// string is the suite's output; the error decides the release.
type Suite interface {
	Run(tag, targetURL string) (string, error)
}
