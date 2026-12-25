package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Release is the subset of the GitHub answer the promoter reads. Sha holds
// target_commitish, which is the text "main" on our releases (recorded from
// the live API); it is never used as a commit — TagCommit resolves the real
// one — and exists only so the JSON decodes.
type Release struct {
	Tag string `json:"tag_name"`
	Sha string `json:"target_commitish"`
	// Draft releases sit in /releases without a tag (a draft v0.39.2 leads
	// the live list today); they are not releases and are filtered out.
	Draft  bool `json:"draft"`
	Assets []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

type GitHubClient struct {
	API   string
	Repo  string
	Token string
	HTTP  *http.Client
	Logf  func(format string, args ...any)
	// DryRun makes every write (commit statuses) print instead of post.
	DryRun bool
}

func (g *GitHubClient) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (g *GitHubClient) logf(format string, args ...any) {
	if g.Logf != nil {
		g.Logf(format, args...)
	}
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

// ListReleases returns the non-draft releases, newest first, up to a page.
// The promoter processes them in version order, oldest unfinished first, so
// a green release waiting on production is never orphaned by a newer one.
func (g *GitHubClient) ListReleases() ([]Release, error) {
	var all []Release
	if _, err := g.getJSON("/repos/"+g.Repo+"/releases?per_page=50", &all); err != nil {
		return nil, err
	}
	var rels []Release
	for _, r := range all {
		if !r.Draft {
			rels = append(rels, r)
		}
	}
	return rels, nil
}

// PostStatus posts a commit status. Statuses are the wake signal and the
// human-readable verdict; the promoter itself never reads them as input.
// Descriptions are public: callers pass short fixed reason codes, never
// error detail (that goes in the pod log), and GitHub caps the field at
// 140 characters.
func (g *GitHubClient) PostStatus(sha, context, state, description string) error {
	if g.DryRun {
		g.logf("DRY: would post status %s %s on %s: %s", context, state, sha, description)
		return nil
	}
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
// In GitHub's compare base...head the base is the commit and head is main:
// a commit on main answers "identical" (it is main) or "ahead" (main has
// moved past it); "behind" and "diverged" mean the commit is not on main.
func (g *GitHubClient) CommitIsOnMain(sha string) (bool, error) {
	var cmp struct {
		Status string `json:"status"`
	}
	if _, err := g.getJSON("/repos/"+g.Repo+"/compare/"+sha+"...main", &cmp); err != nil {
		return false, err
	}
	return cmp.Status == "identical" || cmp.Status == "ahead", nil
}

// WaitChecksGreen blocks until every required check on the commit is green
// (only runs from the GitHub Actions app count, the newest run per name
// decides) or the timeout runs out. A cancelled run decides nothing: it is
// an operator action, not a verdict, so a cancelled re-run never hides an
// older success of the same check and never reads as red either — with
// only cancelled runs of a check, the wait runs to the deadline like a
// missing one. Transient HTTP failures are logged and retried like health
// polling; only a red completed check, or the deadline, ends the wait.
func (g *GitHubClient) WaitChecksGreen(sha string, timeout, poll time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var resp struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		if _, err := g.getJSON("/repos/"+g.Repo+"/commits/"+sha+"/check-runs?per_page=100", &resp); err != nil {
			g.logf("checks: %v", err)
			if time.Now().After(deadline) {
				return fmt.Errorf("timed out waiting for required checks on %s: %v", sha, err)
			}
			time.Sleep(poll)
			continue
		}
		byName := map[string]checkRun{}
		for _, r := range resp.CheckRuns {
			if r.App.ID != gitHubActionsAppID {
				continue
			}
			if r.Status == "completed" && r.Conclusion == "cancelled" {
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

// ReleaseRunStatus is what WaitReleaseRun needs to know about the release
// workflow's run for one tag.
const releaseWorkflowFile = "release.yml"

// WaitReleaseRun blocks until the release workflow has a successful run
// for the tag — the release page appears before the images are built, so
// promoting on the page alone can deploy tags the registry does not have
// yet. All runs of the workflow for the tag are read, not just the newest:
// a cancelled duplicate ahead of a still-running or already-successful run
// (a hand dispatch next to the tag push) must neither stop the release nor
// end the wait. Any successful run means the images exist; a run still
// queued or in progress is waited out; only when every run is completed
// and none succeeded is that definitive, and only a run that never appears
// at all, or never finishes, is slow. Transient HTTP failures are logged
// and retried.
func (g *GitHubClient) WaitReleaseRun(tag string, timeout, poll time.Duration) error {
	deadline := time.Now().Add(timeout)
	// The query parameter is `branch`: `head_branch` is silently ignored.
	path := "/repos/" + g.Repo + "/actions/workflows/" + releaseWorkflowFile +
		"/runs?per_page=100&branch=" + url.PathEscape(tag)
	seen := false
	for {
		var resp struct {
			WorkflowRuns []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"workflow_runs"`
		}
		if _, err := g.getJSON(path, &resp); err != nil {
			g.logf("release run: %v", err)
		} else {
			var pending, done []string
			for _, run := range resp.WorkflowRuns {
				seen = true
				switch {
				case run.Status != "completed":
					pending = append(pending, run.Status)
				case run.Conclusion == "success":
					return nil
				default:
					done = append(done, run.Conclusion)
				}
			}
			if len(resp.WorkflowRuns) > 0 && len(pending) == 0 {
				// Every run is completed and none succeeded: the tag will
				// never release.
				return fmt.Errorf("release run for %s completed with %s",
					tag, strings.Join(done, ", "))
			}
			if len(pending) > 0 {
				g.logf("release run for %s: %d running, %d finished unsuccessful",
					tag, len(pending), len(done))
			}
		}
		if time.Now().After(deadline) {
			// Slow, not failed: the run has not been dispatched yet (the
			// stranded-tag case) or is still building. The release keeps
			// its place; the caller nudges once and keeps waiting.
			if !seen {
				return fmt.Errorf("%w: no release workflow run for %s after %s", errSlow, tag, timeout)
			}
			return fmt.Errorf("%w: release run for %s still not done after %s", errSlow, tag, timeout)
		}
		time.Sleep(poll)
	}
}
