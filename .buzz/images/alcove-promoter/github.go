package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Release struct {
	Tag    string `json:"tag_name"`
	Sha    string `json:"target_commitish"`
	Assets []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

type GitHubClient struct {
	API   string
	Repo  string
	Token string
	HTTP  *http.Client
}

func (g *GitHubClient) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// LatestRelease returns the newest non-draft release.
func (g *GitHubClient) LatestRelease() (Release, error) {
	var rel Release
	u := fmt.Sprintf("%s/repos/%s/releases/latest", g.API, g.Repo)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.client().Do(req)
	if err != nil {
		return rel, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return rel, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return rel, json.NewDecoder(resp.Body).Decode(&rel)
}

// PostStatus posts a commit status. Statuses are the wake signal and the
// human-readable verdict; the promoter itself never reads them as input.
func (g *GitHubClient) PostStatus(sha, context, state, description string) error {
	u := fmt.Sprintf("%s/repos/%s/statuses/%s", g.API, g.Repo, sha)
	body, _ := json.Marshal(map[string]string{
		"state":       state, // success, failure, error, pending
		"context":     context,
		"description": description,
	})
	req, _ := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("POST %s: %s", u, resp.Status)
	}
	return nil
}

// RequiredChecks mirrors the product repo's CI jobs. The promoter verifies
// them itself before promoting: anyone with write access can push a v* tag
// by hand, and the release workflow will build it.
var RequiredChecks = []string{
	"check",
	"functional-tests-podman",
	"functional-tests-k8s",
	"dev-container-tests",
}

const gitHubActionsAppID = 15368

type checkRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

func (g *GitHubClient) api(path string) string { return g.API + path }

// TagCommit resolves a release tag to the commit it points at, dereferencing
// annotated tags.
func (g *GitHubClient) TagCommit(tag string) (string, error) {
	var ref struct {
		Object struct {
			Sha  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	sha, err := g.getJSON("/repos/"+g.Repo+"/git/ref/tags/"+tag, &ref)
	if err != nil || sha != http.StatusOK {
		return "", err
	}
	if ref.Object.Type != "tag" {
		return ref.Object.Sha, nil
	}
	var obj struct {
		Object struct {
			Sha string `json:"sha"`
		} `json:"object"`
	}
	code, err := g.getJSON("/repos/"+g.Repo+"/git/tags/"+ref.Object.Sha, &obj)
	if err != nil || code != http.StatusOK {
		if err == nil {
			err = fmt.Errorf("git/tags: HTTP %d", code)
		}
		return "", err
	}
	return obj.Object.Sha, nil
}

// getJSON performs an authenticated GET and decodes the response.
func (g *GitHubClient) getJSON(path string, out any) (int, error) {
	req, _ := http.NewRequest(http.MethodGet, g.api(path), nil)
	req.Header.Set("Authorization", "Bearer "+g.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("GET %s: %s", path, resp.Status)
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
}

// CommitIsOnMain reports whether the commit is main or an ancestor of it.
func (g *GitHubClient) CommitIsOnMain(sha string) (bool, error) {
	var cmp struct {
		Status string `json:"status"`
	}
	if _, err := g.getJSON("/repos/"+g.Repo+"/compare/"+sha+"...main", &cmp); err != nil {
		return false, err
	}
	return cmp.Status == "identical" || cmp.Status == "behind", nil
}

// WaitChecksGreen blocks until every required check on the commit is green
// (only runs from the GitHub Actions app count, the newest run per name
// decides) or the timeout runs out.
func (g *GitHubClient) WaitChecksGreen(sha string, timeout, poll time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var resp struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		if _, err := g.getJSON("/repos/"+g.Repo+"/commits/"+sha+"/check-runs?per_page=100", &resp); err != nil {
			return err
		}
		byName := map[string]checkRun{}
		for _, r := range resp.CheckRuns {
			if r.App.ID != gitHubActionsAppID {
				continue
			}
			if prev, ok := byName[r.Name]; !ok || r.ID > prev.ID {
				byName[r.Name] = r
			}
		}
		var missing, pending, bad []string
		for _, name := range RequiredChecks {
			r, ok := byName[name]
			if !ok {
				missing = append(missing, name)
				continue
			}
			if r.Status != "completed" {
				pending = append(pending, name)
			} else if r.Conclusion != "success" {
				bad = append(bad, name+"("+r.Conclusion+")")
			}
		}
		if len(bad) > 0 {
			return fmt.Errorf("required checks not green on %s: %s", sha, strings.Join(bad, " "))
		}
		if len(pending) == 0 && len(missing) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for required checks on %s: %s %s", sha,
				strings.Join(missing, " "), strings.Join(pending, " "))
		}
		time.Sleep(poll)
	}
}
