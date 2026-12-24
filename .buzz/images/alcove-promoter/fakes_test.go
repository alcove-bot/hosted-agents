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

// --- fake GitHub ---

type fakeGH struct {
	mu  sync.Mutex
	srv *httptest.Server
	Tag string
	Sha string
	// The tag object's type: "commit" or an annotated "tag".
	TagObjectType string
	// Compare status for the tag's commit: "identical", "behind" mean on
	// main; anything else (diverged, ahead) means off main.
	CompareStatus string
	// Check runs on the tag's commit. Defaults to all required checks green.
	Checks []checkRun
	// Statuses posted, one "context state description" per post.
	Statuses []string
}

func newFakeGH(t *testing.T, tag, sha string) *fakeGH {
	f := &fakeGH{
		Tag: tag, Sha: sha,
		TagObjectType: "commit",
		CompareStatus: "identical",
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
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			json.NewEncoder(w).Encode(map[string]any{"tag_name": f.Tag, "target_commitish": f.Sha})
		case strings.Contains(r.URL.Path, "/git/ref/tags/"):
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
			var runs []string
			for _, c := range f.Checks {
				runs = append(runs, fmt.Sprintf(
					`{"id":%d,"name":%q,"status":%q,"conclusion":%q,"app":{"id":%d}}`,
					c.ID, c.Name, c.Status, c.Conclusion, c.App.ID))
			}
			fmt.Fprintf(w, `{"check_runs":[%s]}`, strings.Join(runs, ","))
		case strings.Contains(r.URL.Path, "/statuses/") && r.Method == http.MethodPost:
			var body struct{ State, Context, Description string }
			json.NewDecoder(r.Body).Decode(&body)
			f.Statuses = append(f.Statuses, body.Context+" "+body.State+" "+body.Description)
			w.WriteHeader(201)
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
}

type fakeGL struct {
	mu    sync.Mutex
	srv   *httptest.Server
	MRs   []*glMR
	Notes []string
	// FileContents: branch -> committed deploy file content.
	FileContents map[string]string
	// MergeTitles instantly merges MRs with these titles when created.
	MergeTitles []string
	nextIID     int
}

func newFakeGL(t *testing.T) *fakeGL {
	f := &fakeGL{FileContents: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		// fork project id
		case strings.HasSuffix(path, "/projects/fork") && r.Method == "GET":
			fmt.Fprint(w, `{"id": 7}`)
		// upstream MR list (search) and create
		case strings.HasSuffix(path, "/merge_requests"):
			if r.Method == "GET" {
				title := r.URL.Query().Get("title")
				var found []*glMR
				for _, mr := range f.MRs {
					if mr.Title == title {
						found = append(found, mr)
					}
				}
				out := "[]"
				if len(found) > 0 {
					out = fmt.Sprintf(`[{"iid":%d,"state":%q,"title":%q,"source_branch":%q}]`,
						found[0].IID, found[0].State, found[0].Title, found[0].SourceBranch)
				}
				fmt.Fprint(w, out)
			} else {
				var payload struct{ Title, SourceBranch string }
				json.NewDecoder(r.Body).Decode(&payload)
				f.nextIID++
				mr := &glMR{IID: f.nextIID, Title: payload.Title, State: "opened", SourceBranch: payload.SourceBranch}
				for _, t := range f.MergeTitles {
					if t == payload.Title {
						mr.State = "merged"
					}
				}
				f.MRs = append(f.MRs, mr)
				fmt.Fprintf(w, `{"iid":%d,"state":%q,"title":%q}`, mr.IID, mr.State, mr.Title)
			}
		// one MR: notes and poll state
		case strings.Contains(path, "/merge_requests/") && strings.HasSuffix(path, "/notes"):
			f.Notes = append(f.Notes, r.URL.Query().Get("body"))
			fmt.Fprint(w, `{}`)
		case strings.Contains(path, "/merge_requests/"):
			var iid int
			fmt.Sscanf(path[strings.LastIndex(path, "/merge_requests/")+len("/merge_requests/"):], "%d", &iid)
			for _, mr := range f.MRs {
				if mr.IID == iid {
					fmt.Fprintf(w, `{"iid":%d,"state":%q,"title":%q,"source_branch":%q}`,
						mr.IID, mr.State, mr.Title, mr.SourceBranch)
					return
				}
			}
			w.WriteHeader(404)
		// raw deploy file from upstream
		case strings.HasSuffix(path, "/raw"):
			fmt.Fprint(w, deployFileSample)
		// branch creation on fork
		case strings.Contains(path, "/branches") && r.Method == "POST":
			w.WriteHeader(201)
			fmt.Fprint(w, `{}`)
		// commit on fork
		case strings.Contains(path, "/commits") && r.Method == "POST":
			var payload struct {
				Branch  string
				Actions []struct{ Content string } `json:"actions"`
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if len(payload.Actions) > 0 {
				f.FileContents[payload.Branch] = payload.Actions[0].Content
			}
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(404)
		}
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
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
}

func (s *fakeSuite) Run(tag, targetURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls++
	s.Tags = append(s.Tags, tag)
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
		StagingHealthURL:    staging.srv.URL,
		ProductionHealthURL: prod.srv.URL,
		SuiteCommand:        "./staging-tests/run.sh",
		StateFile:           t.TempDir() + "/state.json",
		PollInterval:        time.Second,
		HealthTimeout:       500 * time.Millisecond,
		MRTimeout:           2 * time.Second,
		HealthPollInterval:  20 * time.Millisecond,
		MRPollInterval:      20 * time.Millisecond,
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
`
