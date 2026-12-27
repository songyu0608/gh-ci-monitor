package monitor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/notify"
)

// testdata의 파일은 상태 형식 1~3을 쓰던 커밋(9cb6a00, 0b1e714, 89e466f)을 실제로 빌드해
// 가짜 API로 만든 것이다. 4와 5는 각각 e1485f3, cad86d8에서 가상 Source와 실패한 Webhook으로 만들었다.
// vault는 Private으로 확인된 뒤 404가 되었고, site는 실패 알림 2건을 전송하지 못한 상태다.
var (
	vault = model.RepoRef{Owner: "acme-demo", Name: "vault"}
	site  = model.RepoRef{Owner: "acme-demo", Name: "site"}
)

func legacy(t *testing.T, version int) (Options, *source, *recorder) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("testdata/state-v%d.json", version))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &source{data: map[string]model.RepoData{}, errs: map[string]error{vault.Key(): errors.New("404"), site.Key(): errors.New("404")}}
	r := &recorder{name: "Webhook"}
	o := opts(s, path, r)
	o.Refs = []model.RepoRef{vault, site}
	st, _, err := loadState(path, time.Now())
	if err != nil || len(st.Pending) == 0 {
		t.Fatalf("pending=%d err=%v", len(st.Pending), err)
	}
	now := st.Pending[0].Event.OccurredAt.Add(time.Minute)
	o.Now = func() time.Time { return now }
	return o, s, r
}

func TestUpgradeKeepsPrivacyAndPendingAlerts(t *testing.T) {
	for v := 1; v <= 5; v++ {
		t.Run(fmt.Sprintf("v%d", v), func(t *testing.T) {
			o, _, r := legacy(t, v)
			m := mustNew(t, o)
			if _, err := os.Stat(o.StatePath + ".corrupt"); err == nil {
				t.Error("정상적인 이전 형식을 손상된 파일로 처리하면 안 된다")
			}
			repos := m.Snapshot().Repos
			if repos[0].Visibility != model.VisibilityPrivate {
				t.Errorf("vault=%q, 기존 Private 판정을 유지해야 한다", repos[0].Visibility)
			}
			want := model.VisibilityUnknown
			if v >= 4 {
				want = model.VisibilityPublic // v4부터 명시한 판정은 이관해도 유지한다.
			}
			if repos[1].Visibility != want {
				t.Errorf("site=%q, want %q", repos[1].Visibility, want)
			}
			if len(repos[1].Runs) == 0 || len(m.Snapshot().Events) != 2 {
				t.Errorf("runs=%d events=%d", len(repos[1].Runs), len(m.Snapshot().Events))
			}

			m.Poll(context.Background()) // 업그레이드 후 첫 조회가 모두 404
			if got := m.Snapshot().Repos[0].Visibility; got != model.VisibilityPrivate {
				t.Errorf("404 뒤 vault=%q", got)
			}
			if c, err := ConfirmedPublic(o.StatePath); err != nil || len(c) != 0 {
				t.Errorf("confirmed=%v err=%v", c, err)
			}
			if len(r.got) != 2 {
				t.Fatalf("미전송 알림 %d건, want 2", len(r.got))
			}
			for _, e := range r.got {
				if e.Repo == "acme-demo/site" || e.URL != "" {
					t.Errorf("공개를 다시 확인하지 못했는데 상세가 전송됨: %+v", e)
				}
			}
		})
	}
}

func TestUpgradeRedactsPendingEvenAfterPublicConfirmation(t *testing.T) {
	for v := 1; v <= 5; v++ {
		t.Run(fmt.Sprintf("v%d", v), func(t *testing.T) {
			o, s, r := legacy(t, v)
			o.PrivateDetails = true // 지금의 허용으로 과거 동의까지 가정하지 않는다.
			m := mustNew(t, o)
			var want []model.Event
			for _, d := range m.st.Pending {
				want = append(want, notify.Redact(d.Event))
			}
			// 저장된 실행과 배포를 그대로 다시 조회한 상황
			st := m.st.Repos[site.Key()]
			s.data[vault.Key()] = model.RepoData{Ref: vault, Identity: model.RepoIdentity{ID: 7034, FullName: "acme-demo/new-site"}}
			delete(s.errs, vault.Key())
			s.data[site.Key()] = model.RepoData{Ref: site, Identity: s.data[vault.Key()].Identity, Branch: "main", Runs: st.Runs, Deployments: st.Deployments}
			delete(s.errs, site.Key())
			m.Poll(context.Background())
			m.Poll(context.Background())
			if public, err := ConfirmedPublic(o.StatePath); err != nil || !public[site.Key()] {
				t.Fatalf("현재 공개가 확인되어야 한다: %v, %v", public, err)
			}
			if len(r.got) != 2 || !reflect.DeepEqual(r.got, want) {
				t.Errorf("이관한 2건만 상세 없이 한 번씩 보내야 한다: %+v", r.got)
			}
		})
	}
}

func TestNewerStateFileIsNotTouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	body := `{"version":99,"repos":{}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(opts(newSource(appData(1, "success")), path)); err == nil {
		t.Error("더 새로운 버전의 상태를 버리고 시작하면 안 된다")
	}
	if b, _ := os.ReadFile(path); string(b) != body {
		t.Error("파일이 바뀜")
	}
}
