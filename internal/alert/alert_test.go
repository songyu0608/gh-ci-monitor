package alert

import (
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

var t0 = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

func run(id int64, attempt int, agoMin int, conclusion string) model.Run {
	at := t0.Add(-time.Duration(agoMin) * time.Minute)
	r := model.Run{ID: id, Number: int(id), Attempt: attempt, WorkflowID: 1, Workflow: "CI", Status: "completed", Conclusion: conclusion, CreatedAt: at, StartedAt: at, CompletedAt: at.Add(time.Minute)}
	if conclusion == "" {
		r.Status, r.CompletedAt = "in_progress", time.Time{}
	}
	return r
}

func data(runs ...model.Run) model.RepoData {
	return model.RepoData{Ref: model.RepoRef{Owner: "o", Name: "r"}, Branch: "main", Runs: runs}
}

// feed는 조회 결과를 순서대로 넣고 마지막 조회에서 나온 이벤트를 돌려준다.
func feed(t *testing.T, polls ...model.RepoData) []model.Event {
	t.Helper()
	var st State
	var ev []model.Event
	for _, p := range polls {
		st, ev = Detect(st, p, t0)
	}
	return ev
}

func kinds(ev []model.Event) []model.EventKind {
	out := []model.EventKind{}
	for _, e := range ev {
		out = append(out, e.Kind)
	}
	return out
}

func wantKinds(t *testing.T, ev []model.Event, want ...model.EventKind) {
	t.Helper()
	got := kinds(ev)
	if len(got) != len(want) {
		t.Fatalf("events=%v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("events=%v, want %v", got, want)
		}
	}
}

func TestFirstObservationIsBaselineOnly(t *testing.T) {
	wantKinds(t, feed(t, data(run(1, 1, 5, "failure"))))
}

func TestNewFailureNotifiesOnce(t *testing.T) {
	base, failed := data(run(1, 1, 9, "success")), data(run(2, 1, 5, "failure"), run(1, 1, 9, "success"))
	ev := feed(t, base, failed)
	wantKinds(t, ev, model.EventCIFailure)
	if ev[0].RunNumber != 2 || ev[0].Workflow != "CI" || ev[0].Repo != "o/r" || ev[0].ID == "" {
		t.Errorf("event=%+v", ev[0])
	}
	wantKinds(t, feed(t, base, failed, failed))
}

func TestRunningThenFailedNotifies(t *testing.T) {
	wantKinds(t, feed(t, data(run(1, 1, 5, "")), data(run(1, 1, 5, "failure"))), model.EventCIFailure)
}

func TestRecoveryNotifiesOnce(t *testing.T) {
	bad := data(run(1, 1, 9, "failure"))
	good := data(run(2, 1, 5, "success"), run(1, 1, 9, "failure"))
	wantKinds(t, feed(t, bad, good), model.EventCIRecovery)
	wantKinds(t, feed(t, bad, good, good))
}

func TestFailureHiddenBetweenPollsIsStillReported(t *testing.T) {
	// 조회 사이에 실패와 복구가 모두 끝난 경우
	ev := feed(t, data(run(1, 1, 9, "success")), data(run(3, 1, 3, "success"), run(2, 1, 5, "failure"), run(1, 1, 9, "success")))
	wantKinds(t, ev, model.EventCIFailure)
}

func TestOlderRunFinishingLateIsReported(t *testing.T) {
	ev := feed(t,
		data(run(2, 1, 5, "success"), run(1, 1, 6, "")),
		data(run(2, 1, 5, "success"), run(1, 1, 6, "failure")))
	wantKinds(t, ev, model.EventCIFailure)
}

func TestRerunInProgressIsNotFalseRecovery(t *testing.T) {
	// 2번 실패를 재실행하면 완료된 최신 실행이 잠시 1번 성공이 된다.
	base := data(run(2, 1, 5, "failure"), run(1, 1, 9, "success"))
	rerun := data(run(2, 2, 5, ""), run(1, 1, 9, "success"))
	wantKinds(t, feed(t, base, rerun))
	wantKinds(t, feed(t, base, rerun, data(run(2, 2, 5, "success"), run(1, 1, 9, "success"))), model.EventCIRecovery)
	wantKinds(t, feed(t, base, rerun, data(run(2, 2, 5, "failure"), run(1, 1, 9, "success"))), model.EventCIFailure)
}

func TestCancelledRunIsNeitherFailureNorRecovery(t *testing.T) {
	wantKinds(t, feed(t, data(run(1, 1, 9, "failure")), data(run(2, 1, 5, "cancelled"), run(1, 1, 9, "failure"))))
}

func TestOldFailuresAreNotReplayedAfterLongDowntime(t *testing.T) {
	old := run(2, 1, 60*30, "failure")
	wantKinds(t, feed(t, data(run(1, 1, 60*40, "success")), data(old, run(1, 1, 60*40, "success"))))
}

func TestEventsAreOldestFirst(t *testing.T) {
	ev := feed(t, data(run(1, 1, 9, "success")), data(run(3, 1, 3, "failure"), run(2, 1, 5, "failure"), run(1, 1, 9, "success")))
	wantKinds(t, ev, model.EventCIFailure, model.EventCIFailure)
	if ev[0].RunNumber != 2 {
		t.Errorf("first=%d, want 2", ev[0].RunNumber)
	}
}

func deploy(id string, state string) model.Deployment {
	return model.Deployment{ID: id, Environment: "production", State: state, CreatedAt: t0.Add(-time.Minute), UpdatedAt: t0}
}

func TestDeploymentFailure(t *testing.T) {
	with := func(d ...model.Deployment) model.RepoData { r := data(); r.Deployments = d; return r }
	wantKinds(t, feed(t, with(deploy("1", "failure"))))
	wantKinds(t, feed(t, with(deploy("1", "in_progress")), with(deploy("1", "failure"))), model.EventDeployFailure)
	wantKinds(t, feed(t, with(deploy("1", "in_progress")), with(deploy("1", "error")), with(deploy("1", "error"))))
	wantKinds(t, feed(t, with(deploy("1", "success")), with(deploy("2", "failure"))), model.EventDeployFailure)
}

func TestDeploymentLookupErrorKeepsBaseline(t *testing.T) {
	broken := data()
	broken.DeploymentsError = model.Message{Code: model.MsgDeploymentsForbidden}
	failed := data()
	failed.Deployments = []model.Deployment{deploy("1", "failure")}
	// 처음부터 조회 실패였다면 이후 첫 성공 조회가 기준점이다.
	wantKinds(t, feed(t, broken, failed))
	// 일시 오류가 이미 알린 실패를 다시 알리게 해서는 안 된다.
	wantKinds(t, feed(t, failed, broken, failed))
}

func TestRunLeavingAndReenteringWindowIsNotReportedAgain(t *testing.T) {
	// 드문 워크플로는 창 밖으로 밀려난 뒤 개별 조회로 다시 나타날 수 있다.
	ok, bad := run(1, 1, 50, "success"), run(2, 1, 40, "failure")
	other := run(3, 1, 5, "success")
	other.WorkflowID = 9
	wantKinds(t, feed(t, data(ok), data(bad, ok), data(other)))
	wantKinds(t, feed(t, data(ok), data(bad, ok), data(other), data(other, bad, ok)))
}

func TestActionsDeploymentFailure(t *testing.T) {
	with := func(errMsg, state string) model.RepoData {
		r := data()
		if errMsg != "" {
			r.DeploymentsError = model.Message{Code: errMsg}
		}
		d := deploy("7.1:prod", state)
		d.Source = model.DeployFromActions
		r.Deployments = []model.Deployment{d}
		return r
	}
	// GitHub 배포 기록을 조회할 권한이 없어도 Actions 배포 실패는 알려야 한다.
	wantKinds(t, feed(t, with("권한 없음", "success"), with("권한 없음", "failure")), model.EventDeployFailure)
	// 일시적으로 확인하지 못했다가 같은 실패가 다시 보여도 한 번만 알린다.
	wantKinds(t, feed(t, with("", "success"), with("", "failure"), with("", "unconfirmed"), with("", "failure")))
	// 건너뜀과 미확인은 실패가 아니다.
	wantKinds(t, feed(t, with("", "success"), with("", "skipped"), with("", "unconfirmed")))
}
