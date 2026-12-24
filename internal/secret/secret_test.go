package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestValueNeverPrintsRaw(t *testing.T) {
	v := New("raw-value")
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "token", v, "wrapped", struct{ T Value }{v})
	js, _ := json.Marshal(map[string]any{"t": v})
	for _, s := range []string{fmt.Sprint(v), fmt.Sprintf("%v %+v %#v %s %q", v, v, v, v, v), fmt.Sprintf("%+v %#v", struct{ T Value }{v}, struct{ T Value }{v}), buf.String(), string(js)} {
		if strings.Contains(s, "raw-value") {
			t.Errorf("원문 노출: %s", s)
		}
	}
	if v.Reveal() != "raw-value" {
		t.Error("Reveal은 원문을 돌려줘야 한다")
	}
}

func TestFind(t *testing.T) {
	// 이 파일 자체가 검사에 걸리지 않도록 나눠서 조립한다.
	x := strings.Repeat("a1B2", 12)
	hits := []string{
		"ghp" + "_" + x, "ghs" + "_" + x, "github" + "_pat_" + x,
		"https://hooks.slack" + ".com/services/" + "T000/B000/" + x,
		"https://discord" + ".com/api/webhooks/" + "123456/" + x,
		"-----BEGIN RSA " + "PRIVATE KEY-----",
	}
	for i, h := range hits {
		if Find("prefix "+h+" suffix") == "" {
			t.Errorf("hits[%d]를 찾지 못함", i)
		}
	}
	for _, m := range []string{"ghp_xxx", "github_pat_...", "https://hooks.slack.com/services/...", "GHCM_GITHUB_TOKEN"} {
		if got := Find(m); got != "" {
			t.Errorf("%q를 %s(으)로 오탐", m, got)
		}
	}
}
