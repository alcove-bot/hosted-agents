package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"time"
)

// The promoter: a small ordinary program with no model in it. It watches the
// product repo's releases, promotes each one to staging, runs the staging
// suite, and only on green promotes to production. Failures stop the release
// and post a machine-formatted commit status that wakes alcove-dev; the
// promoter never rolls anything back and never reads statuses as input.
//
// Credentials arrive as environment variables (GITLAB_TOKEN, GH_TOKEN) from
// single-key Secret mounts; nothing else is standing.

func main() {
	config := flag.String("config", "/etc/promoter/config.yaml", "path to the config file")
	once := flag.Bool("once", false, "process the latest release once and exit")
	rehearse := flag.Bool("rehearse", false,
		"do every read against the real endpoints and print every write (with the deploy file diff) without performing any; exits 0 only if the whole pass succeeds")
	flag.Parse()

	cfg, err := LoadConfig(*config)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	st, err := LoadState(cfg.StateFile)
	if err != nil {
		log.Fatalf("state: %v", err)
	}

	p := &Promoter{
		Cfg: cfg,
		GH: &GitHubClient{
			API:   cfg.GitHubAPI,
			Repo:  cfg.GitHubRepo,
			Token: os.Getenv("GH_TOKEN"),
			Logf:  log.Printf,
		},
		GL: &GitLabClient{
			API:            cfg.GitLabAPI,
			Upstream:       cfg.UpstreamProject,
			Fork:           cfg.ForkProject,
			UpstreamBranch: cfg.UpstreamBranch,
			DeployFile:     cfg.DeployFile,
			Token:          os.Getenv("GITLAB_TOKEN"),
			Logf:           log.Printf,
		},
		Staging:    &HealthPoller{URL: cfg.StagingHealthURL, Logf: log.Printf},
		Production: &HealthPoller{URL: cfg.ProductionHealthURL, Logf: log.Printf},
		Suite: SuiteRunner{
			RepoURL: fmt.Sprintf("https://github.com/%s.git", cfg.GitHubRepo),
			Command: cfg.SuiteCommand,
			Timeout: 30 * time.Minute,
		},
		State:     &st,
		StatePath: cfg.StateFile,
		Logf:      log.Printf,
	}

	if *rehearse {
		if err := p.Rehearse(); err != nil {
			log.Fatalf("rehearsal: %v", err)
		}
		log.Printf("rehearsal passed: every read answered and every write printed above; the promoter may write for real")
		return
	}

	if *once {
		if err := p.Tick(); err != nil {
			log.Fatalf("tick: %v", err)
		}
		return
	}
	for {
		if err := p.Tick(); err != nil {
			log.Printf("tick: %v", err)
		}
		time.Sleep(cfg.PollInterval)
	}
}
