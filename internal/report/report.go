// Package report는 원본 실행 데이터를 화면에 보여 줄 상태로 집계한다. 순수 함수만 둔다.
package report

import (
	"slices"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

// maxListedRuns는 스냅샷에 담는 저장소별 실행 수의 상한이다. 집계 범위(window)와는 별개다.
const maxListedRuns = 30

// Build는 저장소 하나의 상태를 만든다. data.Runs는 최신순이어야 한다.
// window는 성공률과 소요 시간을 계산할 완료 실행(성공 또는 실패) 수다.
func Build(data model.RepoData, window int, now time.Time) model.RepoStatus {
	st := model.RepoStatus{
		Key: data.Ref.Key(), Owner: data.Ref.Owner, Name: data.Ref.Name,
		Branch: data.Branch, Visibility: model.VisibilityOf(data.Private), URL: data.URL,
		FetchedAt:        now,
		Health:           model.HealthUnknown,
		Workflows:        workflows(data.Runs, data.Unconfirmed, window),
		Runs:             append([]model.Run{}, data.Runs[:min(len(data.Runs), maxListedRuns)]...),
		Deployments:      append([]model.Deployment{}, data.Deployments...),
		DeploymentsError: data.DeploymentsError,
		Stats:            stats(data.Runs, window),
	}
	// 워크플로마다 평소 시간이 달라 섞은 중앙값은 의미가 없다. 전체를 기다리는 시간에 가까운 가장 긴 값을 쓴다.
	st.MedianDurationSec = nil
	for _, w := range st.Workflows {
		if w.MedianDurationSec != nil && (st.MedianDurationSec == nil || *w.MedianDurationSec > *st.MedianDurationSec) {
			st.MedianDurationSec = w.MedianDurationSec
		}
		st.Running = st.Running || w.Running
		if healthRank(w.Health) < healthRank(st.Health) {
			st.Health = w.Health
		}
	}
	return st
}

// LatestConclusive는 워크플로별로 판정 근거가 되는 최신 완료 실행을 돌려준다.
func LatestConclusive(runs []model.Run) map[int64]model.Run {
	latest := map[int64]model.Run{}
	for _, r := range runs {
		if _, ok := latest[r.WorkflowID]; !ok && r.Conclusive() {
			latest[r.WorkflowID] = r
		}
	}
	return latest
}

func workflows(runs []model.Run, unconfirmed []model.WorkflowRef, window int) []model.WorkflowStatus {
	latest := LatestConclusive(runs)
	byID := map[int64][]model.Run{}
	order := []int64{}
	for _, r := range runs {
		if _, ok := byID[r.WorkflowID]; !ok {
			order = append(order, r.WorkflowID)
		}
		byID[r.WorkflowID] = append(byID[r.WorkflowID], r)
	}
	out := []model.WorkflowStatus{}
	for _, id := range order {
		w := model.WorkflowStatus{ID: id, Name: byID[id][0].Workflow, Health: model.HealthUnknown, Stats: stats(byID[id], window)}
		for _, r := range byID[id] {
			w.Running = w.Running || r.Outcome() == model.OutcomeActive
		}
		if r, ok := latest[id]; ok {
			w.Latest = &r
			w.Health = model.HealthPassing
			if r.Outcome() == model.OutcomeFailure {
				w.Health = model.HealthFailing
			}
		}
		if slices.ContainsFunc(unconfirmed, func(u model.WorkflowRef) bool { return u.ID == id }) {
			w.Health = model.HealthUnconfirmed
		}
		out = append(out, w)
	}
	for _, u := range unconfirmed {
		if _, ok := byID[u.ID]; !ok {
			out = append(out, model.WorkflowStatus{ID: u.ID, Name: u.Name, Health: model.HealthUnconfirmed})
		}
	}
	slices.SortStableFunc(out, func(a, b model.WorkflowStatus) int { return healthRank(a.Health) - healthRank(b.Health) })
	return out
}

func healthRank(h model.Health) int {
	switch h {
	case model.HealthFailing:
		return 0
	case model.HealthUnconfirmed: // 일부를 확인하지 못했으면 나머지가 성공이어도 정상으로 보지 않는다
		return 1
	case model.HealthPassing:
		return 2
	default:
		return 3
	}
}

func stats(runs []model.Run, window int) model.Stats {
	var s model.Stats
	var secs []int64
	for _, r := range runs {
		if s.Conclusive == window {
			break
		}
		if !r.Conclusive() {
			continue
		}
		s.Conclusive++
		if r.Outcome() == model.OutcomeSuccess {
			s.Succeeded++
			secs = append(secs, int64(r.Duration()/time.Second))
		}
	}
	if s.Conclusive > 0 {
		rate := float64(s.Succeeded) / float64(s.Conclusive)
		s.SuccessRate = &rate
	}
	if n := len(secs); n > 0 {
		slices.Sort(secs)
		m := secs[n/2]
		if n%2 == 0 {
			m = (secs[n/2-1] + secs[n/2]) / 2
		}
		s.MedianDurationSec = &m
	}
	return s
}
