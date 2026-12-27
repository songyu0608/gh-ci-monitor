package github

import (
	"context"
	"fmt"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
)

type apiJob struct {
	Name        string       `json:"name"`
	Conclusion  string       `json:"conclusion"`
	URL         string       `json:"html_url"`
	StartedAt   time.Time    `json:"started_at"`
	CompletedAt time.Time    `json:"completed_at"`
	Steps       []model.Step `json:"steps"`
}

type jobList struct {
	jobs      []apiJob
	truncated bool // 상한 때문에 일부만 조회함
}

// jobStore는 저장소 하나의 조회 한 번 동안 Job을 모은다.
// 완료된 실행 시도의 결과는 바뀌지 않으므로 이전 조회의 결과를 다시 쓴다.
type jobStore struct {
	client     *Client
	root       string
	prev, keep map[string]jobList
}

func jobKey(r model.Run) string { return fmt.Sprintf("%d.%d", r.ID, r.Attempt) }

// get은 완료된 실행의 Job을 돌려준다.
// 목록을 받은 직후 재실행이 시작될 수 있으므로 "최신"이 아니라 목록에 있던 시도 번호로 조회한다.
func (s *jobStore) get(ctx context.Context, r model.Run) (jobList, error) {
	key := jobKey(r)
	for _, m := range []map[string]jobList{s.keep, s.prev} {
		if l, ok := m[key]; ok {
			s.keep[key] = l
			return l, nil
		}
	}
	var out jobList
	for page := 1; ; page++ {
		var resp struct {
			Total int      `json:"total_count"`
			Jobs  []apiJob `json:"jobs"`
		}
		path := fmt.Sprintf("%s/actions/runs/%d/attempts/%d/jobs?per_page=100&page=%d", s.root, r.ID, r.Attempt, page)
		if err := s.client.get(ctx, path, &resp); err != nil {
			return jobList{}, err
		}
		out.jobs = append(out.jobs, resp.Jobs...)
		if len(resp.Jobs) < 100 {
			break
		}
		if page == maxJobPages {
			out.truncated = resp.Total > len(out.jobs)
			break
		}
	}
	s.keep[key] = out
	return out, nil
}

// loadFailures는 최근 실패와 워크플로별 최신 실패의 Job을 채운다.
func (s *jobStore) loadFailures(ctx context.Context, runs []model.Run) error {
	latest := report.LatestConclusive(runs)
	n := 0
	for i := range runs {
		r := &runs[i]
		if r.Outcome() != model.OutcomeFailure {
			continue
		}
		n++
		if _, cached := s.prev[jobKey(*r)]; !cached && n > recentFailures && latest[r.WorkflowID].ID != r.ID {
			continue
		}
		list, err := s.get(ctx, *r)
		if err != nil {
			if fatal(ctx, err) {
				return err
			}
			continue // 다음 조회 때 다시 시도한다
		}
		r.JobsLoaded, r.JobsTruncated, r.FailedJobs = true, list.truncated, failedJobs(list.jobs)
	}
	return nil
}

func failedJobs(jobs []apiJob) []model.Job {
	out := []model.Job{}
	for _, j := range jobs {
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
	return out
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
