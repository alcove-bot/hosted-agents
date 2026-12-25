package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The fakes are strict on purpose: they reject unknown parameters, wrong
// types and overlong texts, so a client change that would break against the
// real API fails in tests, not on the pod.
//
// The JSON shapes are recorded from the live APIs, not invented:
//   - GitHub /releases: tag_name, target_commitish "main", a draft entry
//     without a tag leading the list (v0.39.2 today);
//   - GitHub git/ref/tags: {"object": {"sha", "type": "commit"|"tag"}};
//   - GitLab merge_requests: the author is nested, {"author":
//     {"username": ...}} — there is no author_username field. Anything
//     internal (hosts, project paths, ids, account names) is stripped.

// --- fake GitHub ---

type fakeGH struct {
	mu  sync.Mutex
	srv *httptest.Server
	Tag string
	Sha string
	// The tag object's type: "commit" or an annotated "tag".
	TagObjectType string
	// Compare status for the tag's commit: "identical" or "ahead" mean on
	// main; anything else (behind, diverged) means off main.
	CompareStatus string
	// Check runs on the tag's commit. Defaults to all required checks green.
	Checks []checkRun
	// The release workflow's run for the tag: status and conclusion.
	ReleaseRunStatus     string
	ReleaseRunConclusion string
	// Per-tag overrides: a slow tag's run never finishes; a failed tag's
	// run completed with a failure.
	SlowRunTags   []string
	FailedRunTags []string
	// All releases, newest first; defaults to exactly one.
	Releases []Release
	// Statuses posted, one "context state description" per post.
	Statuses []string
	// SHAs statuses were posted to, in order.
	PostSHAs []string
	// FailStatuses: the next N status posts fail with 500 (then succeed).
	FailStatuses int
	// FailChecks: the next N check-runs reads fail with 500 (then succeed).
	FailChecks int
	// FailTagCommit: the next N tag resolution calls fail with 500.
	FailTagCommit int
}

func newFakeGH(t *testing.T, tag, sha string) *fakeGH {
	f := &fakeGH{
		Tag: tag, Sha: sha,
		TagObjectType:        "commit",
		CompareStatus:        "identical",
		ReleaseRunStatus:     "completed",
		ReleaseRunConclusion: "success",
		Releases:             []Release{{Tag: tag, Sha: "main"}},
	}
	var checks []checkRun
	for i, name := range RequiredChecks {
		var c checkRun
		c.ID = int64(100 + i)
		c.Name = name
		c.Status = "completed"
		c.Conclusion = "success"
		c.App.ID = gitHubActionsAppID
		checks = append(checks, c)
	}
	f.Checks = checks

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(401)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			json.NewEncoder(w).Encode(map[string]any{"tag_name": f.Tag, "target_commitish": f.Sha})
		case strings.HasSuffix(r.URL.Path, "/releases"):
			json.NewEncoder(w).Encode(f.Releases)
		case strings.Contains(r.URL.Path, "/git/ref/tags/"):
			if f.FailTagCommit > 0 {
				f.FailTagCommit--
				w.WriteHeader(500)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"object": map[string]any{"sha": f.Sha, "type": f.TagObjectType},
			})
		case strings.Contains(r.URL.Path, "/git/tags/"):
			json.NewEncoder(w).Encode(map[string]any{
				"object": map[string]any{"sha": f.Sha},
			})
		case strings.Contains(r.URL.Path, "/compare/"):
			json.NewEncoder(w).Encode(map[string]any{"status": f.CompareStatus})
		case strings.Contains(r.URL.Path, "/check-runs"):
			if f.FailChecks > 0 {
				f.FailChecks--
				w.WriteHeader(500)
				return
			}
			var runs []string
			for _, c := range f.Checks {
				runs = append(runs, fmt.Sprintf(
					`{"id":%d,"name":%q,"status":%q,"conclusion":%q,"app":{"id":%d}}`,
					c.ID, c.Name, c.Status, c.Conclusion, c.App.ID))
			}
			fmt.Fprintf(w, `{"check_runs":[%s]}`, strings.Join(runs, ","))
		case strings.Contains(r.URL.Path, "/actions/workflows/release.yml/runs"):
			if r.URL.Query().Get("branch") == "" {
				w.WriteHeader(400)
				fmt.Fprint(w, "branch query parameter required")
				return
			}
			status, conclusion := f.ReleaseRunStatus, f.ReleaseRunConclusion
			branch := r.URL.Query().Get("branch")
			if namesContain(f.SlowRunTags, branch) {
				status, conclusion = "in_progress", ""
			} else if namesContain(f.FailedRunTags, branch) {
				status, conclusion = "completed", "failure"
			}
			json.NewEncoder(w).Encode(map[string]any{
				"workflow_runs": []map[string]any{{
					"status": status, "conclusion": conclusion,
				}},
			})
		case strings.Contains(r.URL.Path, "/statuses/") && r.Method == http.MethodPost:
			if f.FailStatuses > 0 {
				f.FailStatuses--
				w.WriteHeader(500)
				return
			}
			var body struct{ State, Context, Description string }
			json.NewDecoder(r.Body).Decode(&body)
			switch {
			case body.State == "":
				w.WriteHeader(400)
				fmt.Fprint(w, "state required")
			case body.Context == "":
				w.WriteHeader(400)
				fmt.Fprint(w, "context required")
			case len(body.Description) > 140:
				w.WriteHeader(422)
				fmt.Fprint(w, "description over 140 characters")
			default:
				f.Statuses = append(f.Statuses, body.Context+" "+body.State+" "+body.Description)
				if i := strings.Index(r.URL.Path, "/statuses/"); i >= 0 {
					f.PostSHAs = append(f.PostSHAs, r.URL.Path[i+len("/statuses/"):])
				}
				w.WriteHeader(201)
			}
		default:
			w.WriteHeader(404)
		}
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGH) set(tag, sha string) {
	f.mu.Lock()
	f.Tag, f.Sha = tag, sha
	f.Releases = []Release{{Tag: tag, Sha: sha}}
	f.mu.Unlock()
}

// setChecks rewrites the check runs, all owned by the GitHub Actions app.
func (f *fakeGH) setChecks(t *testing.T, conclusion string, names ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Checks = nil
	for i, name := range RequiredChecks {
		concl := "success"
		if conclusion != "" && namesContain(names, name) {
			concl = conclusion
		}
		var c checkRun
		c.ID = int64(100 + i)
		c.Name = name
		c.Status = "completed"
		c.Conclusion = concl
		c.App.ID = gitHubActionsAppID
		f.Checks = append(f.Checks, c)
	}
}

func namesContain(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

func (f *fakeGH) statuses() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Statuses...)
}

func (f *fakeGH) client() *GitHubClient {
	return &GitHubClient{API: f.srv.URL, Repo: "o/r", Token: "t", HTTP: f.srv.Client()}
}

// --- fake GitLab ---

type glMR struct {
	IID          int
	Title        string
	State        string // opened, merged
	SourceBranch string
	Author       string
	// Files the MR changes; defaults to exactly the deploy file.
	Files []string
	// Notes on the MR, in order.
	Notes []string
}

type fakeGL struct {
	mu  sync.Mutex
	srv *httptest.Server
	MRs []*glMR
	// FileContents: branch -> committed deploy file content.
	FileContents map[string]string
	// Branches created on the fork: branch -> ref branched from.
	Branches map[string]string
	// MergeTitles instantly merges MRs with these titles when created.
	MergeTitles []string
	// RawFile is what the upstream serves for the deploy file.
	RawFile string
	// RawFiles, when set, is served per ref instead: what a branch name
	// and a pinned sha return can differ, as after a merge.
	RawFiles map[string]string
	// HeadSha is what the upstream branch points at; it moves when a
	// merge lands, mid-test.
	HeadSha string // "upsha" until a test moves it
	// ForkSha is what the fork's own master points at: months behind
	// upstream, like a real fork.
	ForkSha string // "forksha-old"
	// Forces records the force flag of each commit call, in order.
	Forces []bool
	// FailCommits: the next N fork commit calls fail with 500.
	FailCommits int
	// OnClose runs while the state_event handler holds the lock, right
	// after a merge request close: the moment a merge can land on the
	// upstream.
	OnClose func(f *fakeGL, iid int)
	nextIID int
	// FailCloses: the next N MR close requests fail with 500 (then succeed).
	FailCloses int
}

func newFakeGL(t *testing.T) *fakeGL {
	f := &fakeGL{
		FileContents: map[string]string{},
		Branches:     map[string]string{},
		RawFile:      deployFileSample,
		HeadSha:      "upsha",
		ForkSha:      "forksha-old",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		if r.Header.Get("PRIVATE-TOKEN") != "t" {
			w.WriteHeader(401)
			return
		}
		switch {
		// project ids: fork 7, upstream 11
		case path == "/projects/fork" && r.Method == "GET":
			fmt.Fprint(w, `{"id": 7}`)
		case path == "/projects/up/app" && r.Method == "GET":
			fmt.Fprint(w, `{"id": 11}`)
		case path == "/user" && r.Method == "GET":
			fmt.Fprint(w, `{"username": "bot"}`)
		// upstream MR list: by search text, or all open ones for the
		// branch check (state=opened, no search)
		case path == "/projects/up/app/merge_requests" && r.Method == "GET":
			q := r.URL.Query()
			var found []*glMR
			if q.Get("search") != "" {
				for _, mr := range f.MRs {
					if strings.Contains(mr.Title, q.Get("search")) {
						found = append(found, mr)
					}
				}
			} else {
				if q.Get("state") != "opened" {
					w.WriteHeader(400)
					fmt.Fprint(w, `{"message": "state or search query parameter required"}`)
					return
				}
				// like GitLab: source_branch filters server-side, so a
				// branch check never depends on paging through hundreds
				for _, mr := range f.MRs {
					if mr.State != "opened" {
						continue
					}
					if sb := q.Get("source_branch"); sb != "" && mr.SourceBranch != sb {
						continue
					}
					found = append(found, mr)
				}
			}
			out := "[]"
			if len(found) > 0 {
				out = fmt.Sprintf(`[{"iid":%d,"state":%q,"title":%q,"source_branch":%q,"author":{"username":%q}}]`,
					found[0].IID, found[0].State, found[0].Title, found[0].SourceBranch, found[0].Author)
			}
			fmt.Fprint(w, out)
		// MR create, on the fork's project
		case path == "/projects/7/merge_requests" && r.Method == "POST":
			var raw map[string]any
			json.NewDecoder(r.Body).Decode(&raw)
			for k := range raw {
				if k != "source_branch" && k != "target_branch" && k != "title" &&
					k != "target_project_id" && k != "remove_source_branch" {
					w.WriteHeader(400)
					fmt.Fprintf(w, "unknown parameter %q", k)
					return
				}
			}
			if id, ok := raw["target_project_id"].(float64); !ok || int(id) != 11 {
				w.WriteHeader(400)
				fmt.Fprint(w, "target_project_id must be the upstream's numeric id")
				return
			}
			if _, ok := raw["source_project_id"]; ok {
				w.WriteHeader(400)
				fmt.Fprint(w, "source_project_id is not a parameter")
				return
			}
			f.nextIID++
			for _, m := range f.MRs {
				if m.IID >= f.nextIID {
					f.nextIID = m.IID + 1
				}
			}
			mr := &glMR{
				IID:          f.nextIID,
				Title:        raw["title"].(string),
				State:        "opened",
				SourceBranch: raw["source_branch"].(string),
				Author:       "bot",
				Files:        []string{"data/deploy.yml"},
			}
			for _, t := range f.MergeTitles {
				if t == mr.Title {
					mr.State = "merged"
				}
			}
			f.MRs = append(f.MRs, mr)
			fmt.Fprintf(w, `{"iid":%d,"state":%q,"title":%q,"source_branch":%q,"author":{"username":%q}}`,
				mr.IID, mr.State, mr.Title, mr.SourceBranch, mr.Author)
		// MR close, on the upstream project
		case strings.Contains(path, "/merge_requests/") && r.Method == http.MethodPut:
			var iid int
			fmt.Sscanf(mrPath(path), "/merge_requests/%d", &iid)
			mr := f.mrByIIDLocked(iid)
			if mr == nil {
				w.WriteHeader(404)
				return
			}
			var body struct {
				StateEvent string `json:"state_event"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if body.StateEvent != "close" && body.StateEvent != "reopen" {
				w.WriteHeader(400)
				fmt.Fprint(w, "only state_event=close and state_event=reopen are supported")
				return
			}
			if body.StateEvent == "close" && f.FailCloses > 0 {
				f.FailCloses--
				w.WriteHeader(500)
				return
			}
			if body.StateEvent == "close" {
				mr.State = "closed"
				if f.OnClose != nil {
					f.OnClose(f, iid)
				}
			} else {
				mr.State = "opened"
			}
			fmt.Fprint(w, `{}`)
		// one MR: notes listing, note posting, changes, poll state
		case strings.Contains(path, "/merge_requests/") && strings.HasSuffix(path, "/notes"):
			var iid int
			fmt.Sscanf(mrPath(path), "/merge_requests/%d/notes", &iid)
			mr := f.mrByIIDLocked(iid)
			if mr == nil {
				w.WriteHeader(404)
				return
			}
			if r.Method == "GET" {
				var out []string
				for _, n := range mr.Notes {
					out = append(out, fmt.Sprintf(`{"body":%q}`, n))
				}
				fmt.Fprintf(w, "[%s]", strings.Join(out, ","))
				return
			}
			body := r.URL.Query().Get("body")
			if body == "" {
				w.WriteHeader(400)
				fmt.Fprint(w, "body query parameter required")
				return
			}
			mr.Notes = append(mr.Notes, body)
			fmt.Fprint(w, `{}`)
		case strings.Contains(path, "/merge_requests/") && strings.HasSuffix(path, "/changes"):
			var iid int
			fmt.Sscanf(mrPath(path), "/merge_requests/%d/changes", &iid)
			mr := f.mrByIIDLocked(iid)
			if mr == nil {
				w.WriteHeader(404)
				return
			}
			var out []string
			for _, p := range mr.Files {
				out = append(out, fmt.Sprintf(`{"new_path":%q}`, p))
			}
			fmt.Fprintf(w, `{"changes":[%s]}`, strings.Join(out, ","))
		case strings.Contains(path, "/merge_requests/"):
			if r.Method != "GET" {
				w.WriteHeader(405)
				return
			}
			var iid int
			fmt.Sscanf(mrPath(path), "/merge_requests/%d", &iid)
			mr := f.mrByIIDLocked(iid)
			if mr == nil {
				w.WriteHeader(404)
				return
			}
			fmt.Fprintf(w, `{"iid":%d,"state":%q,"title":%q,"source_branch":%q,"author":{"username":%q}}`,
				mr.IID, mr.State, mr.Title, mr.SourceBranch, mr.Author)
		// raw deploy file from upstream
		case strings.HasSuffix(path, "/raw"):
			if c, ok := f.RawFiles[r.URL.Query().Get("ref")]; ok {
				fmt.Fprint(w, c)
			} else {
				fmt.Fprint(w, f.RawFile)
			}
		// upstream branch head
		case path == "/projects/up/app/repository/branches/master" && r.Method == "GET":
			fmt.Fprintf(w, `{"commit": {"id": %q}}`, f.HeadSha)
		// branch creation on the fork: GitLab cuts a branch only from a
		// ref the FORK has. The fork lags behind upstream — its master
		// sits at ForkSha — so cutting from the upstream head is refused.
		case path == "/projects/7/repository/branches" && r.Method == "POST":
			branch, ref := r.URL.Query().Get("branch"), r.URL.Query().Get("ref")
			if branch == "" || ref == "" {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"message": "branch and ref query parameters required"}`)
				return
			}
			if ref != f.ForkSha {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"message": "Invalid reference name %s"}`, ref)
				return
			}
			if _, ok := f.Branches[branch]; ok {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"message": "Branch already exists"}`)
				return
			}
			f.Branches[branch] = ref
			w.WriteHeader(201)
			fmt.Fprint(w, `{}`)
		// commit on the fork, with branch creation in the same call: like
		// GitLab, a commit on a branch that does not exist is refused
		// unless the call names a start the project can resolve — the
		// upstream project and one of its commits. The fork's own head
		// cannot serve as the upstream head's stand-in.
		case path == "/projects/7/repository/commits" && r.Method == "POST":
			var payload struct {
				Branch       string
				StartProject int    `json:"start_project"`
				StartSha     string `json:"start_sha"`
				Force        bool
				Actions      []struct {
					Action   string
					FilePath string `json:"file_path"`
					Content  string
				} `json:"actions"`
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if payload.Branch == "" || len(payload.Actions) != 1 {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"message": "one action on one branch required"}`)
				return
			}
			if f.FailCommits > 0 {
				f.FailCommits--
				w.WriteHeader(500)
				fmt.Fprint(w, `{"message": "internal error"}`)
				return
			}
			f.Forces = append(f.Forces, payload.Force)
			_, exists := f.Branches[payload.Branch]
			if exists && payload.StartSha != "" && !payload.Force {
				// like real GitLab, read from a live call: a start on a
				// branch that already exists is refused unless forced;
				// the commit does not silently land on top.
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"message": "A branch called '%s' already exists. Switch to that branch in order to make changes"}`, payload.Branch)
				return
			}
			if !exists {
				if payload.StartProject != 11 || payload.StartSha == "" {
					w.WriteHeader(400)
					fmt.Fprintf(w, `{"message": "You are attempting to commit to a branch that does not exist"}`)
					return
				}
				// start_project names the upstream: only its own commits
				// are resolvable there.
				if payload.StartSha != f.HeadSha {
					w.WriteHeader(400)
					fmt.Fprintf(w, `{"message": "Invalid ref start_sha %s for project %d"}`, payload.StartSha, payload.StartProject)
					return
				}
				f.Branches[payload.Branch] = payload.StartSha
			} else if payload.Force && payload.StartSha == f.HeadSha {
				// force rewrites the leftover branch onto the named start
				f.Branches[payload.Branch] = payload.StartSha
			}
			f.FileContents[payload.Branch] = payload.Actions[0].Content
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(404)
		}
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// mrPath strips the /projects prefix from a merge-request path.
func mrPath(path string) string {
	i := strings.Index(path, "/merge_requests/")
	return path[i:]
}

func (f *fakeGL) mrByIIDLocked(iid int) *glMR {
	for _, mr := range f.MRs {
		if mr.IID == iid {
			return mr
		}
	}
	return nil
}

// mrByTitle returns the merge request with the exact title, or nil.
func (f *fakeGL) mrByTitle(title string) *glMR {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, mr := range f.MRs {
		if mr.Title == title {
			return mr
		}
	}
	return nil
}

func (f *fakeGL) merge(title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, mr := range f.MRs {
		if mr.Title == title {
			mr.State = "merged"
		}
	}
}

func (f *fakeGL) titles() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, mr := range f.MRs {
		out = append(out, mr.Title)
	}
	return out
}

func (f *fakeGL) client() *GitLabClient {
	return &GitLabClient{
		API: f.srv.URL, Upstream: "up/app", Fork: "fork",
		UpstreamBranch: "master", DeployFile: "data/deploy.yml",
		Token: "t", HTTP: f.srv.Client(),
	}
}

// --- fake health endpoint ---

type fakeHealth struct {
	mu     sync.Mutex
	srv    *httptest.Server
	Status string
	DB     bool
	Ver    string
	Code   int
}

func newFakeHealth(t *testing.T, ver string) *fakeHealth {
	f := &fakeHealth{Status: "healthy", DB: true, Ver: ver, Code: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		// The suite and the poller both hit the install; only the health
		// endpoint shape is allowed.
		if !strings.HasSuffix(r.URL.Path, "/api/v1/health") {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(f.Code)
		json.NewEncoder(w).Encode(map[string]any{
			"status": f.Status, "runtime": "kubernetes", "db": f.DB, "version": f.Ver,
		})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHealth) set(ver string) {
	f.mu.Lock()
	f.Ver = ver
	f.mu.Unlock()
}

func (f *fakeHealth) setUnhealthy() {
	f.mu.Lock()
	f.Status = "unhealthy"
	f.DB = false
	f.mu.Unlock()
}

// --- fake suite ---

type fakeSuite struct {
	mu    sync.Mutex
	Calls int
	Err   error
	// Tags the suite ran against, in order.
	Tags []string
	// TargetURLs the suite was given, in order; asserted to be install
	// base URLs, never health endpoints.
	TargetURLs []string
}

func (s *fakeSuite) Run(tag, targetURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(targetURL, "/api/v1/health") {
		return fmt.Errorf("suite got a health URL %q, not an install base URL", targetURL)
	}
	s.Calls++
	s.Tags = append(s.Tags, tag)
	s.TargetURLs = append(s.TargetURLs, targetURL)
	return s.Err
}

// --- a whole fake stack ---

type stack struct {
	gh      *fakeGH
	gl      *fakeGL
	staging *fakeHealth
	prod    *fakeHealth
	suite   *fakeSuite
	p       *Promoter
	state   *State
	cfg     Config
}

func newStack(t *testing.T, tag string, cfgOver func(*Config)) *stack {
	gh := newFakeGH(t, tag, "sha123")
	gl := newFakeGL(t)
	staging := newFakeHealth(t, strings.TrimPrefix(tag, "v"))
	prod := newFakeHealth(t, strings.TrimPrefix(tag, "v"))
	suite := &fakeSuite{}

	cfg := Config{
		GitHubRepo:          "o/r",
		GitHubAPI:           gh.srv.URL,
		GitLabAPI:           gl.srv.URL,
		UpstreamProject:     "up/app",
		ForkProject:         "fork",
		UpstreamBranch:      "master",
		DeployFile:          "data/deploy.yml",
		StagingNamespace:    "pulp-stage.a.yml",
		ProductionNamespace: "pulp-stage.b.yml",
		StagingHealthURL:    staging.srv.URL + "/api/v1/health",
		ProductionHealthURL: prod.srv.URL + "/api/v1/health",
		SuiteCommand:        "./staging-tests/run.sh",
		StateFile:           t.TempDir() + "/state.json",
		PollInterval:        time.Second,
		HealthTimeout:       500 * time.Millisecond,
		MRTimeout:           2 * time.Second,
		HealthPollInterval:  20 * time.Millisecond,
		MRPollInterval:      20 * time.Millisecond,
		ReleaseRunTimeout:   500 * time.Millisecond,
	}
	if cfgOver != nil {
		cfgOver(&cfg)
	}
	s := &stack{gh: gh, gl: gl, staging: staging, prod: prod, suite: suite, cfg: cfg}
	s.reload()
	return s
}

// reload rebuilds the promoter from disk: the same state file, fresh clients.
// This is what a pod restart looks like.
func (s *stack) reload() {
	st, _ := LoadState(s.cfg.StateFile)
	s.state = &st
	s.p = &Promoter{
		Cfg: s.cfg,
		GH:  s.gh.client(),
		GL:  s.gl.client(),
		Staging: &HealthPoller{URL: s.cfg.StagingHealthURL, HTTP: s.staging.srv.Client(),
			Logf: func(string, ...any) {}},
		Production: &HealthPoller{URL: s.cfg.ProductionHealthURL, HTTP: s.prod.srv.Client(),
			Logf: func(string, ...any) {}},
		Suite:     s.suite,
		State:     &st,
		StatePath: s.cfg.StateFile,
		Logf:      func(string, ...any) {},
	}
}

func (s *stack) phase(tag string) string {
	return s.state.Get(tag).Phase
}

// deployFileSample mirrors the real deploy file's shape: an alcove template
// with two targets, and a second template that references the same staging
// namespace — the promoter must edit only the alcove target it names, never
// the second template's.
const deployFileSample = `resourceTemplates:
- name: alcove
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: main
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.0.9"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.0.9"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.0.9"
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.b.yml
    ref: main
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.0.9"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.0.9"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.0.9"
- name: otel-collector
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: main
    parameters:
      OTEL_IMAGE: "quay.io/otel:latest"
`

// deployFileStagingBumped and deployFileProductionBumped are the golden
// results of promoting v0.1.0 to each target: only the one target block
// changes, the key names survive, and the otel template that references the
// same staging namespace is untouched.
const deployFileStagingBumped = `resourceTemplates:
- name: alcove
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: v0.1.0
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.1.0"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.1.0"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.1.0"
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.b.yml
    ref: main
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.0.9"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.0.9"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.0.9"
- name: otel-collector
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: main
    parameters:
      OTEL_IMAGE: "quay.io/otel:latest"
`

const deployFileProductionBumped = `resourceTemplates:
- name: alcove
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: main
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.0.9"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.0.9"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.0.9"
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.b.yml
    ref: v0.1.0
    parameters:
      BRIDGE_IMAGE: "ghcr.io/alcove-ai/alcove-bridge"
      BRIDGE_IMAGE_TAG: "0.1.0"
      GATE_IMAGE: "ghcr.io/alcove-ai/alcove-gate:0.1.0"
      SKIFF_IMAGE: "ghcr.io/alcove-ai/alcove-skiff-base:0.1.0"
- name: otel-collector
  targets:
  - namespace:
      $ref: /services/pulp/namespaces/pulp-stage.a.yml
    ref: main
    parameters:
      OTEL_IMAGE: "quay.io/otel:latest"
`
