// Package notify는 이벤트를 외부 채널로 전송한다.
// Webhook URL은 그 자체가 비밀정보이므로 오류 메시지에 절대 포함하지 않는다.
package notify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

type Notifier interface {
	Name() string
	Send(ctx context.Context, e model.Event) error
}

type hook struct {
	name    string
	url     secret.Value
	payload func(model.Event) any
}

var client = &http.Client{
	Timeout: 10 * time.Second,
	// 다른 주소로 내용을 넘기지 않도록 리다이렉트는 실패로 처리한다.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func NewSlack(u secret.Value) Notifier {
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return hook{"Slack", u, func(e model.Event) any {
		return map[string]any{"text": truncate(esc.Replace(Text(e)), 3000)}
	}}
}

func NewDiscord(u secret.Value) Notifier {
	return hook{"Discord", u, func(e model.Event) any {
		return map[string]any{
			"content":          truncate(Text(e), 1900),
			"allowed_mentions": map[string]any{"parse": []string{}},
		}
	}}
}

func NewWebhook(u secret.Value) Notifier {
	return hook{"Webhook", u, func(e model.Event) any { return e }}
}

func (h hook) Name() string { return h.name }

func (h hook) Send(ctx context.Context, e model.Event) error {
	body, err := json.Marshal(h.payload(e))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url.Reveal(), bytes.NewReader(body))
	if err != nil {
		return model.NewProblem(model.MsgHookURL, "")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gh-ci-monitor")
	resp, err := client.Do(req)
	if err != nil {
		// *url.Error는 전체 URL을 포함하므로 안쪽 원인만 남긴다.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return model.NewProblem(model.MsgHookNetwork, err.Error())
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return model.NewProblem(model.MsgHookStatus, strconv.Itoa(resp.StatusCode))
	}
	return nil
}

// Redact는 Private 저장소를 짐작할 수 있는 내용을 모두 지우고 종류와 시각만 남긴다.
func Redact(e model.Event) model.Event {
	return model.Event{
		ID: fmt.Sprintf("%x", sha256.Sum256([]byte(e.ID)))[:16], Kind: e.Kind, Repo: redactedRepo, Private: true, OccurredAt: e.OccurredAt,
	}
}

const redactedRepo = "Private 저장소 (자세한 내용은 대시보드에서 확인)"

// Text는 채널 공통 메시지를 만든다. 채널별 이스케이프는 호출하는 쪽에서 한다.
func Text(e model.Event) string {
	var b strings.Builder
	label := map[model.EventKind]string{
		model.EventCIFailure: "🔴 CI 실패", model.EventCIRecovery: "🟢 CI 복구", model.EventDeployFailure: "🔴 배포 실패",
	}[e.Kind]
	fmt.Fprintf(&b, "%s: %s", label, e.Repo)
	if e.Environment != "" {
		fmt.Fprintf(&b, "\n환경: %s", e.Environment)
	}
	if e.Workflow != "" {
		fmt.Fprintf(&b, "\n워크플로: %s #%d", e.Workflow, e.RunNumber)
		if e.Attempt > 1 {
			fmt.Fprintf(&b, " (재시도 %d회차)", e.Attempt)
		}
	}
	if e.Branch != "" {
		fmt.Fprintf(&b, "\n브랜치: %s", e.Branch)
	}
	if e.Title != "" {
		fmt.Fprintf(&b, "\n제목: %s", truncate(e.Title, 200))
	}
	for i, j := range e.FailedJobs {
		if i == 5 {
			fmt.Fprintf(&b, "\n외 실패 Job %d개", len(e.FailedJobs)-i)
			break
		}
		fmt.Fprintf(&b, "\n실패 Job: %s", j.Name)
		for _, s := range j.FailedSteps {
			fmt.Fprintf(&b, " > %s", s.Name)
		}
	}
	if e.Truncated {
		b.WriteString("\nJob이 많아 일부만 조회했습니다")
	}
	if e.URL != "" {
		fmt.Fprintf(&b, "\n%s", e.URL)
	}
	return b.String()
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
