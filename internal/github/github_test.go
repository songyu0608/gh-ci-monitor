package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

// fake는 GitHub API를 흉내 내는 테스트 서버다. 본문이 같으면 같은 ETag를 돌려준다.
type fake struct {
	*httptest.Server
	mu     sync.Mutex
	bodies map[string]string // 경로 → 본문
	status map[string]int
	header map[string]http.Header
	hits   map[string]int // 200으로 본문을 내려준 횟수
	total  map[string]int
	auth   []string
	query  map[string]string
}

func newFake(t *testing.T) *fake {
	f := &fake{status: map[string]int{}, header: map[string]http.Header{}, hits: map[string]int{}, total: map[string]int{}, query: map[string]string{}}
	f.bodies = map[string]string{
		"/repos/octo/app":                   `{"full_name":"octo/app","private":true,"default_branch":"main","html_url":"https://github.com/octo/app"}`,
		"/repos/octo/app/actions/workflows": `{"total_count":2,"workflows":[{"id":1,"state":"active"},{"id":2,"state":"disabled_manually"}]}`,
		"/repos/octo/app/actions/runs":      `{"workflow_runs":[]}`,
		"/repos/octo/app/deployments":       `[]`,
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		f.total[p]++
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.query[p] = r.URL.RawQuery
		for k, v := range f.header[p] {
			w.Header()[k] = v
		}
		if s := f.status[p]; s != 0 {
			w.WriteHeader(s)
			fmt.Fprint(w, `{"message":"x"}`)
			return
		}
		body, ok := f.bodies[p]
		if !ok {
			w.WriteHeader(404)
			return
		}
		etag := fmt.Sprintf(`"%d-%d"`, len(body), strings.Count(body, "e"))
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		f.hits[p]++
		fmt.Fprint(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func runJSON(id, wf int64, status, conclusion, extra string) string {
	c := "null"
	if conclusion != "" {
		c = `"` + conclusion + `"`
	}
	return fmt.Sprintf(`{"id":%d,"name":"CI","display_title":"title %d","run_number":%d,"run_attempt":1,"workflow_id":%d,"head_branch":"main","head_sha":"abcdef1234567890","event":"push","status":"%s","conclusion":%s,"html_url":"https://github.com/octo/app/actions/runs/%d","created_at":"2026-01-10T10:00:00Z","run_started_at":"2026-01-10T10:00:00Z","updated_at":"2026-01-10T10:05:00Z","actor":{"login":"kim"},"head_repository":{"full_name":"octo/app"}%s}`, id, id, id, wf, status, c, id, extra)
}

func (f *fake) runs(items ...string) {
	f.bodies["/repos/octo/app/actions/runs"] = `{"workflow_runs":[` + strings.Join(items, ",") + `]}`
}

var ref = model.RepoRef{Owner: "octo", Name: "app"}

func fetch(t *testing.T, c *Client) model.RepoData {
	t.Helper()
	d, err := c.Fetch(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFetchMapsRunAndUsesDefaultBranch(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "success", ""), runJSON(6, 1, "in_progress", "", ""))
	d := fetch(t, New(f.URL, secret.New("tok")))
	if !d.Private || d.Branch != "main" || d.URL != "https://github.com/octo/app" || len(d.Runs) != 2 {
		t.Fatalf("data=%+v", d)
	}
	r := d.Runs[0]
	if r.ID != 7 || r.Workflow != "CI" || r.Title != "title 7" || r.Actor != "kim" || r.Duration() != 5*time.Minute {
		t.Errorf("run=%+v", r)
	}
	if !d.Runs[1].CompletedAt.IsZero() {
		t.Error("진행 중 실행에 완료 시각이 있으면 안 된다")
	}
	if q := f.query["/repos/octo/app/actions/runs"]; !strings.Contains(q, "branch=main") {
		t.Errorf("query=%s", q)
	}
	if f.auth[0] != "Bearer tok" {
		t.Errorf("auth=%q", f.auth[0])
	}
}

func TestFetchWithoutTokenSendsNoAuthorization(t *testing.T) {
	f := newFake(t)
	fetch(t, New(f.URL, secret.Value{}))
	if f.auth[0] != "" {
		t.Errorf("auth=%q", f.auth[0])
	}
}

func TestFetchExcludesUnrelatedRuns(t *testing.T) {
	f := newFake(t)
	pr := strings.Replace(runJSON(3, 1, "completed", "failure", ""), `"event":"push"`, `"event":"pull_request"`, 1)
	fork := strings.Replace(runJSON(4, 1, "completed", "failure", ""), `"head_repository":{"full_name":"octo/app"}`, `"head_repository":{"full_name":"someone/app"}`, 1)
	f.runs(pr, fork, runJSON(5, 2, "completed", "failure", ""), runJSON(6, 99, "completed", "failure", ""), runJSON(1, 1, "completed", "success", ""))
	d := fetch(t, New(f.URL, secret.New("t")))
	// 포크의 main에서 온 PR, 비활성 워크플로, 삭제된 워크플로는 브랜치 상태와 무관하다.
	if len(d.Runs) != 1 || d.Runs[0].ID != 1 {
		t.Errorf("runs=%+v", d.Runs)
	}
}

const jobs = `{"total_count":3,"jobs":[
 {"name":"lint","conclusion":"success","steps":[]},
 {"name":"test","conclusion":"failure","html_url":"https://github.com/j/1","started_at":"2026-01-10T10:00:00Z","completed_at":"2026-01-10T10:01:30Z","steps":[{"name":"setup","number":1,"conclusion":"success"},{"name":"go test","number":2,"conclusion":"failure"},{"name":"upload","number":3,"conclusion":"skipped"}]},
 {"name":"e2e","conclusion":"timed_out","steps":[{"name":"run e2e","number":4,"conclusion":"cancelled"}]}]}`

func TestFetchLoadsFailedJobsAndStepsOnce(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "failure", ""))
	f.bodies["/repos/octo/app/actions/runs/7/jobs"] = jobs
	c := New(f.URL, secret.New("t"))
	d := fetch(t, c)
	js := d.Runs[0].FailedJobs
	if !d.Runs[0].JobsLoaded || len(js) != 2 {
		t.Fatalf("jobs=%+v", js)
	}
	if js[0].Name != "test" || js[0].DurationSec != 90 || len(js[0].FailedSteps) != 1 || js[0].FailedSteps[0].Name != "go test" {
		t.Errorf("job=%+v", js[0])
	}
	if len(js[1].FailedSteps) != 1 || js[1].FailedSteps[0].Name != "run e2e" {
		t.Errorf("시간 초과 Job은 중단된 단계를 보여야 한다: %+v", js[1])
	}
	d = fetch(t, c)
	if f.total["/repos/octo/app/actions/runs/7/jobs"] != 1 || len(d.Runs[0].FailedJobs) != 2 {
		t.Errorf("완료된 실행의 Job은 한 번만 조회해야 한다: %d회", f.total["/repos/octo/app/actions/runs/7/jobs"])
	}
}

func TestJobLookupFailureDoesNotFailRepo(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "failure", ""))
	f.status["/repos/octo/app/actions/runs/7/jobs"] = 502
	d := fetch(t, New(f.URL, secret.New("t")))
	if d.Runs[0].JobsLoaded {
		t.Error("조회 실패를 '실패 Job 없음'으로 표시하면 안 된다")
	}
}

func TestConditionalRequestsReuseCachedBody(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(1, 1, "completed", "success", ""))
	c := New(f.URL, secret.New("t"))
	fetch(t, c)
	d := fetch(t, c)
	if f.hits["/repos/octo/app/actions/runs"] != 1 || len(d.Runs) != 1 {
		t.Errorf("hits=%d runs=%d", f.hits["/repos/octo/app/actions/runs"], len(d.Runs))
	}
}

func TestDeploymentsLatestPerEnvironment(t *testing.T) {
	f := newFake(t)
	f.bodies["/repos/octo/app/deployments"] = `[
	 {"id":30,"environment":"staging","ref":"main","sha":"s","creator":{"login":"kim"},"created_at":"2026-01-10T10:00:00Z"},
	 {"id":29,"environment":"production","ref":"v1","sha":"s","created_at":"2026-01-10T09:00:00Z"},
	 {"id":28,"environment":"production","ref":"v0","sha":"s","created_at":"2026-01-10T08:00:00Z"},
	 {"id":27,"environment":"preview-1","transient_environment":true,"ref":"x","sha":"s","created_at":"2026-01-10T07:00:00Z"}]`
	f.bodies["/repos/octo/app/deployments/30/statuses"] = `[{"id":1,"state":"in_progress","created_at":"2026-01-10T10:00:00Z"},{"id":2,"state":"failure","log_url":"https://example.com/log","created_at":"2026-01-10T10:02:00Z"}]`
	f.bodies["/repos/octo/app/deployments/29/statuses"] = `[]`
	d := fetch(t, New(f.URL, secret.New("t")))
	if len(d.Deployments) != 2 {
		t.Fatalf("deployments=%+v", d.Deployments)
	}
	if s := d.Deployments[0]; s.Environment != "staging" || s.State != "failure" || s.URL != "https://example.com/log" || s.Creator != "kim" {
		t.Errorf("staging=%+v", s)
	}
	if p := d.Deployments[1]; p.ID != 29 || p.State != "pending" {
		t.Errorf("상태 기록이 없는 배포는 pending이다: %+v", p)
	}
}

func TestDeploymentPermissionErrorIsPartial(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(1, 1, "completed", "success", ""))
	f.status["/repos/octo/app/deployments"] = 403
	d := fetch(t, New(f.URL, secret.New("t")))
	if d.DeploymentsError == "" || len(d.Runs) != 1 {
		t.Errorf("error=%q runs=%d", d.DeploymentsError, len(d.Runs))
	}
}

func TestErrorsAreExplained(t *testing.T) {
	for status, want := range map[int]string{401: "토큰", 403: "권한", 404: "찾을 수 없", 500: "500"} {
		f := newFake(t)
		f.status["/repos/octo/app"] = status
		_, err := New(f.URL, secret.New("sekret")).Fetch(context.Background(), ref)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "sekret") {
			t.Errorf("%d: %v", status, err)
		}
	}
}

func TestRateLimitErrors(t *testing.T) {
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	tests := []struct {
		name   string
		status int
		header http.Header
		min    time.Duration
	}{
		{"한도 소진", 403, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {fmt.Sprint(reset.Unix())}}, 19 * time.Minute},
		{"Retry-After", 403, http.Header{"Retry-After": {"120"}}, 119 * time.Second},
		{"헤더 없는 429", 429, nil, 59 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.status["/repos/octo/app/deployments"] = tt.status // 부분 오류로 삼키면 안 된다
			f.header["/repos/octo/app/deployments"] = tt.header
			_, err := New(f.URL, secret.New("t")).Fetch(context.Background(), ref)
			rl, ok := errors.AsType[*model.RateLimitError](err)
			if !ok || time.Until(rl.Until) < tt.min {
				t.Errorf("err=%v", err)
			}
		})
	}
}

func TestRateLimitIsReported(t *testing.T) {
	f := newFake(t)
	f.header["/repos/octo/app"] = http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"4990"}, "X-Ratelimit-Reset": {"1800000000"}}
	c := New(f.URL, secret.New("t"))
	fetch(t, c)
	if rl := c.RateLimit(); rl == nil || rl.Remaining != 4990 || rl.Limit != 5000 {
		t.Errorf("rate=%+v", rl)
	}
}

func TestTokenIsNotSentToAnotherHost(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer other.Close()
	f := newFake(t)
	f.status["/repos/octo/app"] = 302
	f.header["/repos/octo/app"] = http.Header{"Location": {other.URL}}
	if _, err := New(f.URL, secret.New("t")).Fetch(context.Background(), ref); err == nil || leaked {
		t.Errorf("err=%v leaked=%v", err, leaked)
	}
}

func TestOnlyHTTPLinksAreKept(t *testing.T) {
	if safeURL("javascript:alert(1)") != "" || safeURL("https://x.dev/a") == "" {
		t.Error("http(s) 링크만 남겨야 한다")
	}
}
