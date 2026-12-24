// Package alert는 연속된 조회 결과를 비교해 알림 이벤트를 만든다. 전송은 하지 않는다.
package alert

import (
	"fmt"
	"slices"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
)

// maxAge보다 오래전에 끝난 실패는 알리지 않는다.
// 모니터가 오래 꺼져 있다가 켜졌을 때 지난 실패가 한꺼번에 쏟아지는 것을 막는다.
const maxAge = 24 * time.Hour

const maxSeenDeploys = 100

// State는 저장소 하나에 대해 이미 처리한 내용이다. 재시작해도 유지되도록 파일에 저장한다.
type State struct {
	RunsReady bool `json:"runs_ready"`
	// SeenRuns는 처리한 실행과 완료 시각이다. 조회 창에서 빠졌다가 다시 나타나도 또 알리지 않도록 maxAge 동안 유지한다.
	SeenRuns     map[string]time.Time `json:"seen_runs,omitempty"`
	Last         map[int64]LastSeen   `json:"last,omitempty"`         // 키는 워크플로 ID
	DeploysReady bool                 `json:"deploys_ready"`          // GitHub 배포 기록을 한 번이라도 조회했는지
	SeenDeploys  []string             `json:"seen_deploys,omitempty"` // 실패로 처리한 배포 ID
}

type LastSeen struct {
	RunKey    string    `json:"run_key"`
	CreatedAt time.Time `json:"created_at"`
	Failing   bool      `json:"failing"`
}

func runKey(r model.Run) string { return fmt.Sprintf("%d.%d", r.ID, r.Attempt) }

// Detect는 새 데이터에서 알려야 할 이벤트를 오래된 순서로 돌려준다.
// 첫 조회는 기준점으로만 쓰고 이벤트를 만들지 않는다. prev는 수정하지 않는다.
func Detect(prev State, data model.RepoData, now time.Time) (State, []model.Event) {
	next := State{
		RunsReady: true, SeenRuns: map[string]time.Time{}, Last: map[int64]LastSeen{},
		DeploysReady: prev.DeploysReady || data.DeploymentsError.IsZero(), SeenDeploys: slices.Clone(prev.SeenDeploys),
	}
	for key, done := range prev.SeenRuns {
		if now.Sub(done) <= maxAge {
			next.SeenRuns[key] = done
		}
	}
	events := []model.Event{}

	// 순서가 뒤바뀌어 끝나는 실행도 놓치지 않도록 "마지막 ID"가 아니라 본 실행의 집합으로 비교한다.
	for _, r := range slices.Backward(data.Runs) {
		if !r.Conclusive() {
			continue
		}
		key := runKey(r)
		_, seen := prev.SeenRuns[key]
		next.SeenRuns[key] = r.CompletedAt
		if !prev.RunsReady || r.Outcome() != model.OutcomeFailure || seen || now.Sub(r.CompletedAt) > maxAge {
			continue
		}
		events = append(events, runEvent(model.EventCIFailure, data, r))
	}

	for id, last := range prev.Last {
		next.Last[id] = last
	}
	for id, r := range report.LatestConclusive(data.Runs) {
		last, known := prev.Last[id]
		// 최신 실패를 재실행하는 동안에는 더 오래된 실행이 "최신 완료"로 보인다. 이때는 판단을 미룬다.
		if known && r.CreatedAt.Before(last.CreatedAt) {
			continue
		}
		failing := r.Outcome() == model.OutcomeFailure
		next.Last[id] = LastSeen{RunKey: runKey(r), CreatedAt: r.CreatedAt, Failing: failing}
		if known && last.Failing && !failing {
			events = append(events, runEvent(model.EventCIRecovery, data, r))
		}
	}

	for _, d := range data.Deployments {
		if !d.Failed() || slices.Contains(prev.SeenDeploys, d.ID) {
			continue
		}
		next.SeenDeploys = append(next.SeenDeploys, d.ID)
		ready := prev.DeploysReady
		if d.Source == model.DeployFromActions {
			ready = prev.RunsReady // 실행 목록에서 나온 결과이므로 배포 기록 조회 권한과 무관하다
		}
		if ready && now.Sub(d.UpdatedAt) <= maxAge {
			events = append(events, deployEvent(data, d))
		}
	}
	if extra := len(next.SeenDeploys) - maxSeenDeploys; extra > 0 {
		next.SeenDeploys = slices.Delete(next.SeenDeploys, 0, extra)
	}

	slices.SortStableFunc(events, func(a, b model.Event) int { return a.OccurredAt.Compare(b.OccurredAt) })
	return next, events
}

func runEvent(kind model.EventKind, data model.RepoData, r model.Run) model.Event {
	return model.Event{
		ID: fmt.Sprintf("%s:%s:%s", kind, data.Ref.Key(), runKey(r)), Kind: kind,
		RepoKey: data.Ref.Key(), Repo: data.Ref.FullName(), Private: data.Private,
		Workflow: r.Workflow, RunNumber: r.Number, Attempt: r.Attempt,
		Branch: r.Branch, SHA: r.SHA, Title: r.Title, Actor: r.Actor, URL: r.URL,
		FailedJobs: r.FailedJobs, Truncated: r.JobsTruncated, OccurredAt: r.CompletedAt,
	}
}

func deployEvent(data model.RepoData, d model.Deployment) model.Event {
	return model.Event{
		ID: fmt.Sprintf("%s:%s:%s", model.EventDeployFailure, data.Ref.Key(), d.ID), Kind: model.EventDeployFailure,
		RepoKey: data.Ref.Key(), Repo: data.Ref.FullName(), Private: data.Private,
		Environment: d.Environment, Branch: d.Ref, SHA: d.SHA, Actor: d.Creator, URL: d.URL,
		OccurredAt: d.UpdatedAt,
	}
}
