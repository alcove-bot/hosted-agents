package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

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
}

// Run clones the tag and runs the suite. Exit 0 is pass; anything else,
// including a clone failure, is a failed suite.
func (s SuiteRunner) Run(tag, targetURL string) error {
	dir, err := os.MkdirTemp("", "alcove-suite-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	clone := exec.Command("git", "clone", "--quiet", "--depth", "1", "--branch", tag, s.RepoURL, dir)
	if out, err := clone.CombinedOutput(); err != nil {
		return fmt.Errorf("clone %s at %s: %v: %s", s.RepoURL, tag, err, out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Command)
	cmd.Dir = dir
	// The suite gets a minimal environment on purpose: this pod's tokens
	// (GITLAB_TOKEN, GH_TOKEN) must never reach the suite script. Only the
	// path, the home the tools need, and the suite's two variables pass.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"ALCOVE_TARGET_URL=" + targetURL,
		"ALCOVE_EXPECTED_VERSION=" + trimV(tag),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("staging suite failed: %v: %s", err, out)
	}
	return nil
}

func trimV(tag string) string {
	if len(tag) > 0 && tag[0] == 'v' {
		return tag[1:]
	}
	return tag
}

// Suite is one run of the staging suite against a target.
type Suite interface {
	Run(tag, targetURL string) error
}
