package monitor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/notify"
)

var t0 = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

type source struct {
	mu    sync.Mutex
	data  map[string]model.RepoData
	errs  map[string]error
	calls int
}

func (s *source) Fetch(_ context.Context, ref model.RepoRef) (model.RepoData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.data[ref.Key()], s.errs[ref.Key()]
}
func (s *source) RateLimit() *model.RateLimit { return nil }

type recorder struct {
	name string
	err  error
	got  []model.Event
}

func (r *recorder) Name() string { return r.name }
func (r *recorder) Send(_ context.Context, e model.Event) error {
	if r.err != nil {
		return r.err
	}
	r.got = append(r.got, e)
	return nil
}

var app = model.RepoRef{Owner: "octo", Name: "app"}

func appData(id int64, conclusion string) model.RepoData {
	at := t0.Add(-time.Hour + time.Duration(id)*time.Minute)
	return model.RepoData{Ref: app, Branch: "main", Private: true, Runs: []model.Run{{ID: id, Number: int(id), Attempt: 1, WorkflowID: 1, Workflow: "CI", Status: "completed", Conclusion: conclusion, CreatedAt: at, StartedAt: at, CompletedAt: at.Add(time.Minute)}}}
}

func opts(s *source, path string, ns ...notify.Notifier) Options {
	return Options{Refs: []model.RepoRef{app}, Source: s, Interval: time.Minute, Window: 50, Notifiers: ns, StatePath: path,
		NotifyRecovery: true, NotifyDeployFailure: true, Now: func() time.Time { return t0 }, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func newSource(d model.RepoData) *source {
	return &source{data: map[string]model.RepoData{d.Ref.Key(): d}, errs: map[string]error{}}
}

func mustNew(t *testing.T, o Options) *Monitor {
	t.Helper()
	m, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPollUpdatesSnapshotAndNotifies(t *testing.T) {
	s, r := newSource(appData(1, "success")), &recorder{name: "A"}
	m := mustNew(t, opts(s, "", r))
	m.Poll(context.Background())
	s.data[app.Key()] = appData(2, "failure")
	m.Poll(context.Background())
	snap := m.Snapshot()
	if snap.Repos[0].Health != model.HealthFailing || len(snap.Events) != 1 || len(r.got) != 1 {
		t.Errorf("health=%s events=%d sent=%d", snap.Repos[0].Health, len(snap.Events), len(r.got))
	}
}

func TestSnapshotBeforeFirstPollListsRepos(t *testing.T) {
	snap := mustNew(t, opts(newSource(appData(1, "success")), "")).Snapshot()
	if len(snap.Repos) != 1 || snap.Repos[0].Health != model.HealthUnknown || snap.Events == nil {
		t.Errorf("snap=%+v", snap)
	}
}

func TestFetchErrorKeepsPreviousDataAsStale(t *testing.T) {
	s := newSource(appData(1, "success"))
	m := mustNew(t, opts(s, ""))
	m.Poll(context.Background())
	s.errs[app.Key()] = errors.New("연결 실패")
	m.Poll(context.Background())
	r := m.Snapshot().Repos[0]
	if r.Health != model.HealthPassing || !r.Stale || r.Error.String() != "연결 실패" {
		t.Errorf("repo=%+v", r)
	}
	delete(s.errs, app.Key())
	m.Poll(context.Background())
	if r := m.Snapshot().Repos[0]; r.Stale || !r.Error.IsZero() {
		t.Errorf("복구 후에도 오류가 남음: %+v", r)
	}
}

func TestFirstFetchErrorIsErrorHealth(t *testing.T) {
	s := newSource(appData(1, "success"))
	s.errs[app.Key()] = errors.New("x")
	m := mustNew(t, opts(s, ""))
	m.Poll(context.Background())
	if r := m.Snapshot().Repos[0]; r.Health != model.HealthError || r.Runs == nil {
		t.Errorf("repo=%+v", r)
	}
}

func TestRestartKeepsStateAndDetectsFailureDuringDowntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	s := newSource(appData(1, "success"))
	mustNew(t, opts(s, path)).Poll(context.Background())

	s.data[app.Key()] = appData(2, "failure")
	r := &recorder{name: "A"}
	m := mustNew(t, opts(s, path, r))
	if m.Snapshot().Repos[0].Health != model.HealthPassing || !m.Snapshot().Repos[0].Stale {
		t.Error("재시작 직후에는 저장된 상태를 이전 데이터로 보여 줘야 한다")
	}
	m.Poll(context.Background())
	if len(r.got) != 1 {
		t.Fatalf("sent=%d, want 1", len(r.got))
	}
	r2 := &recorder{name: "A"}
	mustNew(t, opts(s, path, r2)).Poll(context.Background())
	if len(r2.got) != 0 {
		t.Error("재시작 후 같은 실패를 다시 알리면 안 된다")
	}
}

func TestStateFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	mustNew(t, opts(newSource(appData(1, "success")), path)).Poll(context.Background())
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode=%o", info.Mode().Perm())
	}
}

func TestCorruptStateIsSetAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustNew(t, opts(newSource(appData(1, "success")), path)).Poll(context.Background())
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Error("손상된 파일은 보관해야 한다")
	}
}

func TestUnregisteredRepoIsRemovedFromState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := newSource(appData(1, "success"))
	m := mustNew(t, opts(s, path))
	m.Poll(context.Background())
	s.data[app.Key()] = appData(2, "failure")
	m.Poll(context.Background())

	other := model.RepoRef{Owner: "octo", Name: "other"}
	o := opts(newSource(model.RepoData{Ref: other}), path)
	o.Refs = []model.RepoRef{other}
	mustNew(t, o).Poll(context.Background())
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "octo/app") {
		t.Error("등록을 해제한 저장소 정보가 상태 파일에 남음")
	}
}

func TestFailedDeliveryIsRetriedPerChannel(t *testing.T) {
	s := newSource(appData(1, "success"))
	ok, bad := &recorder{name: "A"}, &recorder{name: "B", err: errors.New("HTTP 500 응답")}
	m := mustNew(t, opts(s, "", ok, bad))
	m.Poll(context.Background())
	s.data[app.Key()] = appData(2, "failure")
	m.Poll(context.Background())
	if errs := m.Snapshot().NotifyErrors; len(errs) != 1 || errs[0].Channel != "B" {
		t.Errorf("notify errors=%v", errs)
	}
	bad.err = nil
	m.Poll(context.Background())
	if len(ok.got) != 1 || len(bad.got) != 1 {
		t.Errorf("ok=%d bad=%d, want 1 1", len(ok.got), len(bad.got))
	}
	if len(m.Snapshot().NotifyErrors) != 0 {
		t.Error("전송에 성공하면 오류 표시가 사라져야 한다")
	}
}

func TestNotifyOptionsFilterDeliveryButKeepHistory(t *testing.T) {
	s, r := newSource(appData(1, "failure")), &recorder{name: "A"}
	o := opts(s, "", r)
	o.NotifyRecovery = false
	m := mustNew(t, o)
	m.Poll(context.Background())
	s.data[app.Key()] = appData(2, "success")
	m.Poll(context.Background())
	if len(r.got) != 0 || len(m.Snapshot().Events) != 1 {
		t.Errorf("sent=%d events=%d, want 0 1", len(r.got), len(m.Snapshot().Events))
	}
}

func TestRateLimitPausesPolling(t *testing.T) {
	s := newSource(appData(1, "success"))
	m := mustNew(t, opts(s, ""))
	m.Poll(context.Background())
	s.errs[app.Key()] = &model.RateLimitError{Until: t0.Add(10 * time.Minute)}
	m.Poll(context.Background())
	calls := s.calls
	m.Poll(context.Background())
	if s.calls != calls {
		t.Error("한도가 풀릴 때까지 요청하면 안 된다")
	}
	if snap := m.Snapshot(); !snap.PausedUntil.Equal(t0.Add(10*time.Minute)) || !snap.Repos[0].Stale {
		t.Errorf("paused=%v stale=%v", snap.PausedUntil, snap.Repos[0].Stale)
	}
}

func TestRefreshIsThrottled(t *testing.T) {
	m := mustNew(t, opts(newSource(appData(1, "success")), ""))
	if !m.Refresh() {
		t.Error("첫 요청은 받아야 한다")
	}
	m.Poll(context.Background())
	if m.Refresh() {
		t.Error("방금 조회했으면 거절해야 한다")
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m := mustNew(t, opts(newSource(appData(1, "success")), ""))
	go func() { m.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("종료되지 않음")
	}
}

func TestPrivateEventsAreRedactedUnlessAllowed(t *testing.T) {
	for _, allow := range []bool{false, true} {
		s, r := newSource(appData(1, "success")), &recorder{name: "A"}
		o := opts(s, "", r)
		o.PrivateDetails = allow
		m := mustNew(t, o)
		m.Poll(context.Background())
		s.data[app.Key()] = appData(2, "failure")
		m.Poll(context.Background())
		if len(r.got) != 1 || (r.got[0].Repo == "octo/app") != allow {
			t.Errorf("allow=%v sent=%+v", allow, r.got)
		}
		if m.Snapshot().Events[0].Repo != "octo/app" {
			t.Error("로컬 화면의 기록은 그대로여야 한다")
		}
	}
}

func TestPublicEventsKeepDetails(t *testing.T) {
	ok, bad := appData(1, "success"), appData(2, "failure")
	ok.Private, bad.Private = false, false
	s, r := newSource(ok), &recorder{name: "A"}
	m := mustNew(t, opts(s, "", r))
	m.Poll(context.Background())
	s.data[app.Key()] = bad
	m.Poll(context.Background())
	if len(r.got) != 1 || r.got[0].Repo != "octo/app" {
		t.Errorf("sent=%+v", r.got)
	}
}

func TestPrivateReposReadsLastKnownVisibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := newSource(appData(1, "success"))
	m := mustNew(t, opts(s, path))
	m.Poll(context.Background())
	s.errs[app.Key()] = errors.New("x")
	m.Poll(context.Background())
	got, err := PrivateRepos(path)
	if err != nil || !got["octo/app"] {
		t.Errorf("got=%v err=%v", got, err)
	}
	if got, err := PrivateRepos(filepath.Join(t.TempDir(), "none")); err != nil || len(got) != 0 {
		t.Errorf("got=%v err=%v", got, err)
	}
}

func TestQueuedPublicEventIsRedactedWhenVisibilityChanges(t *testing.T) {
	public := func(id int64, conclusion string) model.RepoData {
		d := appData(id, conclusion)
		d.Private = false
		return d
	}
	for name, tt := range map[string]struct {
		change func(*source)
		detail bool
	}{
		"계속 Public":  {func(*source) {}, true},
		"Private 전환": {func(s *source) { s.data[app.Key()] = appData(2, "failure") }, false},
		"공개 여부 미확인":  {func(s *source) { s.errs[app.Key()] = errors.New("404") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, r := newSource(public(1, "success")), &recorder{name: "A", err: errors.New("down")}
			m := mustNew(t, opts(s, "", r))
			m.Poll(context.Background())
			s.data[app.Key()] = public(2, "failure")
			m.Poll(context.Background()) // Public일 때 감지했지만 전송 실패
			tt.change(s)
			r.err = nil
			m.Poll(context.Background())
			if len(r.got) != 1 || (r.got[0].Repo == "octo/app") != tt.detail {
				t.Errorf("sent=%+v, want detail=%v", r.got, tt.detail)
			}
		})
	}
}

func TestEventIsRedactedWhenAnotherBranchEntryIsPrivate(t *testing.T) {
	rel := model.RepoRef{Owner: "Octo", Name: "App", Branch: "rel"}
	pub := appData(1, "success")
	pub.Private = false
	s, r := newSource(pub), &recorder{name: "A"}
	s.data[rel.Key()] = model.RepoData{Ref: rel, Private: true}
	o := opts(s, "", r)
	o.Refs = append(o.Refs, rel)
	m := mustNew(t, o)
	m.Poll(context.Background())
	bad := appData(2, "failure")
	bad.Private = false
	s.data[app.Key()] = bad
	m.Poll(context.Background())
	if len(r.got) != 1 || r.got[0].Repo == "octo/app" {
		t.Errorf("sent=%+v", r.got)
	}
}
