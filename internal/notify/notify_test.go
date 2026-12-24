package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

var failure = model.Event{
	ID: "e1", Kind: model.EventCIFailure, Repo: "octo/app", Workflow: "CI", RunNumber: 12, Attempt: 2, Branch: "main",
	Title: "fix <!channel> @everyone & more", Actor: "kim", URL: "https://github.com/octo/app/actions/runs/1",
	FailedJobs: []model.Job{{Name: "test", FailedSteps: []model.Step{{Number: 3, Name: "go test"}}}},
	OccurredAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
}

func capture(t *testing.T, status int) (string, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		if status == http.StatusFound {
			w.Header().Set("Location", "https://example.com/elsewhere")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s.URL + "/super-secret-path", &got
}

func TestSlackMessage(t *testing.T) {
	url, got := capture(t, 200)
	if err := NewSlack(secret.New(url)).Send(context.Background(), failure); err != nil {
		t.Fatal(err)
	}
	text := (*got)["text"].(string)
	for _, want := range []string{"octo/app", "CI #12", "재시도 2회차", "main", "test", "go test", failure.URL} {
		if !strings.Contains(text, want) {
			t.Errorf("%q 없음: %s", want, text)
		}
	}
	if strings.Contains(text, "<!channel>") || !strings.Contains(text, "&lt;!channel&gt;") {
		t.Errorf("커밋 제목의 멘션을 이스케이프해야 한다: %s", text)
	}
}

func TestDiscordDisablesMentionsAndLimitsLength(t *testing.T) {
	url, got := capture(t, 204)
	e := failure
	e.Title = strings.Repeat("가", 5000)
	if err := NewDiscord(secret.New(url)).Send(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune((*got)["content"].(string))); n > 2000 {
		t.Errorf("길이 %d > 2000", n)
	}
	parse, ok := (*got)["allowed_mentions"].(map[string]any)["parse"].([]any)
	if !ok || len(parse) != 0 {
		t.Errorf("allowed_mentions=%v", (*got)["allowed_mentions"])
	}
}

func TestWebhookSendsEventJSON(t *testing.T) {
	url, got := capture(t, 200)
	if err := NewWebhook(secret.New(url)).Send(context.Background(), failure); err != nil {
		t.Fatal(err)
	}
	if (*got)["kind"] != "ci_failure" || (*got)["repo"] != "octo/app" {
		t.Errorf("payload=%v", *got)
	}
}

func TestErrorsDoNotLeakURL(t *testing.T) {
	for _, status := range []int{404, 500, 302} {
		url, _ := capture(t, status)
		err := NewSlack(secret.New(url)).Send(context.Background(), failure)
		if err == nil || strings.Contains(err.Error(), "super-secret-path") {
			t.Errorf("status %d: err=%v", status, err)
		}
	}
	err := NewSlack(secret.New("http://127.0.0.1:1/super-secret-path")).Send(context.Background(), failure)
	if err == nil || strings.Contains(err.Error(), "super-secret-path") {
		t.Errorf("연결 실패: err=%v", err)
	}
	err = NewSlack(secret.New("http://bad host/super-secret-path")).Send(context.Background(), failure)
	if err == nil || strings.Contains(err.Error(), "super-secret-path") {
		t.Errorf("잘못된 URL: err=%v", err)
	}
}

func TestMessageKinds(t *testing.T) {
	if s := Text(model.Event{Kind: model.EventCIRecovery, Repo: "a/b", Workflow: "CI"}); !strings.Contains(s, "복구") {
		t.Error(s)
	}
	if s := Text(model.Event{Kind: model.EventDeployFailure, Repo: "a/b", Environment: "production"}); !strings.Contains(s, "배포 실패") || !strings.Contains(s, "production") {
		t.Error(s)
	}
}

func TestRedactKeepsNothingIdentifying(t *testing.T) {
	e := failure
	e.ID, e.RepoKey, e.Private, e.SHA, e.Environment = "ci_failure:octo/app:1.1", "octo/app", true, "abc", "prod-kr"
	r := Redact(e)
	js, _ := json.Marshal(r)
	for _, leak := range []string{"octo", "app", "fix", "kim", "github.com", "go test", "abc", "prod-kr", `"main"`} {
		if strings.Contains(string(js), leak) || strings.Contains(Text(r), leak) {
			t.Errorf("%q 노출: %s / %s", leak, js, Text(r))
		}
	}
	if r.Kind != e.Kind || !r.OccurredAt.Equal(e.OccurredAt) || !strings.Contains(Text(r), "대시보드") {
		t.Errorf("redacted=%+v", r)
	}
	other := e
	other.ID = "ci_failure:octo/app:2.1"
	if r.ID == "" || r.ID == Redact(other).ID || r.ID != Redact(e).ID {
		t.Error("받는 쪽에서 중복을 구분할 수 있는 ID여야 한다")
	}
}

func TestTruncatedJobsAreMentioned(t *testing.T) {
	e := failure
	e.Truncated = true
	if !strings.Contains(Text(e), "일부만") {
		t.Error(Text(e))
	}
}
