package monitor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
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
	name      string
	err       error
	got       []model.Event
	attempted []model.Event
}

func (r *recorder) Name() string { return r.name }
func (r *recorder) Send(_ context.Context, e model.Event) error {
	r.attempted = append(r.attempted, e)
	if r.err != nil {
		return r.err
	}
	r.got = append(r.got, e)
	return nil
}

var app = model.RepoRef{Owner: "octo", Name: "app"}

var appIdentity = model.RepoIdentity{ID: 7034, FullName: "octo/app"}

func appData(id int64, conclusion string) model.RepoData {
	at := t0.Add(-time.Hour + time.Duration(id)*time.Minute)
	return model.RepoData{Ref: app, Identity: appIdentity, Branch: "main", Private: true, Runs: []model.Run{{ID: id, Number: int(id), Attempt: 1, WorkflowID: 1, Workflow: "CI", Status: "completed", Conclusion: conclusion, CreatedAt: at, StartedAt: at, CompletedAt: at.Add(time.Minute)}}}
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

func TestRestartDropsOnlyDisabledRetries(t *testing.T) {
	for _, disabled := range []model.EventKind{model.EventCIRecovery, model.EventDeployFailure} {
		t.Run(string(disabled), func(t *testing.T) {
			s := newSource(appData(1, "failure"))
			ok, bad := &recorder{name: "A"}, &recorder{name: "B", err: errors.New("503")}
			o := opts(s, filepath.Join(t.TempDir(), "state.json"), ok, bad)
			m := mustNew(t, o)
			m.Poll(t.Context())
			d := appData(2, "success")
			d.Deployments = []model.Deployment{{ID: "1", State: "failure", UpdatedAt: t0}}
			s.data[app.Key()] = d
			m.Poll(t.Context())
			if len(ok.got) != 2 || len(bad.attempted) != 1 || len(m.st.Pending) != 2 {
				t.Fatalf("sent=%v attempts=%v pending=%v", ok.got, bad.attempted, m.st.Pending)
			}

			o.NotifyRecovery = disabled != model.EventCIRecovery
			o.NotifyDeployFailure = disabled != model.EventDeployFailure
			bad.err = nil
			m = mustNew(t, o)
			m.Poll(t.Context())
			if len(bad.got) != 1 || bad.got[0].Kind == disabled || !bad.got[0].Private || bad.got[0].Repo == app.FullName() {
				t.Fatalf("재시도 결과=%v", bad.got)
			}

			// 다시 켜도 취소한 알림이나 이미 보낸 알림은 되살아나지 않는다.
			o.NotifyRecovery, o.NotifyDeployFailure = true, true
			m = mustNew(t, o)
			m.Poll(t.Context())
			if len(ok.got) != 2 || len(bad.got) != 1 || len(m.Snapshot().Events) != 2 {
				t.Errorf("sent=%v retries=%v events=%v", ok.got, bad.got, m.Snapshot().Events)
			}
		})
	}
}

func TestDisabledRetryStaysCancelledIfFirstPollStops(t *testing.T) {
	s := newSource(appData(1, "failure"))
	r := &recorder{name: "A", err: errors.New("503")}
	o := opts(s, filepath.Join(t.TempDir(), "state.json"), r)
	m := mustNew(t, o)
	m.Poll(t.Context())
	s.data[app.Key()] = appData(2, "success")
	m.Poll(t.Context())
	if len(m.st.Pending) != 1 || m.st.Pending[0].Event.Kind != model.EventCIRecovery {
		t.Fatalf("복구 알림이 대기 중이어야 한다: %v", m.st.Pending)
	}

	// 복구 알림을 끈 서버가 첫 조회를 완료하지 못하고 종료된다.
	o.NotifyRecovery = false
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	mustNew(t, o).Run(ctx)

	o.NotifyRecovery, r.err = true, nil
	m = mustNew(t, o)
	m.Poll(t.Context())
	if len(r.got) != 0 || len(m.Snapshot().Events) != 1 {
		t.Fatalf("취소한 알림은 기록에만 남아야 한다: sent=%v events=%v", r.got, m.Snapshot().Events)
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

func TestVisibilityFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	d := appData(1, "success")
	s := newSource(d)
	m := mustNew(t, opts(s, path))
	want := func(step string, v model.Visibility) {
		t.Helper()
		if got := m.Snapshot().Repos[0].Visibility; got != v {
			t.Errorf("%s: visibility=%q, want %q", step, got, v)
		}
		confirmed, err := ConfirmedPublic(path)
		if err != nil || confirmed["octo/app"] != (v == model.VisibilityPublic) {
			t.Errorf("%s: confirmed=%v err=%v", step, confirmed, err)
		}
	}
	poll := func(private bool, err error) {
		d.Private = private
		s.data[app.Key()], s.errs = d, map[string]error{}
		if err != nil {
			s.errs[app.Key()] = err
		}
		m.Poll(context.Background())
	}
	want("조회 전", model.VisibilityUnknown)
	poll(false, errors.New("404"))
	want("첫 조회 실패", model.VisibilityUnknown)
	poll(false, nil)
	want("공개 확인", model.VisibilityPublic)
	poll(false, errors.New("404")) // Private으로 바뀌어 접근 권한을 잃은 것일 수 있다
	want("공개였다가 조회 실패", model.VisibilityUnknown)
	poll(true, nil)
	want("비공개 확인", model.VisibilityPrivate)
	poll(false, errors.New("404"))
	want("비공개였다가 조회 실패", model.VisibilityPrivate)
	poll(false, &model.RateLimitError{Until: t0})
	want("비공개였다가 한도 초과", model.VisibilityPrivate)
	poll(false, nil)
	want("다시 공개 확인", model.VisibilityPublic)
	poll(false, &model.RateLimitError{Until: t0.Add(time.Hour)})
	want("공개였다가 한도 초과", model.VisibilityUnknown)
}

func TestConfirmedPublicNeedsEveryBranchEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(name, v string) string {
		return `{"owner":"` + strings.Split(name, "/")[0] + `","name":"` + strings.Split(name, "/")[1] + `","visibility":"` + v + `"}`
	}
	for other, want := range map[string]bool{"public": true, "private": false, "": false} {
		write(`{"version":4,"repos":{"octo/app":` + entry("octo/app", "public") + `,"octo/app@rel":` + entry("Octo/App", other) + `}}`)
		if got, err := ConfirmedPublic(path); err != nil || got["octo/app"] != want {
			t.Errorf("다른 등록 건 %q: got=%v err=%v", other, got, err)
		}
	}
	// 이전 형식의 private=false는 "공개"인지 "모름"인지 구분할 수 없으므로 근거로 쓰지 않는다.
	write(`{"version":3,"repos":{"octo/app":{"owner":"octo","name":"app","private":false}}}`)
	if got, err := ConfirmedPublic(path); err != nil || got["octo/app"] {
		t.Errorf("이전 형식: got=%v err=%v", got, err)
	}
	write(`{broken`)
	if _, err := ConfirmedPublic(path); err == nil {
		t.Error("읽을 수 없는 상태 파일은 오류여야 한다")
	}
	if got, err := ConfirmedPublic(path + ".none"); err != nil || len(got) != 0 {
		t.Errorf("파일 없음: got=%v err=%v", got, err)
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
	s.data[rel.Key()] = model.RepoData{Identity: appIdentity, Ref: rel, Private: true}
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

func TestAliasPrivacyAcrossRestart(t *testing.T) {
	old := model.RepoRef{Owner: "legacy", Name: "old", Branch: "release"}
	public := model.RepoIdentity{ID: 7034, FullName: "Octo/App"}
	renamed := model.RepoIdentity{ID: 7034, FullName: "octo/new"}
	reused := model.RepoIdentity{ID: 8034, FullName: "octo/app"}
	for name, tc := range map[string]struct {
		alias                model.RepoIdentity
		private              bool
		err                  error
		now                  model.RepoIdentity
		wantFirst, wantRetry bool
	}{
		"모두 공개":        {alias: public, now: public, wantFirst: true, wantRetry: true},
		"이전 이름 비공개":    {alias: public, private: true, now: public},
		"이전 이름 공개 미확인": {alias: public, err: errors.New("private"), now: public},
		"이전 이름 404":    {err: errors.New("404"), now: public},
		"ID 충돌":        {alias: reused, now: public},
		"정규 이름 충돌":     {alias: renamed, now: public},
		"ID 누락":        {alias: model.RepoIdentity{FullName: "octo/app"}, now: public},
		"정규 이름 오류":     {alias: model.RepoIdentity{ID: 7034, FullName: "octo/.."}, now: public},
		"재시작 후 이름 변경":  {alias: public, now: renamed, wantFirst: true},
		"재시작 후 이름 재사용": {alias: public, now: reused, wantFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSource(model.RepoData{Ref: app, Identity: appIdentity})
			s.data[old.Key()] = model.RepoData{Ref: old, Identity: tc.alias, Private: tc.private}
			s.errs[old.Key()] = tc.err
			r := &recorder{name: "Webhook", err: errors.New("503")}
			o := opts(s, filepath.Join(t.TempDir(), "state.json"), r)
			o.Refs = append(o.Refs, old)
			m := mustNew(t, o)
			m.Poll(t.Context())
			bad := appData(2, "failure")
			bad.Private, bad.Runs[0].Title = false, "synthetic title"
			s.data[app.Key()] = bad
			m.Poll(t.Context())
			if confirmed, err := ConfirmedPublic(o.StatePath); err != nil || confirmed[app.Key()] != tc.wantFirst {
				t.Fatalf("guard=%v err=%v", confirmed, err)
			}

			bad.Identity = tc.now
			s.data[app.Key()] = bad
			s.data[old.Key()] = model.RepoData{Ref: old, Identity: tc.now}
			delete(s.errs, old.Key())
			r.err = nil
			m = mustNew(t, o)
			m.Poll(t.Context())
			m.Poll(t.Context())
			events := m.Snapshot().Events
			if len(events) != 1 || events[0].Title != "synthetic title" || len(r.attempted) != 2 || len(r.got) != 1 {
				t.Fatalf("events=%v attempts=%v sent=%v", events, r.attempted, r.got)
			}
			for i, detail := range []bool{tc.wantFirst, tc.wantRetry} {
				want := events[0]
				if !detail {
					want = notify.Redact(want)
				}
				if !reflect.DeepEqual(r.attempted[i], want) {
					t.Errorf("시도 %d: got=%v want=%v", i+1, r.attempted[i], want)
				}
			}
		})
	}
}

func TestRetryKeepsDetectionPolicy(t *testing.T) {
	rel := model.RepoRef{Owner: "Octo", Name: "App", Branch: "release"}
	for name, tc := range map[string]struct {
		atDetection         model.Visibility
		privateNow          bool
		restart             bool
		allowThen, allowNow bool
		wantDetails         bool
	}{
		"다른 브랜치 비공개":   {atDetection: model.VisibilityPrivate},
		"다른 브랜치 미확인":   {atDetection: model.VisibilityUnknown},
		"재시작 후 비공개 해제": {atDetection: model.VisibilityPrivate, restart: true},
		"재시작 후 조회 복구":  {atDetection: model.VisibilityUnknown, restart: true},
		"재시작 후 비공개 전환": {atDetection: model.VisibilityPublic, restart: true, privateNow: true},
		"두 시점 모두 공개":   {atDetection: model.VisibilityPublic, restart: true, wantDetails: true},
		"뒤늦게 상세 허용":    {atDetection: model.VisibilityPrivate, restart: true, allowNow: true},
		"상세 허용 취소":     {atDetection: model.VisibilityPrivate, restart: true, allowThen: true},
		"계속 상세 허용":     {atDetection: model.VisibilityPrivate, restart: true, allowThen: true, allowNow: true, wantDetails: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSource(model.RepoData{Ref: app, Identity: appIdentity})
			s.data[rel.Key()] = model.RepoData{Identity: appIdentity, Ref: rel}
			r := &recorder{name: "Webhook", err: errors.New("503")}
			o := opts(s, filepath.Join(t.TempDir(), "state.json"), r)
			o.Refs = append(o.Refs, rel)
			o.PrivateDetails = tc.allowThen
			m := mustNew(t, o)
			m.Poll(t.Context())

			bad := appData(2, "failure")
			bad.Private, bad.Runs[0].Title = false, "synthetic title"
			s.data[app.Key()] = bad
			s.data[rel.Key()] = model.RepoData{Identity: appIdentity, Ref: rel, Private: tc.atDetection == model.VisibilityPrivate}
			if tc.atDetection == model.VisibilityUnknown {
				s.errs[rel.Key()] = errors.New("404")
			}
			m.Poll(t.Context())
			if len(m.Snapshot().NotifyErrors) != 1 {
				t.Fatal("첫 전송 실패가 기록되지 않음")
			}

			s.data[rel.Key()] = model.RepoData{Identity: appIdentity, Ref: rel, Private: tc.privateNow}
			delete(s.errs, rel.Key())
			if tc.restart {
				o.PrivateDetails = tc.allowNow
				m = mustNew(t, o)
			}
			r.err = nil
			m.Poll(t.Context())
			events := m.Snapshot().Events
			if len(events) != 1 || events[0].Title != bad.Runs[0].Title {
				t.Fatal("로컬 기록은 그대로여야 한다")
			}
			want := events[0]
			if !tc.wantDetails {
				want = notify.Redact(want)
			}
			if len(r.got) != 1 || !reflect.DeepEqual(r.got[0], want) {
				t.Errorf("재전송=%+v, want %+v", r.got, want)
			}
		})
	}
}

// orderedSource는 first의 조회가 끝난 뒤에 나머지를 조회해 실행 순서를 고정한다.
type orderedSource struct {
	*source
	first string
	mu    sync.Mutex
	done  chan struct{}
}

func (s *orderedSource) reset() { s.mu.Lock(); s.done = make(chan struct{}); s.mu.Unlock() }

func (s *orderedSource) Fetch(ctx context.Context, ref model.RepoRef) (model.RepoData, error) {
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if ref.Key() == s.first {
		defer close(done)
	} else {
		<-done
	}
	return s.source.Fetch(ctx, ref)
}

// 한 저장소가 요청 한도에 걸려 조회가 멈추면, 다시 확인하지 못한 저장소의 상세 내용을 재전송하면 안 된다.
func TestRetryWhilePausedDoesNotRevealDetails(t *testing.T) {
	other := model.RepoRef{Owner: "octo", Name: "other"}
	public := func(id int64, conclusion string) model.RepoData {
		d := appData(id, conclusion)
		d.Private = false
		return d
	}
	for name, limitApp := range map[string]bool{"다른 저장소가 한도에 걸림": false, "같은 저장소가 한도에 걸림": true} {
		t.Run(name, func(t *testing.T) {
			now := t0
			s := newSource(public(1, "success"))
			s.data[other.Key()] = model.RepoData{Ref: other, Identity: model.RepoIdentity{ID: 8034, FullName: other.FullName()}}
			chans := []*recorder{{name: "A"}, {name: "B"}, {name: "C"}}
			o := opts(s, "", chans[0], chans[1], chans[2])
			ordered := &orderedSource{source: s, first: app.Key()}
			o.Source = ordered
			o.Refs, o.Now = append(o.Refs, other), func() time.Time { return now }
			m := mustNew(t, o)
			poll := func() { ordered.reset(); m.Poll(context.Background()) }
			poll()

			for _, c := range chans {
				c.err = errors.New("503")
			}
			s.data[app.Key()] = public(2, "failure")
			limit := &model.RateLimitError{Until: t0.Add(10 * time.Minute)}
			if limitApp {
				poll() // 감지와 첫 전송 실패
				s.errs[app.Key()] = limit
			} else {
				s.errs[other.Key()] = limit
			}
			poll()

			s.data[app.Key()] = appData(2, "failure") // 멈춘 동안 Private으로 전환
			for _, c := range chans {
				c.err = nil
			}
			calls := s.calls
			now = now.Add(time.Minute)
			poll()
			if s.calls != calls {
				t.Fatalf("한도 중 조회가 일어남: %d", s.calls-calls)
			}
			for _, c := range chans {
				if len(c.got) != 1 || c.got[0].Repo == "octo/app" || c.got[0].Title+c.got[0].URL != "" {
					t.Errorf("%s: sent=%+v", c.name, c.got)
				}
			}
		})
	}
}

// 재시작 직후 저장된 "공개" 기록만으로는 상세 내용을 보내지 않는다.
func TestRestartDoesNotTrustStoredPublic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	public := func(id int64, conclusion string) model.RepoData {
		d := appData(id, conclusion)
		d.Private = false
		return d
	}
	s := newSource(public(1, "success"))
	m := mustNew(t, opts(s, path, &recorder{name: "A", err: errors.New("503")}))
	m.Poll(context.Background())
	s.data[app.Key()] = public(2, "failure")
	m.Poll(context.Background())

	s.errs[app.Key()] = &model.RateLimitError{Until: t0.Add(time.Hour)}
	r := &recorder{name: "A"}
	mustNew(t, opts(s, path, r)).Poll(context.Background())
	if len(r.got) != 1 || r.got[0].Repo == "octo/app" {
		t.Errorf("sent=%+v", r.got)
	}
}
