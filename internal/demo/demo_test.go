package demo

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
)

var anchor = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// 데모 코드가 설정, 토큰, 네트워크에 접근할 수 있는 패키지를 가져오지 못하게 한다.
func TestDemoCannotReachPrivateData(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Skipf("go 명령을 실행할 수 없음: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, banned := range []string{"net/http", "os/exec", "/internal/config", "/internal/github", "/internal/secret", "/internal/monitor", "/internal/notify"} {
			if dep == banned || strings.HasSuffix(dep, "gh-ci-monitor"+banned) {
				t.Errorf("demo가 %s에 의존한다", dep)
			}
		}
	}
}

func statuses(t *testing.T, s *Source) map[string]model.RepoStatus {
	t.Helper()
	out := map[string]model.RepoStatus{}
	for _, ref := range Refs() {
		d, err := s.Fetch(context.Background(), ref)
		if err != nil {
			out[ref.Name] = model.RepoStatus{Health: model.HealthError}
			continue
		}
		out[ref.Name] = report.Build(d, 50, s.Now())
	}
	return out
}

func TestDemoCoversEveryState(t *testing.T) {
	s := New(anchor)
	s.Freeze(anchor)
	seen := map[model.Health]bool{}
	running, deploying, deployFailed := false, false, false
	fromActions := map[string]bool{}
	for _, r := range statuses(t, s) {
		seen[r.Health] = true
		running = running || r.Running
		for _, d := range r.Deployments {
			deploying = deploying || d.State == "in_progress"
			deployFailed = deployFailed || d.Failed()
			if d.Source == model.DeployFromActions {
				fromActions[d.State] = true
			}
		}
		for _, w := range r.Workflows {
			if w.Health == model.HealthFailing && (len(w.Latest.FailedJobs) == 0 || len(w.Latest.FailedJobs[0].FailedSteps) == 0) {
				t.Errorf("%s/%s: 실패 Job과 단계가 없음", r.Name, w.Name)
			}
		}
	}
	if !seen[model.HealthPassing] || !seen[model.HealthFailing] || !seen[model.HealthError] || !seen[model.HealthUnconfirmed] || !fromActions["success"] || !fromActions["skipped"] || !running || !deploying || !deployFailed {
		t.Errorf("seen=%v running=%v deploying=%v deployFailed=%v", seen, running, deploying, deployFailed)
	}
}

func TestDemoIsMarkedFictionalAndHasNoLinks(t *testing.T) {
	s := New(anchor)
	s.Freeze(anchor)
	for _, ref := range Refs() {
		if ref.Owner != Owner {
			t.Errorf("owner=%s", ref.Owner)
		}
	}
	for name, r := range statuses(t, s) {
		if r.URL != "" {
			t.Errorf("%s: 가상 저장소에 링크가 있음", name)
		}
		for _, run := range r.Runs {
			if run.URL != "" || !strings.HasPrefix(run.Actor, "demo-") {
				t.Errorf("%s: url=%q actor=%q", name, run.URL, run.Actor)
			}
		}
	}
}

func TestLiveScenarioFailsThenRecovers(t *testing.T) {
	s := New(anchor)
	want := []struct {
		after time.Duration
		h     model.Health
	}{{0, model.HealthPassing}, {time.Minute, model.HealthFailing}, {6 * time.Minute, model.HealthPassing}}
	for _, w := range want {
		s.Freeze(anchor.Add(w.after))
		if got := statuses(t, s)["notification-worker"].Health; got != w.h {
			t.Errorf("%s 뒤 health=%s, want %s", w.after, got, w.h)
		}
	}
}

func TestRunsAreNewestFirstAndStable(t *testing.T) {
	s := New(anchor)
	s.Freeze(anchor)
	a, _ := s.Fetch(context.Background(), Refs()[0])
	b, _ := s.Fetch(context.Background(), Refs()[0])
	for i := range a.Runs {
		if a.Runs[i].ID != b.Runs[i].ID || a.Runs[i].Conclusion != b.Runs[i].Conclusion {
			t.Fatal("같은 시각의 결과는 같아야 한다")
		}
		if i > 0 && a.Runs[i].CreatedAt.After(a.Runs[i-1].CreatedAt) {
			t.Fatal("최신순이 아님")
		}
	}
}

// docs/DEMO.md에서 같은 저장소를 '문제 있음'과 '실행 중' 양쪽에서 확인한다.
func TestStorefrontQueuedRunAndFailedDeploy(t *testing.T) {
	s := New(anchor)
	for _, tc := range []struct {
		after  time.Duration
		status string
		health model.Health
		latest int
	}{
		{0, "queued", model.HealthFailing, 1284},
		{2*time.Minute - time.Second, "queued", model.HealthFailing, 1284},
		{2 * time.Minute, "in_progress", model.HealthFailing, 1284},
		{8 * time.Minute, "completed", model.HealthPassing, 1285},
	} {
		t.Run(tc.status+"-"+tc.after.String(), func(t *testing.T) {
			s.Freeze(anchor.Add(tc.after))
			r := statuses(t, s)["storefront-web"]
			running := tc.status != "completed"
			if r.Health != tc.health || r.Running != running {
				t.Errorf("health=%s running=%v", r.Health, r.Running)
			}
			i := slices.IndexFunc(r.Runs, func(run model.Run) bool { return run.Workflow == "CI" })
			if i < 0 || r.Runs[i].Number != 1285 || r.Runs[i].Status != tc.status {
				t.Fatalf("가장 최근 실행은 CI #1285 (%s)여야 함", tc.status)
			}
			if running && (r.Runs[i].Conclusion != "" || !r.Runs[i].CompletedAt.IsZero()) {
				t.Error("끝나지 않은 실행에 결과가 있음")
			}
			ci := slices.IndexFunc(r.Workflows, func(w model.WorkflowStatus) bool { return w.Name == "CI" })
			if ci < 0 {
				t.Fatal("CI 워크플로가 없음")
			}
			w := r.Workflows[ci]
			if w.Running != running || w.Health != tc.health || w.Latest == nil || w.Latest.Number != tc.latest {
				t.Errorf("CI 판정 근거는 #%d여야 함", tc.latest)
			}
			if !slices.ContainsFunc(r.Deployments, func(d model.Deployment) bool {
				return d.Environment == "staging" && d.Source == model.DeployFromGitHub && d.Failed()
			}) {
				t.Error("CI 결과와 무관하게 staging 배포 실패가 남아야 함")
			}
		})
	}
}
