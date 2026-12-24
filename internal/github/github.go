// Package github는 GitHub REST API를 읽기 전용(GET)으로 조회해 도메인 모델로 바꾼다.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

const (
	recentFailures  = 10 // 실패 Job까지 조회할 최근 실패 실행 수
	maxEnvironments = 8
	maxJobPages     = 5
	maxBody         = 20 << 20
	cacheTTL        = time.Hour
)

type Client struct {
	base  string
	token secret.Value
	http  *http.Client

	mu    sync.Mutex
	cache map[string]cached                 // 요청 경로 → ETag 응답
	jobs  map[string]map[string][]model.Job // 저장소 키 → 실행 키 → 실패 Job
	rate  *model.RateLimit
}

type cached struct {
	etag string
	body []byte
	used time.Time
}

func New(base string, token secret.Value) *Client {
	c := &Client{base: base, token: token, cache: map[string]cached{}, jobs: map[string]map[string][]model.Job{}}
	c.http = &http.Client{
		Timeout: 20 * time.Second,
		// 저장소 이름 변경에 따른 같은 호스트의 이동만 따라간다.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
				return errors.New("허용하지 않는 리다이렉트")
			}
			return nil
		},
	}
	return c
}

// RateLimit은 마지막 응답에서 읽은 한도다. 아직 모르면 nil이다.
func (c *Client) RateLimit() *model.RateLimit {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rate == nil {
		return nil
	}
	r := *c.rate
	return &r
}

type apiError struct{ status int }

func (e *apiError) Error() string {
	switch e.status {
	case http.StatusUnauthorized:
		return "토큰이 유효하지 않거나 만료되었습니다"
	case http.StatusForbidden:
		return "권한이 부족합니다. 토큰의 읽기 권한과 조직의 SSO 승인을 확인하세요"
	case http.StatusNotFound:
		return "저장소를 찾을 수 없습니다. 이름과 토큰의 저장소 접근 범위를 확인하세요"
	default:
		return fmt.Sprintf("GitHub API가 HTTP %d로 응답했습니다", e.status)
	}
}

// get은 조건부 요청으로 path를 조회한다.
// 인증된 요청의 304 응답은 기본 요청 한도를 소모하지 않는다.
func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "gh-ci-monitor")
	if !c.token.Empty() {
		req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	}
	c.mu.Lock()
	prev, hit := c.cache[path]
	c.mu.Unlock()
	if hit {
		req.Header.Set("If-None-Match", prev.etag)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("GitHub에 연결하지 못했습니다: %w", err)
	}
	defer resp.Body.Close()
	c.recordRate(resp.Header)

	switch {
	case resp.StatusCode == http.StatusNotModified && hit:
		prev.used = time.Now()
		c.store(path, prev)
		return json.Unmarshal(prev.body, out)
	case resp.StatusCode == http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		if err != nil {
			return fmt.Errorf("GitHub 응답을 읽지 못했습니다: %w", err)
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("GitHub 응답 형식을 해석하지 못했습니다: %w", err)
		}
		if etag := resp.Header.Get("ETag"); etag != "" {
			c.store(path, cached{etag, body, time.Now()})
		}
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if until, ok := rateLimited(resp, string(msg)); ok {
		return &model.RateLimitError{Until: until}
	}
	return &apiError{resp.StatusCode}
}

func (c *Client) store(path string, e cached) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache[path] = e
	for k, v := range c.cache {
		if time.Since(v.used) > cacheTTL {
			delete(c.cache, k)
		}
	}
}

func rateLimited(resp *http.Response, msg string) (time.Time, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
		return time.Now().Add(time.Duration(s) * time.Second), true
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if s, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return time.Unix(s, 0), true
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(msg), "rate limit") {
		return time.Now().Add(time.Minute), true
	}
	return time.Time{}, false
}

func (c *Client) recordRate(h http.Header) {
	limit, err1 := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, err2 := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, err3 := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if errors.Join(err1, err2, err3) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rate = &model.RateLimit{Limit: limit, Remaining: remaining, Reset: time.Unix(reset, 0).UTC()}
}

type user struct {
	Login string `json:"login"`
}

type apiRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Title      string    `json:"display_title"`
	Number     int       `json:"run_number"`
	Attempt    int       `json:"run_attempt"`
	WorkflowID int64     `json:"workflow_id"`
	Branch     string    `json:"head_branch"`
	SHA        string    `json:"head_sha"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	URL        string    `json:"html_url"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"run_started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Actor      *user     `json:"actor"`
	HeadRepo   *struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

// Fetch는 저장소 하나의 실행, 실패 Job, 배포 상태를 조회한다.
// 배포나 Job만 실패하면 부분 데이터로 처리하고, 요청 한도 오류는 항상 그대로 올린다.
func (c *Client) Fetch(ctx context.Context, ref model.RepoRef) (model.RepoData, error) {
	root := "/repos/" + url.PathEscape(ref.Owner) + "/" + url.PathEscape(ref.Name)
	var info struct {
		FullName      string `json:"full_name"`
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
		URL           string `json:"html_url"`
	}
	if err := c.get(ctx, root, &info); err != nil {
		return model.RepoData{}, err
	}
	data := model.RepoData{Ref: ref, Private: info.Private, URL: safeURL(info.URL), Branch: ref.Branch}
	if data.Branch == "" {
		data.Branch = info.DefaultBranch
	}

	active, err := c.activeWorkflows(ctx, root)
	if err != nil {
		return model.RepoData{}, err
	}
	var list struct {
		Runs []apiRun `json:"workflow_runs"`
	}
	q := url.Values{"branch": {data.Branch}, "per_page": {"100"}, "exclude_pull_requests": {"true"}}
	if err := c.get(ctx, root+"/actions/runs?"+q.Encode(), &list); err != nil {
		return model.RepoData{}, err
	}
	for _, r := range list.Runs {
		// branch 필터는 이름만 비교하므로 포크의 같은 이름 브랜치에서 온 PR도 섞여 나온다.
		fromFork := r.HeadRepo != nil && !strings.EqualFold(r.HeadRepo.FullName, info.FullName)
		if strings.HasPrefix(r.Event, "pull_request") || fromFork || active != nil && !active[r.WorkflowID] {
			continue
		}
		data.Runs = append(data.Runs, toRun(r))
	}
	if err := c.loadFailedJobs(ctx, root, ref.Key(), data.Runs); err != nil {
		return model.RepoData{}, err
	}

	data.Deployments, err = c.deployments(ctx, root)
	if err != nil {
		if fatal(ctx, err) {
			return model.RepoData{}, err
		}
		data.Deployments, data.DeploymentsError = nil, deploymentsMessage(err)
	}
	return data, nil
}

// fatal은 부분 실패로 넘기지 말고 조회 전체를 멈춰야 하는 오류인지 판단한다.
func fatal(ctx context.Context, err error) bool {
	_, limited := errors.AsType[*model.RateLimitError](err)
	return limited || ctx.Err() != nil
}

func deploymentsMessage(err error) string {
	if ae, ok := errors.AsType[*apiError](err); ok && (ae.status == http.StatusForbidden || ae.status == http.StatusNotFound) {
		return "배포 조회 권한이 없습니다. 토큰에 Deployments 읽기 권한을 추가하세요"
	}
	return err.Error()
}

// activeWorkflows는 활성 워크플로 ID를 돌려준다.
// 삭제되거나 비활성화된 워크플로의 마지막 실패가 영원히 "실패"로 남는 것을 막는 데 쓴다.
// 목록이 불완전하면 nil을 돌려주고 거르지 않는다.
func (c *Client) activeWorkflows(ctx context.Context, root string) (map[int64]bool, error) {
	var list struct {
		Total     int `json:"total_count"`
		Workflows []struct {
			ID    int64  `json:"id"`
			State string `json:"state"`
		} `json:"workflows"`
	}
	if err := c.get(ctx, root+"/actions/workflows?per_page=100", &list); err != nil {
		if fatal(ctx, err) {
			return nil, err
		}
		return nil, nil
	}
	if list.Total > len(list.Workflows) {
		return nil, nil
	}
	active := map[int64]bool{}
	for _, w := range list.Workflows {
		active[w.ID] = w.State == "active"
	}
	return active, nil
}

func toRun(r apiRun) model.Run {
	out := model.Run{
		ID: r.ID, Number: r.Number, Attempt: max(r.Attempt, 1), WorkflowID: r.WorkflowID, Workflow: r.Name,
		Title: r.Title, Branch: r.Branch, SHA: r.SHA, Event: r.Event, Status: r.Status, Conclusion: r.Conclusion,
		URL: safeURL(r.URL), CreatedAt: r.CreatedAt, StartedAt: r.StartedAt,
	}
	if r.Actor != nil {
		out.Actor = r.Actor.Login
	}
	if r.Status == "completed" {
		// 실행 목록에는 완료 시각이 없어 마지막 갱신 시각을 쓴다.
		out.CompletedAt = r.UpdatedAt
	}
	return out
}

// loadFailedJobs는 최근 실패와 워크플로별 최신 실패의 Job을 채운다.
// 완료된 실행 시도의 결과는 바뀌지 않으므로 한 번만 조회한다.
func (c *Client) loadFailedJobs(ctx context.Context, root, repoKey string, runs []model.Run) error {
	c.mu.Lock()
	known := c.jobs[repoKey]
	c.mu.Unlock()
	keep := map[string][]model.Job{}
	latest := report.LatestConclusive(runs)
	n := 0
	for i := range runs {
		r := &runs[i]
		if r.Outcome() != model.OutcomeFailure {
			continue
		}
		n++
		key := fmt.Sprintf("%d.%d", r.ID, r.Attempt)
		jobs, ok := known[key]
		if !ok {
			if n > recentFailures && latest[r.WorkflowID].ID != r.ID {
				continue
			}
			var err error
			if jobs, err = c.failedJobs(ctx, root, r.ID); err != nil {
				if fatal(ctx, err) {
					return err
				}
				continue // 다음 조회 때 다시 시도한다
			}
		}
		keep[key] = jobs
		r.JobsLoaded, r.FailedJobs = true, jobs
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs[repoKey] = keep
	return nil
}

func (c *Client) failedJobs(ctx context.Context, root string, runID int64) ([]model.Job, error) {
	out := []model.Job{}
	for page := 1; page <= maxJobPages; page++ {
		var list struct {
			Jobs []struct {
				Name        string       `json:"name"`
				Conclusion  string       `json:"conclusion"`
				URL         string       `json:"html_url"`
				StartedAt   time.Time    `json:"started_at"`
				CompletedAt time.Time    `json:"completed_at"`
				Steps       []model.Step `json:"steps"`
			} `json:"jobs"`
		}
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100&page=%d", root, runID, page)
		if err := c.get(ctx, path, &list); err != nil {
			return nil, err
		}
		for _, j := range list.Jobs {
			if j.Conclusion != "failure" && j.Conclusion != "timed_out" {
				continue
			}
			job := model.Job{Name: j.Name, Conclusion: j.Conclusion, URL: safeURL(j.URL), FailedSteps: stepsWith(j.Steps, "failure", "timed_out")}
			if len(job.FailedSteps) == 0 && j.Conclusion == "timed_out" {
				job.FailedSteps = stepsWith(j.Steps, "cancelled") // 시간 초과로 중단된 단계
			}
			if j.CompletedAt.After(j.StartedAt) {
				job.DurationSec = int64(j.CompletedAt.Sub(j.StartedAt) / time.Second)
			}
			out = append(out, job)
		}
		if len(list.Jobs) < 100 {
			break
		}
	}
	return out, nil
}

func stepsWith(steps []model.Step, conclusions ...string) []model.Step {
	out := []model.Step{}
	for _, s := range steps {
		for _, c := range conclusions {
			if s.Conclusion == c {
				out = append(out, s)
			}
		}
	}
	return out
}

// deployments는 환경별 최신 배포 1건의 상태를 돌려준다. PR 미리보기 같은 임시 환경은 제외한다.
func (c *Client) deployments(ctx context.Context, root string) ([]model.Deployment, error) {
	var list []struct {
		ID          int64     `json:"id"`
		Environment string    `json:"environment"`
		Transient   bool      `json:"transient_environment"`
		Ref         string    `json:"ref"`
		SHA         string    `json:"sha"`
		Creator     *user     `json:"creator"`
		CreatedAt   time.Time `json:"created_at"`
	}
	if err := c.get(ctx, root+"/deployments?per_page=100", &list); err != nil {
		return nil, err
	}
	out := []model.Deployment{}
	seen := map[string]bool{}
	for _, d := range list {
		if d.Transient || seen[d.Environment] || len(out) == maxEnvironments {
			continue
		}
		seen[d.Environment] = true
		dep := model.Deployment{ID: d.ID, Environment: d.Environment, State: "pending", Ref: d.Ref, SHA: d.SHA, CreatedAt: d.CreatedAt, UpdatedAt: d.CreatedAt}
		if d.Creator != nil {
			dep.Creator = d.Creator.Login
		}
		var statuses []struct {
			ID        int64     `json:"id"`
			State     string    `json:"state"`
			LogURL    string    `json:"log_url"`
			TargetURL string    `json:"target_url"`
			CreatedAt time.Time `json:"created_at"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s/deployments/%d/statuses?per_page=100", root, d.ID), &statuses); err != nil {
			return nil, err
		}
		var latest int64
		for _, s := range statuses {
			if s.ID <= latest {
				continue
			}
			latest = s.ID
			dep.State, dep.UpdatedAt = s.State, s.CreatedAt
			if dep.URL = safeURL(s.LogURL); dep.URL == "" {
				dep.URL = safeURL(s.TargetURL)
			}
		}
		out = append(out, dep)
	}
	return out, nil
}

// safeURL은 화면에 링크로 넣어도 되는 http(s) 주소만 통과시킨다.
func safeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return raw
}
