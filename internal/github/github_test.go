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
		"/repos/octo/app":                   `{"id":7034,"full_name":"octo/app","private":true,"default_branch":"main","html_url":"https://github.com/octo/app"}`,
		"/repos/octo/app/actions/workflows": `{"total_count":2,"workflows":[{"id":1,"name":"CI","path":".github/workflows/ci.yml","state":"active"},{"id":2,"name":"Old","path":".github/workflows/old.yml","state":"disabled_manually"}]}`,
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

func TestFetchRequiresExplicitVisibility(t *testing.T) {
	for _, body := range []string{`{}`, `{"private":null}`, `{"private":"false"}`} {
		t.Run(body, func(t *testing.T) {
			f := newFake(t)
			f.bodies["/repos/octo/app"] = body
			c := New(f.URL, secret.Value{})
			data, err := c.Fetch(t.Context(), ref)
			if err == nil {
				t.Fatalf("공개 여부를 확인하지 못했는데 조회 성공: %s", model.VisibilityOf(data.Private))
			}
			if model.MessageOf(err).Code != model.MsgBadResponse || len(f.total) != 1 {
				t.Fatalf("잘못된 응답에서 조회를 멈춰야 한다: %v, %v", err, f.total)
			}
		})
	}
	f := newFake(t)
	f.bodies["/repos/octo/app"] = `{"id":7034,"full_name":"octo/app","private":false}`
	if fetch(t, New(f.URL, secret.Value{})).Private {
		t.Error("명시적인 false는 공개다")
	}
}

func TestRedirectedRepoVisibility(t *testing.T) {
	const root = "/repos/octo/app"
	const target = "/repositories/7034"
	for name, tc := range map[string]struct {
		fields        string
		private, fail bool
	}{
		"공개":         {`"private":false,"visibility":"public"`, false, false},
		"비공개":        {`"private":true,"visibility":"public"`, true, false},
		"private 충돌": {`"private":false,"visibility":"private"`, true, false},
		"internal":   {`"private":false,"visibility":"internal"`, true, false},
		"미확인":        {`"private":false,"visibility":null`, true, false},
		"누락":         {`"visibility":"public"`, false, true},
		"null":       {`"private":null`, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.status[root] = http.StatusMovedPermanently
			f.header[root] = http.Header{"Location": {target}}
			f.bodies[target] = `{"id":7034,"full_name":"Octo/New",` + tc.fields + `}`
			c := New(f.URL, secret.Value{})
			d, err := c.Fetch(t.Context(), ref)
			if (err != nil) != tc.fail || d.Private != tc.private || d.Identity.ID != 7034 || d.Identity.FullName != "Octo/New" {
				t.Errorf("identity=%+v private=%v err=%v", d.Identity, d.Private, err)
			}
		})
	}
}

func TestRedirectRejectsConflictingIdentity(t *testing.T) {
	for _, target := range []string{"/repositories/7034", "/repos/octo/new"} {
		f := newFake(t)
		f.status["/repos/octo/app"] = http.StatusMovedPermanently
		f.header["/repos/octo/app"] = http.Header{"Location": {target}}
		f.bodies[target] = `{"id":8034,"full_name":"other/app","private":false}`
		if _, err := New(f.URL, secret.Value{}).Fetch(t.Context(), ref); err == nil {
			t.Errorf("이동 대상 %s와 다른 저장소의 응답을 허용함", target)
		}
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
	f.bodies["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = jobs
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
	if f.total["/repos/octo/app/actions/runs/7/attempts/1/jobs"] != 1 || len(d.Runs[0].FailedJobs) != 2 {
		t.Errorf("완료된 실행의 Job은 한 번만 조회해야 한다: %d회", f.total["/repos/octo/app/actions/runs/7/attempts/1/jobs"])
	}
}

func TestJobLookupFailureDoesNotFailRepo(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "failure", ""))
	f.status["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = 502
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
	if s := d.Deployments[0]; s.Source != model.DeployFromGitHub || s.Environment != "staging" || s.State != "failure" || s.URL != "https://example.com/log" || s.Creator != "kim" {
		t.Errorf("staging=%+v", s)
	}
	if p := d.Deployments[1]; p.ID != "29" || p.State != "pending" {
		t.Errorf("상태 기록이 없는 배포는 pending이다: %+v", p)
	}
}

func TestDeploymentPermissionErrorIsPartial(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(1, 1, "completed", "success", ""))
	f.status["/repos/octo/app/deployments"] = 403
	d := fetch(t, New(f.URL, secret.New("t")))
	if d.DeploymentsError.IsZero() || len(d.Runs) != 1 {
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

func (f *fake) workflows(items ...string) {
	f.bodies["/repos/octo/app/actions/workflows"] = fmt.Sprintf(`{"total_count":%d,"workflows":[%s]}`, len(items), strings.Join(items, ","))
}

// fullWindow는 자주 도는 워크플로 1이 조회 창 100개를 모두 차지한 상황을 만든다.
func (f *fake) fullWindow() {
	items := []string{}
	for i := range 100 {
		items = append(items, runJSON(int64(500-i), 1, "completed", "success", ""))
	}
	f.bodies["/repos/octo/app/actions/runs"] = `{"total_count":130,"workflow_runs":[` + strings.Join(items, ",") + `]}`
}

const (
	wfCI     = `{"id":1,"name":"CI","path":".github/workflows/ci.yml","state":"active"}`
	wfWeekly = `{"id":2,"name":"Weekly","path":".github/workflows/weekly.yml","state":"active"}`
	weekly   = "/repos/octo/app/actions/workflows/2/runs"
)

func TestRareWorkflowOutsideWindowIsLookedUp(t *testing.T) {
	f := newFake(t)
	f.workflows(wfCI, wfWeekly)
	f.fullWindow()
	old := strings.ReplaceAll(runJSON(9, 2, "completed", "failure", ""), "2026-01-10", "2026-01-03")
	f.bodies[weekly] = `{"total_count":1,"workflow_runs":[` + old + `]}`
	d := fetch(t, New(f.URL, secret.New("t")))
	if last := d.Runs[len(d.Runs)-1]; len(d.Runs) != 101 || last.ID != 9 || last.Outcome() != model.OutcomeFailure || len(d.Unconfirmed) != 0 {
		t.Errorf("runs=%d last=%+v unconfirmed=%v", len(d.Runs), last, d.Unconfirmed)
	}
	if !strings.Contains(f.query[weekly], "branch=main") {
		t.Errorf("query=%s", f.query[weekly])
	}
}

func TestRareWorkflowIsUnconfirmedWhenItCannotBeChecked(t *testing.T) {
	cancelled := `{"total_count":90,"workflow_runs":[` + runJSON(9, 2, "completed", "cancelled", "") + `]}`
	for name, setup := range map[string]func(*fake){
		"개별 조회 실패":          func(f *fake) { f.status[weekly] = 502 },
		"조회 범위 안에 판정 근거 없음": func(f *fake) { f.bodies[weekly] = cancelled },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.workflows(wfCI, wfWeekly)
			f.fullWindow()
			setup(f)
			d := fetch(t, New(f.URL, secret.New("t")))
			if len(d.Unconfirmed) != 1 || d.Unconfirmed[0].Name != "Weekly" {
				t.Errorf("unconfirmed=%+v", d.Unconfirmed)
			}
		})
	}
}

func TestWorkflowThatNeverRanOnBranchIsNotUnconfirmed(t *testing.T) {
	// PR에서만 도는 워크플로 때문에 저장소가 계속 미확인이 되면 안 된다.
	f := newFake(t)
	f.workflows(wfCI, wfWeekly)
	f.fullWindow()
	f.bodies[weekly] = `{"total_count":0,"workflow_runs":[]}`
	if d := fetch(t, New(f.URL, secret.New("t"))); len(d.Unconfirmed) != 0 {
		t.Errorf("unconfirmed=%+v", d.Unconfirmed)
	}
	// 창에 모든 실행이 들어왔다면 개별 조회도 필요 없다.
	f = newFake(t)
	f.workflows(wfCI, wfWeekly)
	f.runs(runJSON(1, 1, "completed", "success", ""))
	if d := fetch(t, New(f.URL, secret.New("t"))); len(d.Unconfirmed) != 0 || f.total[weekly] != 0 {
		t.Errorf("unconfirmed=%+v lookups=%d", d.Unconfirmed, f.total[weekly])
	}
}

func TestUnknownWorkflowListWithPartialWindowIsUnconfirmed(t *testing.T) {
	f := newFake(t)
	f.status["/repos/octo/app/actions/workflows"] = 502
	f.fullWindow()
	if d := fetch(t, New(f.URL, secret.New("t"))); len(d.Unconfirmed) != 1 {
		t.Errorf("unconfirmed=%+v", d.Unconfirmed)
	}
}

func TestJobsAreReadForTheListedAttempt(t *testing.T) {
	// 목록 조회 직후 재실행이 시작되어 최신 시도(2회차)에는 아직 실패가 없는 상황
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "failure", ""))
	f.bodies["/repos/octo/app/actions/runs/7/jobs"] = `{"total_count":1,"jobs":[{"name":"test","conclusion":null}]}`
	f.bodies["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = jobs
	if d := fetch(t, New(f.URL, secret.New("t"))); len(d.Runs[0].FailedJobs) != 2 {
		t.Errorf("1회차의 실패 Job이어야 한다: %+v", d.Runs[0].FailedJobs)
	}
}

func TestTruncatedJobListIsMarked(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "failure", ""))
	page := strings.TrimSuffix(strings.Repeat(`{"name":"ok","conclusion":"success"},`, 100), ",")
	f.bodies["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = `{"total_count":600,"jobs":[` + page + `]}`
	if d := fetch(t, New(f.URL, secret.New("t"))); !d.Runs[0].JobsTruncated {
		t.Error("500개까지만 조회했다는 사실을 표시해야 한다")
	}
}

func TestDeployRules(t *testing.T) {
	job := func(conclusion, steps string) string {
		return fmt.Sprintf(`{"total_count":2,"jobs":[{"name":"build","conclusion":"success"},{"name":"deploy","conclusion":%q,"html_url":"https://github.com/j/2","steps":[%s]}]}`, conclusion, steps)
	}
	step := func(c string) string { return fmt.Sprintf(`{"name":"Publish","number":3,"conclusion":%q}`, c) }
	byStep := model.DeployRule{Name: "workers", Workflow: "ci.yml", Job: "deploy", Step: "Publish"}
	byJob := model.DeployRule{Name: "workers", Workflow: "CI", Job: "deploy"}
	matrix := `{"total_count":2,"jobs":[{"name":"deploy (eu)","conclusion":"success"},{"name":"deploy (us)","conclusion":"failure"}]}`
	tests := []struct {
		name string
		rule model.DeployRule
		run  string // 실행의 결론. 비어 있으면 진행 중
		jobs string
		want string
	}{
		{"단계 성공", byStep, "success", job("success", step("success")), "success"},
		{"단계 실패", byStep, "failure", job("failure", step("failure")), "failure"},
		{"CI는 성공했지만 단계는 건너뜀", byStep, "success", job("success", step("skipped")), "skipped"},
		{"CI는 성공했지만 Job은 건너뜀", byStep, "success", job("skipped", ""), "skipped"},
		{"배포 뒤 다른 단계가 실패해도 배포는 성공", byStep, "failure", job("failure", step("success")), "success"},
		{"단계 이름이 틀림", byStep, "success", job("success", `{"name":"other","conclusion":"success"}`), "unconfirmed"},
		{"Job 성공", byJob, "success", job("success", ""), "success"},
		{"Job 시간 초과", byJob, "failure", job("timed_out", ""), "failure"},
		{"Job 취소", byJob, "cancelled", job("cancelled", ""), "cancelled"},
		{"매트릭스는 하나라도 실패하면 실패", byJob, "failure", matrix, "failure"},
		{"Job 이름이 틀림", model.DeployRule{Name: "x", Workflow: "CI", Job: "nope"}, "success", job("success", ""), "unconfirmed"},
		{"워크플로 이름이 틀림", model.DeployRule{Name: "x", Workflow: "nope"}, "success", job("success", ""), "unconfirmed"},
		{"워크플로 단위", model.DeployRule{Name: "x", Workflow: "CI"}, "success", job("success", ""), "success"},
		{"진행 중", byStep, "", job("success", ""), "in_progress"},
		{"Job 조회 실패", byStep, "success", "", "unconfirmed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			status := "completed"
			if tt.run == "" {
				status = "in_progress"
			}
			f.runs(runJSON(7, 1, status, tt.run, ""))
			if tt.jobs != "" {
				f.bodies["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = tt.jobs
			}
			c := New(f.URL, secret.New("t"))
			c.DeployRules = map[string][]model.DeployRule{ref.Key(): {tt.rule}}
			d := fetch(t, c)
			if len(d.Deployments) != 1 {
				t.Fatalf("deployments=%+v", d.Deployments)
			}
			got := d.Deployments[0]
			if got.State != tt.want || got.Source != model.DeployFromActions || got.Environment != tt.rule.Name {
				t.Errorf("got=%+v, want state %s", got, tt.want)
			}
			if tt.want == "unconfirmed" && got.Detail.IsZero() {
				t.Error("확인하지 못한 이유가 필요하다")
			}
			if tt.want == "success" && (got.SHA != "abcdef1234567890" || got.Ref != "main") {
				t.Errorf("SHA와 브랜치가 필요하다: %+v", got)
			}
		})
	}
}

func TestDeployRuleSurvivesMissingDeploymentPermission(t *testing.T) {
	f := newFake(t)
	f.runs(runJSON(7, 1, "completed", "success", ""))
	f.status["/repos/octo/app/deployments"] = 403
	c := New(f.URL, secret.New("t"))
	c.DeployRules = map[string][]model.DeployRule{ref.Key(): {{Name: "x", Workflow: "CI"}}}
	if d := fetch(t, c); len(d.Deployments) != 1 || d.DeploymentsError.IsZero() {
		t.Errorf("deployments=%+v error=%q", d.Deployments, d.DeploymentsError)
	}
}

func TestDeployRuleForAnyRefFindsTagRuns(t *testing.T) {
	// 태그로 배포하면 head_branch가 태그 이름이라 브랜치 조회에 나타나지 않는다.
	f := newFake(t)
	f.bodies["/repos/octo/app/actions/workflows/1/runs"] = `{"total_count":1,"workflow_runs":[` + strings.Replace(runJSON(8, 1, "completed", "success", ""), `"head_branch":"main"`, `"head_branch":"v1.2.0"`, 1) + `]}`
	c := New(f.URL, secret.New("t"))
	c.DeployRules = map[string][]model.DeployRule{ref.Key(): {{Name: "x", Workflow: "CI", AnyRef: true}}}
	d := fetch(t, c)
	if len(d.Deployments) != 1 || d.Deployments[0].State != "success" || d.Deployments[0].Ref != "v1.2.0" {
		t.Errorf("deployments=%+v", d.Deployments)
	}
	if len(d.Runs) != 0 {
		t.Error("태그 실행이 브랜치 상태에 섞이면 안 된다")
	}
}

func TestTruncatedJobListNeverConfirmsDeploySuccess(t *testing.T) {
	// 매트릭스 Job이 조회하지 못한 뒷페이지에 더 있을 수 있다.
	page := func(first string) string {
		return `{"total_count":600,"jobs":[` + first + strings.Repeat(`,{"name":"ok","conclusion":"success"}`, 99) + `]}`
	}
	for name, tt := range map[string]struct{ job, want string }{
		"보이는 배포 Job은 모두 성공": {`{"name":"deploy (eu)","conclusion":"success"}`, "unconfirmed"},
		"보이는 배포 Job은 건너뜀":   {`{"name":"deploy (eu)","conclusion":"skipped"}`, "unconfirmed"},
		"보이는 배포 Job이 실패":    {`{"name":"deploy (eu)","conclusion":"failure"}`, "failure"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.runs(runJSON(7, 1, "completed", "success", ""))
			f.bodies["/repos/octo/app/actions/runs/7/attempts/1/jobs"] = page(tt.job)
			c := New(f.URL, secret.New("t"))
			c.DeployRules = map[string][]model.DeployRule{ref.Key(): {{Name: "x", Workflow: "CI", Job: "deploy"}}}
			if d := fetch(t, c).Deployments[0]; d.State != tt.want {
				t.Errorf("state=%s, want %s", d.State, tt.want)
			}
		})
	}
}
