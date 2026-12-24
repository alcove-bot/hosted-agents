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
		},
		GL: &GitLabClient{
			API:            cfg.GitLabAPI,
			Upstream:       cfg.UpstreamProject,
			Fork:           cfg.ForkProject,
			UpstreamBranch: cfg.UpstreamBranch,
			DeployFile:     cfg.DeployFile,
			Token:          os.Getenv("GITLAB_TOKEN"),
		},
		Staging:    &HealthPoller{URL: cfg.StagingHealthURL},
		Production: &HealthPoller{URL: cfg.ProductionHealthURL},
		Suite: SuiteRunner{
			RepoURL: fmt.Sprintf("https://github.com/%s.git", cfg.GitHubRepo),
			Command: cfg.SuiteCommand,
			Timeout: 30 * time.Minute,
		},
		State:     &st,
		StatePath: cfg.StateFile,
		Logf:      log.Printf,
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
