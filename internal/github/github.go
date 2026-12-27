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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

const (
	recentFailures   = 10 // 실패 Job까지 조회할 최근 실패 실행 수
	maxEnvironments  = 8
	maxJobPages      = 5
	maxWorkflowPages = 5
	workflowRuns     = 30 // 조회 창에 없는 워크플로를 따로 확인할 때 볼 실행 수
	maxBody          = 20 << 20
	cacheTTL         = time.Hour
)

type Client struct {
	// DeployRules는 저장소 키별 배포 확인 규칙이다. 첫 조회 전에 설정한다.
	DeployRules map[string][]model.DeployRule

	base  string
	token secret.Value
	http  *http.Client

	mu    sync.Mutex
	cache map[string]cached             // 요청 경로 → ETag 응답
	jobs  map[string]map[string]jobList // 저장소 키 → 실행 키 → Job
	rate  *model.RateLimit
}

type cached struct {
	etag string
	body []byte
	used time.Time
}

func New(base string, token secret.Value) *Client {
	c := &Client{base: base, token: token, cache: map[string]cached{}, jobs: map[string]map[string]jobList{}}
	c.http = &http.Client{
		Timeout: 20 * time.Second,
		// 저장소 이름 변경에 따른 같은 호스트의 이동만 따라간다.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
				return errors.New("refused redirect to another host")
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

func (e *apiError) Error() string { return e.Message().String() }

func (e *apiError) Message() model.Message {
	switch e.status {
	case http.StatusUnauthorized:
		return model.Message{Code: model.MsgAuth}
	case http.StatusForbidden:
		return model.Message{Code: model.MsgForbidden}
	case http.StatusNotFound:
		return model.Message{Code: model.MsgNotFound}
	default:
		return model.Message{Code: model.MsgHTTPStatus, Arg: strconv.Itoa(e.status)}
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
		return model.NewProblem(model.MsgNetwork, err.Error())
	}
	defer resp.Body.Close()
	c.recordRate(resp.Header)
	if info, ok := out.(*repoInfo); ok && resp.Request.URL.Path != req.URL.Path {
		info.redirect = resp.Request.URL.Path
	}

	switch {
	case resp.StatusCode == http.StatusNotModified && hit:
		prev.used = time.Now()
		c.store(path, prev)
		return json.Unmarshal(prev.body, out)
	case resp.StatusCode == http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		if err != nil {
			return model.NewProblem(model.MsgNetwork, err.Error())
		}
		if err := json.Unmarshal(body, out); err != nil {
			return model.NewProblem(model.MsgBadResponse, err.Error())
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

type repoInfo struct {
	model.RepoIdentity
	Private       *bool           `json:"private"`
	Visibility    json.RawMessage `json:"visibility"`
	DefaultBranch string          `json:"default_branch"`
	URL           string          `json:"html_url"`
	redirect      string
}

// Fetch는 저장소 하나의 실행, 실패 Job, 배포 상태를 조회한다.
// 배포나 Job만 실패하면 부분 데이터로 처리하고, 요청 한도 오류는 항상 그대로 올린다.
func (c *Client) Fetch(ctx context.Context, ref model.RepoRef) (model.RepoData, error) {
	root := "/repos/" + url.PathEscape(ref.Owner) + "/" + url.PathEscape(ref.Name)
	var info repoInfo
	if err := c.get(ctx, root, &info); err != nil {
		return model.RepoData{}, err
	}
	if info.redirect != "" {
		// 301의 최종 대상과 본문이 다르면 다른 저장소의 공개 여부를 적용하지 않는다.
		base, err := url.Parse(c.base)
		if err != nil || (info.redirect != base.Path+"/repositories/"+strconv.FormatInt(info.ID, 10) &&
			!strings.EqualFold(info.redirect, base.Path+"/repos/"+info.FullName)) {
			return model.RepoData{}, model.NewProblem(model.MsgBadResponse, "repository")
		}
	}
	// 이후 조회에 실패해도 같은 저장소의 다른 등록 건을 보호할 수 있도록 식별자를 돌려준다.
	data := model.RepoData{Ref: ref, Identity: info.RepoIdentity, URL: safeURL(info.URL), Branch: ref.Branch}
	if info.Private == nil {
		return data, model.NewProblem(model.MsgBadResponse, "private")
	}
	// visibility를 제공했다면 명시적인 public만 허용한다. internal, null, 알 수 없는 값도 보호한다.
	data.Private = *info.Private || info.Visibility != nil && string(info.Visibility) != `"public"`
	if data.Branch == "" {
		data.Branch = info.DefaultBranch
	}

	active, err := c.activeWorkflows(ctx, root)
	if err != nil && fatal(ctx, err) {
		return data, err
	}
	known := err == nil
	src := runSource{root: root, repo: info.FullName}
	list, err := c.listRuns(ctx, src, "/actions/runs", data.Branch, 100)
	if err != nil {
		return data, err
	}
	for _, r := range list.runs {
		// 삭제되거나 비활성화된 워크플로의 마지막 실패가 영원히 "실패"로 남지 않게 한다.
		if !known || slices.ContainsFunc(active, func(w workflow) bool { return w.ID == r.WorkflowID }) {
			data.Runs = append(data.Runs, r)
		}
	}
	if !list.complete {
		if err := c.fillMissing(ctx, src, active, known, &data); err != nil {
			return data, err
		}
	}

	c.mu.Lock()
	prev := c.jobs[ref.Key()]
	c.mu.Unlock()
	jobs := &jobStore{client: c, root: root, prev: prev, keep: map[string]jobList{}}
	if err := jobs.loadFailures(ctx, data.Runs); err != nil {
		return data, err
	}

	data.Deployments, err = c.deployments(ctx, root)
	if err != nil {
		if fatal(ctx, err) {
			return data, err
		}
		data.Deployments, data.DeploymentsError = nil, deploymentsMessage(err)
	}
	for _, rule := range c.DeployRules[ref.Key()] {
		d, err := c.checkDeploy(ctx, src, rule, active, known, data, jobs)
		if err != nil {
			return data, err
		}
		data.Deployments = append(data.Deployments, d)
	}

	c.mu.Lock()
	c.jobs[ref.Key()] = jobs.keep
	c.mu.Unlock()
	return data, nil
}

// runSource는 실행 목록을 조회할 저장소다.
type runSource struct{ root, repo string }

type runList struct {
	runs     []model.Run
	complete bool // 조건에 맞는 실행을 빠짐없이 받았는지
}

// listRuns는 path의 실행을 최신순으로 조회한다. branch가 비어 있으면 모든 브랜치와 태그를 본다.
func (c *Client) listRuns(ctx context.Context, src runSource, path, branch string, limit int) (runList, error) {
	var resp struct {
		Total int      `json:"total_count"`
		Runs  []apiRun `json:"workflow_runs"`
	}
	q := url.Values{"per_page": {strconv.Itoa(limit)}, "exclude_pull_requests": {"true"}}
	if branch != "" {
		q.Set("branch", branch)
	}
	if err := c.get(ctx, src.root+path+"?"+q.Encode(), &resp); err != nil {
		return runList{}, err
	}
	out := runList{complete: resp.Total <= len(resp.Runs)}
	for _, r := range resp.Runs {
		// branch 필터는 이름만 비교하므로 포크의 같은 이름 브랜치에서 온 PR도 섞여 나온다.
		fromFork := r.HeadRepo != nil && !strings.EqualFold(r.HeadRepo.FullName, src.repo)
		if !strings.HasPrefix(r.Event, "pull_request") && !fromFork {
			out.runs = append(out.runs, toRun(r))
		}
	}
	return out, nil
}

// fillMissing은 자주 도는 워크플로에 밀려 최근 실행 목록에 나타나지 않은 워크플로를 하나씩 조회한다.
// 그래도 결과를 알 수 없으면 Unconfirmed에 남겨 저장소가 정상으로 보이지 않게 한다.
func (c *Client) fillMissing(ctx context.Context, src runSource, active []workflow, known bool, data *model.RepoData) error {
	if !known {
		data.Unconfirmed = append(data.Unconfirmed, model.WorkflowRef{})
		return nil
	}
	latest := report.LatestConclusive(data.Runs)
	for _, w := range active {
		if _, ok := latest[w.ID]; ok {
			continue
		}
		list, err := c.listRuns(ctx, src, fmt.Sprintf("/actions/workflows/%d/runs", w.ID), data.Branch, workflowRuns)
		if err != nil && fatal(ctx, err) {
			return err
		}
		for _, r := range list.runs {
			if !slices.ContainsFunc(data.Runs, func(x model.Run) bool { return x.ID == r.ID }) {
				data.Runs = append(data.Runs, r)
			}
		}
		// 모든 실행을 봤는데 완료된 것이 없다면 이 브랜치에서 판정할 대상이 아니다.
		if err != nil || !list.complete && !slices.ContainsFunc(list.runs, model.Run.Conclusive) {
			data.Unconfirmed = append(data.Unconfirmed, model.WorkflowRef{ID: w.ID, Name: w.Name})
		}
	}
	slices.SortStableFunc(data.Runs, func(a, b model.Run) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return nil
}

// fatal은 부분 실패로 넘기지 말고 조회 전체를 멈춰야 하는 오류인지 판단한다.
func fatal(ctx context.Context, err error) bool {
	_, limited := errors.AsType[*model.RateLimitError](err)
	return limited || ctx.Err() != nil
}

func deploymentsMessage(err error) model.Message {
	if ae, ok := errors.AsType[*apiError](err); ok && (ae.status == http.StatusForbidden || ae.status == http.StatusNotFound) {
		return model.Message{Code: model.MsgDeploymentsForbidden}
	}
	return model.MessageOf(err)
}

type workflow struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

var errTooManyWorkflows = errors.New("워크플로가 너무 많습니다")

// activeWorkflows는 활성 워크플로를 모두 돌려준다. 빠짐없이 확인하지 못하면 오류다.
func (c *Client) activeWorkflows(ctx context.Context, root string) ([]workflow, error) {
	out := []workflow{}
	for page := 1; page <= maxWorkflowPages; page++ {
		var list struct {
			Total     int        `json:"total_count"`
			Workflows []workflow `json:"workflows"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s/actions/workflows?per_page=100&page=%d", root, page), &list); err != nil {
			return nil, err
		}
		for _, w := range list.Workflows {
			if w.State == "active" {
				out = append(out, w)
			}
		}
		if len(list.Workflows) < 100 || page*100 >= list.Total {
			return out, nil
		}
	}
	return nil, errTooManyWorkflows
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
		dep := model.Deployment{ID: strconv.FormatInt(d.ID, 10), Source: model.DeployFromGitHub, Environment: d.Environment, State: "pending", Ref: d.Ref, SHA: d.SHA, CreatedAt: d.CreatedAt, UpdatedAt: d.CreatedAt}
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
