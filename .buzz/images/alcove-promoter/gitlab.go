package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GitLabClient drives the app-interface fork path: branch on the fork, edit
// the deploy file, open a merge request upstream, /lgtm it, and let the
// self-service merge bot land it.
type GitLabClient struct {
	API            string // https://gitlab.example/api/v4
	Upstream       string // "service/app-interface"
	Fork           string // "fork/app-interface"
	UpstreamBranch string // "master"
	DeployFile     string // "data/services/pulp/deploy-alcove.yml"
	Token          string
	HTTP           *http.Client

	forkID int
}

func (g *GitLabClient) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (g *GitLabClient) do(method, path string, body any, out any) (int, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, g.API+path, rdr)
	req.Header.Set("PRIVATE-TOKEN", g.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func encPath(p string) string { return url.PathEscape(p) }

type mrInfo struct {
	IID          int    `json:"iid"`
	State        string `json:"state"`
	Title        string `json:"title"`
	SourceBranch string `json:"source_branch"`
}

// forkProjectID resolves the fork's numeric project id once.
func (g *GitLabClient) forkProjectID() (int, error) {
	if g.forkID != 0 {
		return g.forkID, nil
	}
	var proj struct {
		ID int `json:"id"`
	}
	code, err := g.do(http.MethodGet, "/projects/"+encPath(g.Fork), nil, &proj)
	if err != nil {
		return 0, err
	}
	if code != http.StatusOK {
		return 0, fmt.Errorf("fork project %s: HTTP %d", g.Fork, code)
	}
	g.forkID = proj.ID
	return g.forkID, nil
}

// findMR returns the merge request with exactly this title, if any.
func (g *GitLabClient) findMR(title string) (*mrInfo, error) {
	var mrs []mrInfo
	code, err := g.do(http.MethodGet,
		"/projects/"+encPath(g.Upstream)+"/merge_requests?search="+url.QueryEscape(title)+"&per_page=50",
		nil, &mrs)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("search MRs: HTTP %d", code)
	}
	for i := range mrs {
		if mrs[i].Title == title {
			return &mrs[i], nil
		}
	}
	return nil, nil
}

// rawFile reads a file from the upstream branch.
func (g *GitLabClient) rawFile(branch, path string) (string, error) {
	req, _ := http.NewRequest(http.MethodGet,
		fmt.Sprintf("%s/projects/%s/repository/files/%s/raw?ref=%s",
			g.API, encPath(g.Upstream), url.PathEscape(path), url.QueryEscape(branch)), nil)
	req.Header.Set("PRIVATE-TOKEN", g.Token)
	resp, err := g.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("raw %s@%s: HTTP %d", path, branch, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// ensureBranch creates the branch on the fork; an existing branch is fine.
func (g *GitLabClient) ensureBranch(branch string) error {
	code, err := g.do(http.MethodPost,
		fmt.Sprintf("/projects/%d/repository/branches?branch=%s&ref=%s",
			mustForkID(g), url.QueryEscape(branch), url.QueryEscape(g.UpstreamBranch)),
		nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusCreated && code != http.StatusBadRequest {
		return fmt.Errorf("create branch %s: HTTP %d", branch, code)
	}
	return nil
}

func mustForkID(g *GitLabClient) int {
	id, err := g.forkProjectID()
	if err != nil {
		return -1 // caller sees the HTTP error from the request
	}
	return id
}

// commitFile updates the file on the fork branch with a single commit.
func (g *GitLabClient) commitFile(branch, path, content, message string) error {
	id, err := g.forkProjectID()
	if err != nil {
		return err
	}
	payload := map[string]any{
		"branch":         branch,
		"commit_message": message,
		"actions": []map[string]string{{
			"action":    "update",
			"file_path": path,
			"content":   content,
		}},
	}
	code, err := g.do(http.MethodPost, fmt.Sprintf("/projects/%d/repository/commits", id), payload, nil)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("commit %s on %s: HTTP %d", path, branch, code)
	}
	return nil
}

// createMR opens a merge request from the fork branch into the upstream
// branch.
func (g *GitLabClient) createMR(title, branch string) (*mrInfo, error) {
	id, err := g.forkProjectID()
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"source_branch":        branch,
		"target_branch":        g.UpstreamBranch,
		"title":                title,
		"source_project_id":    id,
		"target_project_id":    g.Upstream,
		"remove_source_branch": true,
	}
	var mr mrInfo
	code, err := g.do(http.MethodPost,
		"/projects/"+encPath(g.Upstream)+"/merge_requests", payload, &mr)
	if err != nil {
		return nil, err
	}
	if code != http.StatusCreated && code != http.StatusOK {
		return nil, fmt.Errorf("create MR %s: HTTP %d", title, code)
	}
	return &mr, nil
}

// note posts a comment on the merge request, e.g. the /lgtm that the
// self-service merge path needs.
func (g *GitLabClient) note(iid int, body string) error {
	code, err := g.do(http.MethodPost,
		fmt.Sprintf("/projects/%s/merge_requests/%d/notes?body=%s",
			encPath(g.Upstream), iid, url.QueryEscape(body)), nil, nil)
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("note on MR !%d: HTTP %d", iid, code)
	}
	return nil
}

// getMR fetches one merge request's current state.
func (g *GitLabClient) getMR(iid int) (*mrInfo, error) {
	var mr mrInfo
	code, err := g.do(http.MethodGet,
		fmt.Sprintf("/projects/%s/merge_requests/%d", encPath(g.Upstream), iid), nil, &mr)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("get MR !%d: HTTP %d", iid, code)
	}
	return &mr, nil
}

// BumpDeployFile rewrites the given target's block in the deploy file: the
// three image values and the template ref, so the image tag and the template
// always travel together. Everything else is left untouched.
func BumpDeployFile(content, namespace, tag string) (string, error) {
	ver := strings.TrimPrefix(tag, "v")
	lines := strings.Split(content, "\n")
	inTarget := false
	changed := 0
	for i, ln := range lines {
		if fields := strings.Fields(ln); len(fields) > 0 && strings.Contains(fields[len(fields)-1], "/namespaces/") {
			inTarget = strings.HasSuffix(fields[len(fields)-1], "/namespaces/"+namespace)
			continue
		}
		if !inTarget {
			continue
		}
		trimmed := strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(trimmed, "ref:"):
			prefix, _, _ := strings.Cut(ln, "ref:")
			lines[i] = prefix + "ref: " + tag
			changed++
		case strings.HasPrefix(trimmed, "BRIDGE_IMAGE_TAG:"):
			prefix, _, _ := strings.Cut(ln, "BRIDGE_IMAGE_TAG:")
			lines[i] = prefix + fmt.Sprintf(" %q", ver)
			changed++
		case strings.HasPrefix(trimmed, "GATE_IMAGE:"):
			prefix, _, _ := strings.Cut(ln, "GATE_IMAGE:")
			lines[i] = prefix + fmt.Sprintf(" \"ghcr.io/alcove-ai/alcove-gate:%s\"", ver)
			changed++
		case strings.HasPrefix(trimmed, "SKIFF_IMAGE:"):
			prefix, _, _ := strings.Cut(ln, "SKIFF_IMAGE:")
			lines[i] = prefix + fmt.Sprintf(" \"ghcr.io/alcove-ai/alcove-skiff-base:%s\"", ver)
			changed++
		}
	}
	if changed != 4 {
		return "", fmt.Errorf("expected 4 edits in target %s, made %d: deploy file layout changed?", namespace, changed)
	}
	return strings.Join(lines, "\n"), nil
}
