package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

func exec(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, func(k string) string { return env[k] }, &out, &errb)
	return code, out.String(), errb.String()
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// 개인 설정과 토큰이 있는 컴퓨터에서 데모를 내보내도 아무것도 섞이지 않아야 한다.
func TestExportContainsNoPrivateData(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "gh-ci-monitor"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "gh-ci-monitor", "config.json"), []byte(`{"repositories":[{"name":"private-owner/private-app"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := []string{}
	getenv := func(k string) string { reads = append(reads, k); return "marker-secret-value" }
	dir := filepath.Join(t.TempDir(), "site")
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"export", "-out", dir}, getenv, &out, &errb); code != 0 {
		t.Fatalf("code=%d %s", code, errb.String())
	}
	if len(reads) != 0 {
		t.Errorf("데모가 환경변수를 읽음: %v", reads)
	}
	files := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, _ := os.ReadFile(p)
		for _, bad := range []string{"private-owner", "private-app", "marker-secret-value", home} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s에 %q가 들어 있음", p, bad)
			}
		}
		return nil
	})
	if files < 4 {
		t.Errorf("files=%d", files)
	}
	b, err := os.ReadFile(filepath.Join(dir, "api", "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s model.Snapshot
	if err := json.Unmarshal(b, &s); err != nil || !s.Demo || !s.Static || len(s.Events) == 0 {
		t.Errorf("err=%v demo=%v static=%v events=%d", err, s.Demo, s.Static, len(s.Events))
	}
}

func TestDemoCommandsRejectConfigFlag(t *testing.T) {
	for _, cmd := range []string{"demo", "export"} {
		if code, _, _ := exec(t, nil, cmd, "-config", "x.json"); code != 2 {
			t.Errorf("%s: code=%d, want 2", cmd, code)
		}
	}
}

func TestServeRefusesPublicBindWithoutPassword(t *testing.T) {
	p := writeConfig(t, `{"listen":"0.0.0.0:0","repositories":[{"name":"a/b"}]}`)
	code, _, stderr := exec(t, nil, "serve", "-config", p)
	if code != 2 || !strings.Contains(stderr, "GHCM_UI_PASSWORD") {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
	if code, _, stderr = exec(t, map[string]string{"GHCM_UI_PASSWORD": "short"}, "serve", "-config", p); code != 2 || strings.Contains(stderr, "short") {
		t.Errorf("짧은 비밀번호: code=%d stderr=%s", code, stderr)
	}
}

func TestMissingConfigExplainsInit(t *testing.T) {
	code, _, stderr := exec(t, nil, "check", "-config", filepath.Join(t.TempDir(), "none.json"))
	if code != 2 || !strings.Contains(stderr, "init") {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
}

func TestInitDoesNotOverwrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	if code, _, e := exec(t, nil, "init", "-config", p); code != 0 {
		t.Fatalf("code=%d %s", code, e)
	}
	if err := os.WriteFile(p, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := exec(t, nil, "init", "-config", p); code == 0 {
		t.Error("기존 설정을 덮어쓰면 안 된다")
	}
	if b, _ := os.ReadFile(p); string(b) != "mine" {
		t.Error("설정이 바뀜")
	}
}

func api(t *testing.T, conclusion string) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/a/b":
			fmt.Fprint(w, `{"full_name":"a/b","default_branch":"main"}`)
		case "/repos/a/b/actions/workflows":
			fmt.Fprint(w, `{"total_count":1,"workflows":[{"id":1,"state":"active"}]}`)
		case "/repos/a/b/actions/runs":
			fmt.Fprintf(w, `{"workflow_runs":[{"id":1,"name":"CI","run_number":3,"run_attempt":1,"workflow_id":1,"event":"push","status":"completed","conclusion":%q,"created_at":"2026-01-01T00:00:00Z","run_started_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:02:00Z"}]}`, conclusion)
		case "/repos/a/b/actions/runs/1/attempts/1/jobs":
			fmt.Fprint(w, `{"jobs":[{"name":"test","conclusion":"failure","steps":[{"name":"go test","number":2,"conclusion":"failure"}]}]}`)
		case "/repos/a/b/deployments":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestCheckExitCodes(t *testing.T) {
	cfg := func(base, repo string) string {
		return writeConfig(t, fmt.Sprintf(`{"api_base_url":%q,"repositories":[{"name":%q}]}`, base, repo))
	}
	if code, out, e := exec(t, nil, "check", "-config", cfg(api(t, "success"), "a/b")); code != 0 || !strings.Contains(out, "정상") {
		t.Errorf("성공: code=%d %s %s", code, out, e)
	}
	if code, out, _ := exec(t, nil, "check", "-config", cfg(api(t, "failure"), "a/b")); code != 1 || !strings.Contains(out, "test > go test") {
		t.Errorf("실패: code=%d %s", code, out)
	}
	if code, out, _ := exec(t, nil, "check", "-config", cfg(api(t, "success"), "a/none")); code != 2 || !strings.Contains(out, "조회 실패") {
		t.Errorf("조회 실패: code=%d %s", code, out)
	}
	code, out, _ := exec(t, nil, "check", "-json", "-config", cfg(api(t, "success"), "a/b"))
	var s model.Snapshot
	if err := json.Unmarshal([]byte(out), &s); code != 0 || err != nil {
		t.Errorf("json: code=%d err=%v", code, err)
	}
}

func TestUnknownCommand(t *testing.T) {
	if code, _, e := exec(t, nil, "nope"); code != 2 || !strings.Contains(e, "사용법") {
		t.Errorf("code=%d %s", code, e)
	}
}

func TestGuardProtectsNamesUnlessMarkedPublic(t *testing.T) {
	repo := t.TempDir()
	if out, err := osexec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git 없음: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.md"), []byte("see octo/app"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	guard := func(public bool) int {
		p := writeConfig(t, fmt.Sprintf(`{"state_dir":%q,"repositories":[{"name":"octo/app","public":%v}]}`, stateDir, public))
		code, _, _ := exec(t, nil, "guard", "-dir", repo, "-config", p)
		return code
	}
	state := func(private bool) {
		body := fmt.Sprintf(`{"repos":{"octo/app":{"owner":"octo","name":"app","private":%v,"stale":true,"fetched_at":"2020-01-01T00:00:00Z"}}}`, private)
		if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if guard(false) != 1 || guard(true) != 0 {
		t.Error("public을 명시한 저장소만 제외해야 한다")
	}
	state(false) // 예전에 Public이었다는 기록은 근거가 되지 않는다
	if guard(false) != 1 {
		t.Error("과거의 Public 판정을 신뢰하면 안 된다")
	}
	state(true) // public으로 적었더라도 마지막 조회에서 Private이었다면 보호한다
	if guard(true) != 1 {
		t.Error("Private으로 확인된 저장소는 보호해야 한다")
	}
}

func TestCheckReportsUnconfirmed(t *testing.T) {
	var b strings.Builder
	printSummary(&b, model.Snapshot{Repos: []model.RepoStatus{{
		Owner: "a", Name: "b", Health: model.HealthUnconfirmed,
		Workflows:   []model.WorkflowStatus{{Name: "Weekly", Health: model.HealthUnconfirmed}},
		Deployments: []model.Deployment{{Environment: "workers", Source: model.DeployFromActions, State: "unconfirmed", Detail: model.Message{Code: model.MsgJobMissing, Arg: "deploy-x"}}},
	}}})
	for _, want := range []string{"[미확인] a/b", "Weekly", "workers", "deploy-x"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("%q 없음: %s", want, b.String())
		}
	}
	if exitCode(model.Snapshot{Repos: []model.RepoStatus{{Health: model.HealthUnconfirmed}}}) != 2 {
		t.Error("미확인은 성공 종료가 아니다")
	}
}

func TestExposureWarning(t *testing.T) {
	if exposureWarning("127.0.0.1:1") != "" || !strings.Contains(exposureWarning("0.0.0.0:1"), "HTTP") {
		t.Error("외부에서 접근할 수 있는 주소에서만 암호화되지 않음을 알려야 한다")
	}
}
