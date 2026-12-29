package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- the split config loader ---

const envConfigPublic = `github_repo: alcove-ai/alcove
gitlab_api: https://gitlab.example/api/v4
upstream_project: service/app-interface
fork_project: hosted-pulp/app-interface
deploy_file: data/services/pulp/deploy-alcove.yml
suite_command: ./staging-tests/run.sh
state_file: /var/lib/promoter/state.json
start_after: v0.63.5
hold_production: true
`

const envConfigInternal = `staging_namespace: pulp-stage.example-a.yml
production_namespace: pulp-stage.example-b.yml
staging_health_url: https://stage.example/api/v1/health
production_health_url: https://prod.example/api/v1/health
`

func TestLoadEnvConfig(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HoldProduction || cfg.StartAfter != "v0.63.5" {
		t.Fatalf("public part wrong: %+v", cfg)
	}
	if cfg.StagingNamespace != "pulp-stage.example-a.yml" ||
		cfg.ProductionHealthURL != "https://prod.example/api/v1/health" {
		t.Fatalf("internal part wrong: %+v", cfg)
	}
}

// One of the four install keys in the public part: refused, because the
// public part is reviewed and the internal part is not, and the split must
// stay exactly that.
func TestLoadEnvConfigRefusesInternalKeyInPublic(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"staging_namespace: pulp-stage.example-a.yml\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "staging_namespace") {
		t.Fatalf("the public part must refuse staging_namespace: %v", err)
	}
}

// Anything but the four install keys in the internal part: refused, so the
// unreviewed part can never quietly grow a hold or start_after line.
func TestLoadEnvConfigRefusesPublicKeyInInternal(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+"hold_production: false\n")
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "hold_production") {
		t.Fatalf("the internal part must refuse hold_production: %v", err)
	}
}

func TestLoadEnvConfigMissingKey(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", strings.Replace(envConfigInternal, "production_health_url: https://prod.example/api/v1/health\n", "", 1))
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "production_health_url") {
		t.Fatalf("a missing internal key must fail: %v", err)
	}
}

func TestLoadEnvConfigNothingSet(t *testing.T) {
	_, err := LoadEnvConfig()
	if err == nil {
		t.Fatal("no environment at all must fail, not fall back to defaults")
	}
}

// --- the rehearsal waits for SIGTERM ---

func TestRehearseAndWaitPassesThenWaitsForSignal(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	done := make(chan struct{})
	go func() {
		rehearseAndWait(nil, logf)
		close(done)
	}()
	waitForLine(t, &lines, "REHEARSAL PASSED")
	select {
	case <-done:
		t.Fatal("rehearseAndWait returned without a signal")
	case <-time.After(50 * time.Millisecond):
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SIGTERM did not end the wait")
	}
}

func TestRehearseAndWaitFailsThenWaitsForSignal(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	done := make(chan struct{})
	go func() {
		rehearseAndWait(fmt.Errorf("staging health never answered"), logf)
		close(done)
	}()
	waitForLine(t, &lines, "REHEARSAL FAILED")
	if !strings.Contains(lines[0], "staging health never answered") {
		t.Fatalf("the verdict must say why it failed: %q", lines[0])
	}
	select {
	case <-done:
		t.Fatal("rehearseAndWait returned without a signal")
	case <-time.After(50 * time.Millisecond):
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SIGTERM did not end the wait")
	}
}

func waitForLine(t *testing.T, lines *[]string, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		if len(*lines) > 0 {
			if !strings.Contains((*lines)[0], want) {
				t.Fatalf("wrong verdict line: %q", (*lines)[0])
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("the verdict line never printed")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// --- the non-dumpable process ---

// The child re-runs this test binary and tries to read its parent's
// environment through the proc filesystem; with the parent non-dumpable
// that must fail even though both run as the same user.
func TestNonDumpableHidesEnvironment(t *testing.T) {
	if os.Getenv("GO_PROMOTER_CHILD") == "1" {
		childReadEnvironment(t)
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads any process environment regardless of the flag")
	}
	if err := makeNonDumpable(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestNonDumpableHidesEnvironment", "-test.v")
	cmd.Env = append(os.Environ(), "GO_PROMOTER_CHILD=1", "GO_PROMOTER_CANARY=secret-canary")
	out, err := cmd.CombinedOutput()
	// The child exits 3 when it managed to read, 0 when denied.
	if err != nil {
		t.Fatalf("the child read the parent environment: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "denied") {
		t.Fatalf("the child failed for another reason: %s", out)
	}
}

func childReadEnvironment(t *testing.T) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(os.Getppid()) + "/environ")
	if err == nil {
		fmt.Printf("child read %d bytes, canary present: %v\n", len(data), strings.Contains(string(data), "secret-canary"))
		os.Exit(3)
	}
	fmt.Printf("denied: %v\n", err)
	os.Exit(0)
}

// --- the deployment manifest runs in write mode ---

// checkWriteMode reads a deployment manifest the way a strict reader would:
// comments are ignored, there must be exactly one args line in the whole file
// (a second container with its own arguments makes two), and it must be
// exactly the real-write mode.
func checkWriteMode(data string) error {
	var args []string
	for _, line := range strings.Split(data, "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "args:") {
			args = append(args, strings.TrimSpace(strings.TrimPrefix(line, "args:")))
		}
	}
	if len(args) != 1 {
		return fmt.Errorf("expected exactly one args line in the manifest, found %d", len(args))
	}
	if args[0] != `["-write"]` {
		return fmt.Errorf("the manifest args must be exactly [\"-write\"], got %s", args[0])
	}
	return nil
}

// The manifest test is the guarantee that the running deployment is in write
// mode: the promoter's own tests run whenever either its code or its manifest
// changes, and the promoter refuses to start without an explicit mode, so any
// switch (back to rehearsal, to -write -once, or a stray flag) means visibly
// changing the manifest argument and this test in one reviewed pull request.
func TestDeploymentManifestWriteMode(t *testing.T) {
	const manifest = "../../../deploy/buzz-agents/alcove-promoter-deployment.yaml"
	data, err := os.ReadFile(manifest)
	if err != nil {
		// The manifest is in the repo now, so a missing or moved file is a
		// failure, never a silent skip: this test is what holds the running
		// deployment to write mode.
		t.Fatalf("read %s: %v", manifest, err)
	}
	if err := checkWriteMode(string(data)); err != nil {
		t.Fatal(err)
	}
}

func TestCheckWriteMode(t *testing.T) {
	const base = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: alcove-promoter
spec:
  template:
    spec:
      containers:
      - name: promoter
        image: ghcr.io/pulp/alcove-promoter:dev@sha256:abc
%s
`
	cases := []struct {
		name    string
		args    string
		wantErr string
	}{
		{"write", `        args: ["-write"]`, ""},
		{"line removed", "", "found 0"},
		{"only in a comment", "        # the promoter runs args: [\"-write\"] for real", "found 0"},
		{"rehearsal", `        args: ["-rehearse"]`, "exactly"},
		{"write once", `        args: ["-write", "-once"]`, "exactly"},
		{
			"second container",
			`        args: ["-write"]
      - name: sidecar
        image: ghcr.io/pulp/sidecar:dev
        args: ["-rehearse"]`,
			"found 2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkWriteMode(fmt.Sprintf(base, tc.args))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("this manifest must pass: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("this manifest must fail with %q: %v", tc.wantErr, err)
			}
		})
	}
}

// --- the staging suite's login and mode ---

// The four old keys alone start and run the promoter: the promoter version
// running before this one refuses any internal key it does not know, so the
// Vault entry keeps exactly these four until this version is live. In that
// state the login is empty and the suite reports its work checks as not run.
func TestLoadEnvConfigFourOldKeysRunThePromoter(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteTestUser != "" || cfg.SuiteTestPass != "" {
		t.Fatalf("with only the four old keys the suite login must be empty, got %q/%q",
			cfg.SuiteTestUser, cfg.SuiteTestPass)
	}
	if cfg.SuiteMode != "report" {
		t.Fatalf("suite_mode must default to report, got %q", cfg.SuiteMode)
	}
}

// The seven internal keys load; the staging test login and the suite's
// GitLab project access token ride the same single-key Secret mount as
// the install keys.
func TestLoadEnvConfigAcceptsSuiteLogin(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+
		"suite_gitlab_url: https://gitlab.example\n"+
		"suite_gitlab_project: group/throwaway\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+
		"staging_test_username: suite\n"+
		"staging_test_password: s3cret\n"+
		"suite_gitlab_token: suite-test-token-fixture\n")
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteTestUser != "suite" || cfg.SuiteTestPass != "s3cret" {
		t.Fatalf("suite login wrong: %q/%q", cfg.SuiteTestUser, cfg.SuiteTestPass)
	}
	if cfg.SuiteGitlabURL != "https://gitlab.example" ||
		cfg.SuiteGitlabProject != "group/throwaway" ||
		cfg.SuiteGitlabToken != "suite-test-token-fixture" {
		t.Fatalf("gitlab settings wrong: %q %q %q",
			cfg.SuiteGitlabURL, cfg.SuiteGitlabProject, cfg.SuiteGitlabToken)
	}
	if cfg.SuiteMode != "report" {
		t.Fatalf("suite_mode must default to report, got %q", cfg.SuiteMode)
	}
}

// An eighth key in the internal part: refused. The internal part holds
// exactly the seven keys and can never quietly grow anything else.
func TestLoadEnvConfigRefusesEighthInternalKey(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+
		"staging_test_username: suite\n"+
		"staging_test_password: s3cret\n"+
		"suite_gitlab_token: suite-test-token-fixture\n"+
		"staging_test_token: nope\n")
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "staging_test_token") {
		t.Fatalf("the internal part must refuse an eighth key: %v", err)
	}
}

// The GitLab project access token is internal: a token never sits in a
// reviewed pull request. The URL and the project name an empty throwaway
// test project, so they live in the public part and are refused in the
// internal one.
func TestLoadEnvConfigGitlabKeyPartition(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"suite_gitlab_token: suite-test-token-fixture\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "suite_gitlab_token") {
		t.Fatalf("the public part must refuse the GitLab token: %v", err)
	}

	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+
		"suite_gitlab_url: https://gitlab.example\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_gitlab_url") {
		t.Fatalf("the internal part must refuse the public GitLab URL key: %v", err)
	}

	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+
		"suite_gitlab_project: group/throwaway\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_gitlab_project") {
		t.Fatalf("the internal part must refuse the public GitLab project key: %v", err)
	}
}

// The test login is internal, so the reviewed public part must refuse it:
// a password never sits in a pull request.
func TestLoadEnvConfigRefusesSuiteLoginInPublic(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"staging_test_password: s3cret\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	_, err := LoadEnvConfig()
	if err == nil || !strings.Contains(err.Error(), "staging_test_password") {
		t.Fatalf("the public part must refuse the test password: %v", err)
	}
}

// suite_mode lives in the reviewed public part, must validate, and must be
// refused in the internal part: flipping the work checks to decide is a
// reviewed pull request, never a Vault write.
func TestLoadEnvConfigSuiteMode(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"suite_mode: decide\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteMode != "decide" {
		t.Fatalf("suite_mode wrong: %q", cfg.SuiteMode)
	}

	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"suite_mode: banana\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_mode") {
		t.Fatalf("suite_mode must validate: %v", err)
	}

	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+"suite_mode: decide\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_mode") {
		t.Fatalf("the internal part must refuse suite_mode: %v", err)
	}
}

// The suite's fixture settings are public keys (public repo URLs, paths,
// timings): they load from the public part, validate their numbers, are
// refused in the internal part, and default so the suite keeps skipping
// the schedule checks while they are absent.
func TestLoadEnvConfigSuiteFixtureKeys(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+
		"suite_fixture_repo_url: https://github.com/alcove-ai/alcove\n"+
		"suite_fixture_repo_ref: staging-suite-fixture\n"+
		"suite_fixture_slot: 300\n"+
		"suite_fixture_timeout: 480\n"+
		"suite_judge_window: 7200\n"+
		"suite_state_file: /var/lib/promoter/suite-state.json\n"+
		"suite_timeout: 45m\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteFixtureRepoURL != "https://github.com/alcove-ai/alcove" ||
		cfg.SuiteFixtureRepoRef != "staging-suite-fixture" ||
		cfg.SuiteFixtureSlot != 300 || cfg.SuiteFixtureTimeout != 480 ||
		cfg.SuiteJudgeWindow != 7200 ||
		cfg.SuiteStateFile != "/var/lib/promoter/suite-state.json" ||
		cfg.SuiteTimeout != 45*time.Minute {
		t.Fatalf("fixture settings wrong: %+v", cfg)
	}

	// A bad number is a load error, not a silently-ignored line.
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"suite_fixture_slot: soon\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_fixture_slot") {
		t.Fatalf("suite_fixture_slot must validate: %v", err)
	}

	// Absent, everything stays unset and the suite skips the schedule
	// checks; suite_timeout defaults so a run is still bounded.
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	cfg, err = LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteFixtureRepoURL != "" || cfg.SuiteStateFile != "" || cfg.SuiteJudgeWindow != 0 {
		t.Fatalf("absent fixture settings must stay unset: %+v", cfg)
	}
	if cfg.SuiteTimeout != 30*time.Minute {
		t.Fatalf("suite_timeout must default to 30m, got %v", cfg.SuiteTimeout)
	}

	// The internal part refuses them like any other public key.
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+"suite_state_file: /tmp/x\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_state_file") {
		t.Fatalf("the internal part must refuse the fixture keys: %v", err)
	}
}

// The shakedown key: one public number, refused in the internal part, and
// a shakedown without the fixture settings it drives is a load error, not
// a shakedown that quietly skips everything it set out to prove.
func TestLoadEnvConfigShakedownSlots(t *testing.T) {
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+
		"suite_shakedown_slots: 20\n"+
		"suite_fixture_repo_url: https://github.com/alcove-ai/alcove\n"+
		"suite_fixture_slot: 300\n"+
		"suite_state_file: /var/lib/promoter/suite-state.json\n")
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal)
	cfg, err := LoadEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SuiteShakedownSlots != 20 {
		t.Fatalf("suite_shakedown_slots must parse, got %d", cfg.SuiteShakedownSlots)
	}

	// Without the fixture settings the shakedown could only ever skip.
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+"suite_shakedown_slots: 20\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_fixture_repo_url") {
		t.Fatalf("a shakedown without the fixture settings must not load: %v", err)
	}

	// A negative count is a load error too.
	t.Setenv("PROMOTER_CONFIG", envConfigPublic+
		"suite_shakedown_slots: -1\n"+
		"suite_fixture_repo_url: https://github.com/alcove-ai/alcove\n"+
		"suite_fixture_slot: 300\n"+
		"suite_state_file: /var/lib/promoter/suite-state.json\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_shakedown_slots") {
		t.Fatalf("a negative suite_shakedown_slots must not load: %v", err)
	}

	// The internal part refuses it like any other public key.
	t.Setenv("PROMOTER_CONFIG", envConfigPublic)
	t.Setenv("PROMOTER_INTERNAL", envConfigInternal+"suite_shakedown_slots: 20\n")
	if _, err := LoadEnvConfig(); err == nil || !strings.Contains(err.Error(), "suite_shakedown_slots") {
		t.Fatalf("the internal part must refuse the shakedown key: %v", err)
	}
}
