package report

import (
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

var t0 = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// run은 t0보다 agoMin분 전에 만들어진 실행을 만든다.
func run(id int64, wf int64, agoMin int, conclusion string, dur time.Duration) model.Run {
	start := t0.Add(-time.Duration(agoMin) * time.Minute)
	r := model.Run{ID: id, Attempt: 1, WorkflowID: wf, Workflow: "wf", Status: "completed", Conclusion: conclusion, CreatedAt: start, StartedAt: start}
	if conclusion == "" {
		r.Status = "in_progress"
	} else {
		r.CompletedAt = start.Add(dur)
	}
	return r
}

func build(runs ...model.Run) model.RepoStatus {
	return Build(model.RepoData{Ref: model.RepoRef{Owner: "o", Name: "r"}, Branch: "main", Runs: runs}, 50, t0)
}

func TestHealthUsesLatestConclusiveRunPerWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		runs    []model.Run
		health  model.Health
		running bool
	}{
		{"실행 없음", nil, model.HealthUnknown, false},
		{"최신 성공", []model.Run{run(2, 1, 1, "success", 0), run(1, 1, 9, "failure", 0)}, model.HealthPassing, false},
		{"최신 실패", []model.Run{run(2, 1, 1, "failure", 0), run(1, 1, 9, "success", 0)}, model.HealthFailing, false},
		{"시간 초과는 실패", []model.Run{run(1, 1, 1, "timed_out", 0)}, model.HealthFailing, false},
		{"워크플로 파일 오류는 실패", []model.Run{run(1, 1, 1, "startup_failure", 0)}, model.HealthFailing, false},
		{"취소는 건너뛰고 이전 실패를 본다", []model.Run{run(2, 1, 1, "cancelled", 0), run(1, 1, 9, "failure", 0)}, model.HealthFailing, false},
		{"취소만 있으면 판정 불가", []model.Run{run(1, 1, 1, "cancelled", 0)}, model.HealthUnknown, false},
		{"실행 중이면 직전 결과를 유지한다", []model.Run{run(2, 1, 1, "", 0), run(1, 1, 9, "failure", 0)}, model.HealthFailing, true},
		{"다른 워크플로의 성공이 실패를 가리지 않는다", []model.Run{run(2, 1, 1, "success", 0), run(1, 2, 9, "failure", 0)}, model.HealthFailing, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := build(tt.runs...)
			if got.Health != tt.health || got.Running != tt.running {
				t.Errorf("health=%s running=%v, want %s %v", got.Health, got.Running, tt.health, tt.running)
			}
		})
	}
}

func TestSuccessRateExcludesCancelledAndActiveRuns(t *testing.T) {
	got := build(run(5, 1, 1, "", 0), run(4, 1, 2, "cancelled", 0), run(3, 1, 3, "success", 0), run(2, 1, 4, "success", 0), run(1, 1, 5, "failure", 0))
	if got.Conclusive != 3 || got.Succeeded != 2 {
		t.Fatalf("conclusive=%d succeeded=%d, want 3 2", got.Conclusive, got.Succeeded)
	}
	if got.SuccessRate == nil || *got.SuccessRate < 0.666 || *got.SuccessRate > 0.667 {
		t.Errorf("rate=%v, want 2/3", got.SuccessRate)
	}
}

func TestSuccessRateIsNilWithoutConclusiveRuns(t *testing.T) {
	if got := build(run(1, 1, 1, "cancelled", 0)); got.SuccessRate != nil {
		t.Errorf("rate=%v, want nil (0%%로 보이면 안 됨)", *got.SuccessRate)
	}
}

func TestSuccessRateUsesOnlyConfiguredWindow(t *testing.T) {
	runs := []model.Run{run(3, 1, 1, "success", 0), run(2, 1, 2, "success", 0), run(1, 1, 3, "failure", 0)}
	got := Build(model.RepoData{Runs: runs}, 2, t0)
	if got.Conclusive != 2 || *got.SuccessRate != 1 {
		t.Errorf("conclusive=%d rate=%v, want 2 1", got.Conclusive, *got.SuccessRate)
	}
}

func TestMedianDurationUsesSuccessfulRunsOnly(t *testing.T) {
	// 일찍 끝난 실패가 섞이면 "평소 소요 시간"이 왜곡된다.
	got := build(run(4, 1, 1, "failure", time.Second), run(3, 1, 2, "success", 100*time.Second), run(2, 1, 3, "success", 300*time.Second), run(1, 1, 4, "success", 200*time.Second))
	if got.MedianDurationSec == nil || *got.MedianDurationSec != 200 {
		t.Errorf("median=%v, want 200", got.MedianDurationSec)
	}
	even := build(run(2, 1, 2, "success", 100*time.Second), run(1, 1, 3, "success", 200*time.Second))
	if *even.MedianDurationSec != 150 {
		t.Errorf("even median=%d, want 150", *even.MedianDurationSec)
	}
}

func TestWorkflowsListFailingFirst(t *testing.T) {
	a, b := run(2, 1, 1, "success", 0), run(1, 2, 5, "failure", 0)
	a.Workflow, b.Workflow = "A", "B"
	got := build(a, b)
	if len(got.Workflows) != 2 || got.Workflows[0].Name != "B" {
		t.Fatalf("workflows=%+v, want failing B first", got.Workflows)
	}
	if got.Workflows[0].Latest == nil || got.Workflows[0].Latest.ID != 1 {
		t.Errorf("latest=%+v, want run 1", got.Workflows[0].Latest)
	}
}

func TestSlicesAreNeverNull(t *testing.T) {
	got := build()
	if got.Runs == nil || got.Workflows == nil || got.Deployments == nil {
		t.Error("JSON에서 null이 되지 않도록 빈 슬라이스여야 한다")
	}
}

func TestRepoDurationIsSlowestWorkflowNotAMix(t *testing.T) {
	// 2분짜리 Lint와 9분짜리 CI를 섞은 중앙값은 어느 쪽의 소요 시간도 아니다.
	got := build(run(4, 1, 1, "success", 9*time.Minute), run(3, 2, 1, "success", 2*time.Minute), run(2, 2, 5, "success", 2*time.Minute), run(1, 2, 6, "success", 2*time.Minute))
	if got.MedianDurationSec == nil || *got.MedianDurationSec != 540 {
		t.Errorf("median=%v, want 540", got.MedianDurationSec)
	}
}

func TestUnconfirmedWorkflowPreventsPassing(t *testing.T) {
	data := model.RepoData{Runs: []model.Run{run(1, 1, 1, "success", 0)}, Unconfirmed: []model.WorkflowRef{{ID: 2, Name: "Weekly"}}}
	got := Build(data, 50, t0)
	if got.Health != model.HealthUnconfirmed {
		t.Errorf("health=%s, want unconfirmed", got.Health)
	}
	if len(got.Workflows) != 2 || got.Workflows[0].Name != "Weekly" || got.Workflows[0].Health != model.HealthUnconfirmed {
		t.Errorf("workflows=%+v", got.Workflows)
	}
	data.Runs = append(data.Runs, run(3, 3, 2, "failure", 0))
	if got := Build(data, 50, t0); got.Health != model.HealthFailing {
		t.Errorf("확인된 실패가 미확인보다 우선이다: %s", got.Health)
	}
}

func TestUnconfirmedWorkflowWithOnlyActiveRunIsListedOnce(t *testing.T) {
	got := Build(model.RepoData{Runs: []model.Run{run(1, 1, 1, "", 0)}, Unconfirmed: []model.WorkflowRef{{ID: 1, Name: "wf"}}}, 50, t0)
	if len(got.Workflows) != 1 || got.Workflows[0].Health != model.HealthUnconfirmed || !got.Workflows[0].Running {
		t.Errorf("workflows=%+v", got.Workflows)
	}
}
