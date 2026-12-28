// Package demo는 공개 데모에 쓰는 가상 데이터를 만든다.
//
// 이 패키지는 설정, 토큰, 네트워크 코드를 가져오지 않으며 테스트가 이를 강제한다.
// 모든 소유자, 저장소, 사람, 커밋은 지어낸 것이다. 실제 GitHub 주소와 혼동되지 않도록 링크도 만들지 않는다.
package demo

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

// Owner는 가상 조직 이름이다.
const Owner = "acme-demo"

const (
	pastRuns   = 60
	warmupSpan = 8 * time.Hour
	warmupStep = 10 * time.Minute
)

type failure struct {
	job, step  string
	number     int
	conclusion string
}

// workflow는 anchor를 기준으로 period마다 실행된다.
// k=0이 anchor 시점의 최신 실행이고 음수는 과거, 양수는 앞으로 일어날 실행이다.
type workflow struct {
	name   string
	offset time.Duration // k=0 실행의 시작 시각 (anchor 기준)
	period time.Duration
	dur    time.Duration // 대기를 포함한 전체 시간
	queue  time.Duration // 실행 초반에 대기하는 시간
	number int           // k=0의 실행 번호
	event  string
	fail   failure
	fails  func(k int) bool
	cancel func(k int) bool
}

type deployment struct {
	env, ref   string
	start, end time.Duration // anchor 기준. end 이후 state가 된다
	state      string
	actions    bool // GitHub 배포 기록 없이 Actions 단계에서 배포하는 경우
}

type repo struct {
	name        string
	private     bool
	err         string // 조회 실패를 보여 줄 메시지 코드
	workflows   []workflow
	unconfirmed []model.WorkflowRef
	deploys     []deployment // 오래된 순서
}

func at(ks ...int) func(int) bool { return func(k int) bool { return slices.Contains(ks, k) } }

var repos = []repo{
	{
		name: "storefront-web",
		workflows: []workflow{
			// 직전 CI #1284의 실패는 #1285가 대기하고 실행되는 동안에도 남는다.
			{name: "CI", offset: -time.Minute, period: 95 * time.Minute, dur: 9 * time.Minute, queue: 3 * time.Minute, number: 1285, event: "push",
				fail: failure{"e2e (chromium)", "Run checkout scenario", 7, "failure"}, fails: at(-1, -8, -16, -17), cancel: at(-5)},
			{name: "Lint", offset: -time.Minute, period: 95 * time.Minute, dur: 2 * time.Minute, number: 1302, event: "push",
				fail: failure{"eslint", "Run eslint", 4, "failure"}, fails: at(-12)},
		},
		deploys: []deployment{
			{env: "production", ref: "v2.14.0", start: -29 * time.Hour, end: -29*time.Hour + 6*time.Minute, state: "success"},
			{env: "staging", ref: "main", start: -5 * time.Hour, end: -5*time.Hour + 4*time.Minute, state: "success"},
			{env: "staging", ref: "main", start: -124 * time.Minute, end: -121 * time.Minute, state: "failure"},
		},
	},
	{
		name: "payments-api", private: true,
		workflows: []workflow{
			{name: "Build and test", offset: -48 * time.Minute, period: 140 * time.Minute, dur: 6 * time.Minute, number: 862, event: "push",
				fail: failure{"unit", "go test ./...", 5, "failure"}, fails: at(-22)},
		},
		deploys: []deployment{
			{env: "production", ref: "v5.3.1", start: -44 * time.Minute, end: -39 * time.Minute, state: "success"},
			{env: "staging", ref: "main", start: -47 * time.Minute, end: -45 * time.Minute, state: "success"},
		},
	},
	{
		name: "mobile-app",
		workflows: []workflow{
			{name: "iOS build", offset: -14 * time.Minute, period: 170 * time.Minute, dur: 27 * time.Minute, number: 417, event: "push",
				fail: failure{"simulator-tests", "Run UI tests", 9, "failure"}, fails: at(-2, -5, -6, -10, -13, -19, -21, -28)},
			{name: "Android build", offset: -14 * time.Minute, period: 170 * time.Minute, dur: 18 * time.Minute, number: 420, event: "push",
				fail: failure{"gradle", "assembleRelease", 6, "failure"}, fails: at(-9, -17)},
		},
		// 빌드는 성공했지만 배포 단계는 건너뛴 경우
		deploys: []deployment{{env: "store-upload", ref: "main", start: -184 * time.Minute, end: -166 * time.Minute, state: "skipped", actions: true}},
	},
	{
		name: "notification-worker",
		workflows: []workflow{
			// 데모를 켠 뒤 약 30초에 실패하고 몇 분 뒤 복구되어, 알림 동작을 바로 볼 수 있다.
			{name: "CI", offset: -20 * time.Second, period: 4 * time.Minute, dur: 90 * time.Second, number: 3051, event: "push",
				fail:  failure{"integration", "Check message queue", 5, "failure"},
				fails: func(k int) bool { return k == -31 || k >= 0 && k%5 == 0 }},
		},
		deploys: []deployment{
			{env: "production", ref: "main", start: -26 * time.Hour, end: -26*time.Hour + 3*time.Minute, state: "success"},
			{env: "edge-worker", ref: "main", start: -264 * time.Second, end: -170 * time.Second, state: "success", actions: true},
		},
	},
	{
		name: "infra-terraform", private: true,
		workflows: []workflow{
			{name: "Plan and apply", offset: -33 * time.Minute, period: 11 * time.Hour, dur: 12 * time.Minute, number: 233, event: "push",
				fail: failure{"plan", "terraform validate", 3, "failure"}, fails: at(-3, -12)},
		},
		unconfirmed: []model.WorkflowRef{{ID: 599, Name: "Monthly drift check"}},
		deploys: []deployment{
			{env: "staging", ref: "main", start: -20 * time.Minute, end: -11 * time.Minute, state: "success"},
			{env: "production", ref: "main", start: -6 * time.Minute, end: 9 * time.Minute, state: "success"},
		},
	},
	{
		name: "data-pipeline", private: true,
		workflows: []workflow{
			{name: "Nightly validation", offset: -190 * time.Minute, period: 24 * time.Hour, dur: 60 * time.Minute, number: 118, event: "schedule",
				fail: failure{"validate-partitions", "Check partition integrity", 6, "timed_out"}, fails: at(0, -8)},
			{name: "CI", offset: -7 * time.Hour, period: 9 * time.Hour, dur: 5 * time.Minute, number: 540, event: "push",
				fail: failure{"pytest", "Run unit tests", 5, "failure"}, fails: at(-14)},
		},
	},
	{
		name: "docs-site",
		workflows: []workflow{
			{name: "Publish", offset: -11 * time.Hour, period: 31 * time.Hour, dur: 75 * time.Second, number: 96, event: "push", fails: at()},
		},
		deploys: []deployment{{env: "github-pages", ref: "main", start: -11 * time.Hour, end: -11*time.Hour + time.Minute, state: "success"}},
	},
	{name: "legacy-batch", private: true, err: model.MsgNotFound},
}

// 커밋 제목과 단계 이름은 화면 언어와 관계없이 그대로 보이는 데이터이므로 영어로 쓴다.
var titles = []string{
	"Recalculate cart total on quantity change", "Bump dependencies", "Use exponential backoff for retries", "Add request ID to logs",
	"Handle empty responses", "Tidy up config loading order", "Fix cache expiry condition", "Remove redundant query", "Tighten input validation", "Fix time zone conversion",
}

var actors = []string{"demo-minji", "demo-haru", "demo-alex", "demo-bot"}

// Refs는 데모에 등록된 가상 저장소 목록이다.
func Refs() []model.RepoRef {
	out := make([]model.RepoRef, len(repos))
	for i, r := range repos {
		out[i] = model.RepoRef{Owner: Owner, Name: r.name}
	}
	return out
}

// Source는 시각에 따라 결정되는 가상 데이터를 돌려준다.
type Source struct {
	anchor time.Time

	mu     sync.Mutex
	frozen time.Time
}

func New(anchor time.Time) *Source { return &Source{anchor: anchor.UTC().Truncate(time.Second)} }

// Now는 데모의 현재 시각이다. Freeze로 고정하지 않았으면 실제 시각이다.
func (s *Source) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.frozen.IsZero() {
		return time.Now().UTC()
	}
	return s.frozen
}

// Freeze는 시각을 고정한다. 0 값을 넣으면 실제 시각으로 돌아간다.
func (s *Source) Freeze(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frozen = t
}

// Warmup은 지난 몇 시간을 빠르게 재생해 알림 기록을 채운다. 끝나면 anchor 시각에 멈춘 상태다.
func (s *Source) Warmup(ctx context.Context, poll func(context.Context)) {
	for t := s.anchor.Add(-warmupSpan); !t.After(s.anchor); t = t.Add(warmupStep) {
		s.Freeze(t)
		poll(ctx)
	}
}

func (s *Source) RateLimit() *model.RateLimit { return nil }

func (s *Source) Fetch(_ context.Context, ref model.RepoRef) (model.RepoData, error) {
	i := slices.IndexFunc(repos, func(r repo) bool { return r.name == ref.Name && ref.Owner == Owner })
	if i < 0 {
		return model.RepoData{}, errors.New("데모에 없는 저장소입니다")
	}
	r := repos[i]
	if r.err != "" {
		return model.RepoData{}, model.NewProblem(r.err, "")
	}
	now := s.Now()
	data := model.RepoData{Ref: ref, Private: r.private, Branch: "main", Unconfirmed: r.unconfirmed}
	for wi, w := range r.workflows {
		data.Runs = append(data.Runs, s.runs(r.name, int64(i+1)*100+int64(wi), w, now)...)
	}
	slices.SortStableFunc(data.Runs, func(a, b model.Run) int { return b.CreatedAt.Compare(a.CreatedAt) })
	data.Deployments = s.deployments(int64(i+1)*100, r, now)
	return data, nil
}

func (s *Source) runs(name string, wfID int64, w workflow, now time.Time) []model.Run {
	first := s.anchor.Add(w.offset)
	latest := int(now.Sub(first) / w.period)
	if now.Before(first) {
		latest-- // 정수 나눗셈은 0 쪽으로 버리므로 과거는 한 칸 더 뺀다
	}
	out := []model.Run{}
	for k := latest; k > latest-pastRuns; k-- {
		start := first.Add(time.Duration(k) * w.period)
		h := hash(name, k) // 같은 커밋이 여러 워크플로를 실행한 것처럼 보이도록 저장소 이름만 쓴다
		run := model.Run{
			ID: wfID*1_000_000 + int64(k) + 500_000, Number: w.number + k, Attempt: 1, WorkflowID: wfID, Workflow: w.name,
			Title: titles[h%uint32(len(titles))], Branch: "main", SHA: fmt.Sprintf("%08x%08x", h, h^0x9e3779b9),
			Event: w.event, Actor: actors[h>>8%uint32(len(actors))], Status: "in_progress", CreatedAt: start, StartedAt: start,
		}
		if w.event == "schedule" {
			run.Title, run.Actor = w.name, "demo-bot"
		}
		failed := w.fails(k)
		dur := w.dur + w.dur*time.Duration(int(hash(w.name+name, k)%31)-15)/100
		if failed && w.fail.conclusion == "failure" {
			dur = dur * 7 / 10
		}
		if end := start.Add(dur.Truncate(time.Second)); !now.Before(end) {
			run.Status, run.CompletedAt, run.Conclusion = "completed", end, "success"
			switch {
			case failed:
				run.Conclusion, run.JobsLoaded = "failure", true
				run.FailedJobs = []model.Job{{
					Name: w.fail.job, Conclusion: w.fail.conclusion, DurationSec: int64(dur/time.Second) * 9 / 10,
					FailedSteps: []model.Step{{Number: w.fail.number, Name: w.fail.step, Conclusion: w.fail.conclusion}},
				}}
			case w.cancel != nil && w.cancel(k):
				run.Conclusion = "cancelled"
			}
		} else if now.Before(start.Add(w.queue)) {
			run.Status = "queued"
		}
		out = append(out, run)
	}
	return out
}

func (s *Source) deployments(base int64, r repo, now time.Time) []model.Deployment {
	latest := map[string]model.Deployment{}
	order := []string{}
	for i, d := range r.deploys {
		start, end := s.anchor.Add(d.start), s.anchor.Add(d.end)
		if now.Before(start) {
			continue
		}
		if _, ok := latest[d.env]; !ok {
			order = append(order, d.env)
		}
		h := hash(r.name+d.env, i)
		dep := model.Deployment{ID: fmt.Sprint(base + int64(i)), Source: model.DeployFromGitHub, Environment: d.env, State: "in_progress", Ref: d.ref, SHA: fmt.Sprintf("%08x", h), Creator: actors[h%uint32(len(actors))], CreatedAt: start, UpdatedAt: start}
		if d.actions {
			dep.Source = model.DeployFromActions
		}
		if !now.Before(end) {
			dep.State, dep.UpdatedAt = d.state, end
		}
		latest[d.env] = dep
	}
	out := []model.Deployment{}
	for _, env := range order {
		out = append(out, latest[env])
	}
	return out
}

func hash(s string, k int) uint32 {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s:%d", s, k)
	return h.Sum32()
}
