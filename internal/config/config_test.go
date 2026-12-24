package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const minimal = `{"repositories":[{"name":"octo/app"}]}`

func TestParseAppliesDefaults(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8080" || c.PollInterval != time.Minute || c.History != 50 || c.APIBaseURL != "https://api.github.com" || !c.NotifyRecovery || !c.NotifyDeployFailure {
		t.Errorf("defaults=%+v", c)
	}
	if len(c.Repos) != 1 || c.Repos[0].FullName() != "octo/app" {
		t.Errorf("repos=%+v", c.Repos)
	}
}

func TestParseReadsValues(t *testing.T) {
	c, err := Parse([]byte(`{"listen":"127.0.0.1:9000","poll_interval":"2m","history":20,"repositories":[{"name":"a/b","branch":"release/1.x"},{"name":"a/b"}],"notify":{"recovery":false,"deploy_failure":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.PollInterval != 2*time.Minute || c.History != 20 || c.Repos[0].Branch != "release/1.x" || c.NotifyRecovery || c.NotifyDeployFailure {
		t.Errorf("config=%+v", c)
	}
}

func TestParseRejects(t *testing.T) {
	tests := map[string]string{
		"저장소 없음":      `{"repositories":[]}`,
		"이름 형식":       `{"repositories":[{"name":"no-slash"}]}`,
		"경로 조작":       `{"repositories":[{"name":"a/.."}]}`,
		"중복":          `{"repositories":[{"name":"a/b"},{"name":"A/B"}]}`,
		"너무 짧은 주기":    `{"poll_interval":"5s","repositories":[{"name":"a/b"}]}`,
		"주기 형식":       `{"poll_interval":"abc","repositories":[{"name":"a/b"}]}`,
		"집계 범위":       `{"history":101,"repositories":[{"name":"a/b"}]}`,
		"오타 필드":       `{"repositries":[],"repositories":[{"name":"a/b"}]}`,
		"토큰 필드":       `{"token":"x","repositories":[{"name":"a/b"}]}`,
		"평문 HTTP API": `{"api_base_url":"http://ghe.example.com/api/v3","repositories":[{"name":"a/b"}]}`,
		"listen 형식":   `{"listen":"8080","repositories":[{"name":"a/b"}]}`,
		"뒤에 붙은 데이터":   minimal + `{}`,
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(in)); err == nil {
				t.Error("오류가 나야 한다")
			}
		})
	}
}

func TestParseRejectsSecretWithoutEchoingIt(t *testing.T) {
	tok := "ghp" + "_" + strings.Repeat("a1B2", 10)
	_, err := Parse([]byte(`{"repositories":[{"name":"a/b","branch":"` + tok + `"}]}`))
	if err == nil {
		t.Fatal("설정 파일에 든 토큰을 거부해야 한다")
	}
	if strings.Contains(err.Error(), tok) {
		t.Error("오류 메시지에 토큰이 노출됨")
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSecretsFromEnv(t *testing.T) {
	s, err := LoadSecrets(env(map[string]string{"GHCM_GITHUB_TOKEN": " tok\n", "GHCM_SLACK_WEBHOOK_URL": "https://example.com/x"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.GitHubToken.Reveal() != "tok" || s.SlackURL.Empty() || !s.DiscordURL.Empty() {
		t.Error("환경변수를 읽지 못함")
	}
}

func TestSecretsIgnoreAmbientGitHubToken(t *testing.T) {
	// 권한이 넓은 다른 용도의 토큰을 모르고 쓰는 일을 막는다.
	s, err := LoadSecrets(env(map[string]string{"GITHUB_TOKEN": "x", "GH_TOKEN": "y"}))
	if err != nil || !s.GitHubToken.Empty() {
		t.Errorf("err=%v empty=%v", err, s.GitHubToken.Empty())
	}
}

func TestSecretsTokenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("filetok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSecrets(env(map[string]string{"GHCM_GITHUB_TOKEN_FILE": p}))
	if err != nil || s.GitHubToken.Reveal() != "filetok" {
		t.Fatalf("err=%v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSecrets(env(map[string]string{"GHCM_GITHUB_TOKEN_FILE": p})); err == nil {
		t.Error("다른 사용자가 읽을 수 있는 토큰 파일은 거부해야 한다")
	}
}

func TestSecretsRejectPlainHTTPWebhookWithoutEcho(t *testing.T) {
	_, err := LoadSecrets(env(map[string]string{"GHCM_WEBHOOK_URL": "http://hooks.example.com/very-secret"}))
	if err == nil || strings.Contains(err.Error(), "very-secret") {
		t.Errorf("err=%v", err)
	}
	if _, err := LoadSecrets(env(map[string]string{"GHCM_WEBHOOK_URL": "http://127.0.0.1:9/hook"})); err != nil {
		t.Errorf("루프백 HTTP는 허용해야 한다: %v", err)
	}
}

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:1": true, "localhost:1": true, "[::1]:1": true, ":8080": false, "0.0.0.0:1": false, "192.168.0.2:1": false} {
		if IsLoopback(addr) != want {
			t.Errorf("IsLoopback(%q)=%v", addr, !want)
		}
	}
}

func TestExampleFileIsValid(t *testing.T) {
	if _, err := Parse([]byte(Example)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != Example {
		t.Error("config.example.json과 Example이 다르다")
	}
}

func TestDeployRules(t *testing.T) {
	c, err := Parse([]byte(`{"repositories":[{"name":"Octo/App","deploy":[{"name":"workers","workflow":"deploy.yml","job":"deploy","step":"Publish","any_ref":true}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := c.DeployRules["octo/app"]
	if len(r) != 1 || r[0].Name != "workers" || r[0].Workflow != "deploy.yml" || r[0].Job != "deploy" || r[0].Step != "Publish" || !r[0].AnyRef {
		t.Errorf("rules=%+v", r)
	}
	for name, rule := range map[string]string{
		"이름 없음":      `{"workflow":"a"}`,
		"워크플로 없음":    `{"name":"a"}`,
		"Job 없이 단계만": `{"name":"a","workflow":"b","step":"c"}`,
		"이름 중복":      `{"name":"a","workflow":"b"},{"name":"a","workflow":"c"}`,
	} {
		if _, err := Parse([]byte(`{"repositories":[{"name":"a/b","deploy":[` + rule + `]}]}`)); err == nil {
			t.Errorf("%s: 오류가 나야 한다", name)
		}
	}
}

func TestProtectedNames(t *testing.T) {
	c, err := Parse([]byte(`{"repositories":[{"name":"a/default"},{"name":"a/open","public":true},{"name":"a/mixed","public":true},{"name":"a/mixed","branch":"rel"},{"name":"a/Closed","public":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	// 명시하지 않았거나, 브랜치별 등록이 엇갈리거나, 마지막 조회에서 공개를 확인하지 못했으면 보호한다.
	got, unverified := c.ProtectedNames(map[string]bool{"a/default": true, "a/open": true, "a/mixed": true})
	want := []string{"a/default", "a/mixed", "a/Closed"}
	if !slices.Equal(got, want) || unverified != 1 {
		t.Errorf("got=%v unverified=%d, want %v 1", got, unverified, want)
	}
}

func TestPrivateDetailsAreOffByDefault(t *testing.T) {
	c, _ := Parse([]byte(minimal))
	on, err := Parse([]byte(`{"repositories":[{"name":"a/b"}],"notify":{"private_details":true}}`))
	if err != nil || c.PrivateDetails || !on.PrivateDetails {
		t.Errorf("err=%v default=%v on=%v", err, c.PrivateDetails, on.PrivateDetails)
	}
}
