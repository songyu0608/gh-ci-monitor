// Package secret은 토큰처럼 노출되면 안 되는 값을 다루고, 텍스트에서 비밀정보 패턴을 찾는다.
package secret

import (
	"encoding/json"
	"log/slog"
	"regexp"
)

const masked = "[비공개]"

// Value는 로그, fmt, JSON 어디에 넣어도 원문이 나오지 않는 문자열이다.
// 원문은 Reveal로만 꺼낼 수 있으므로 사용처를 검색으로 확인할 수 있다.
type Value struct{ raw string }

func New(s string) Value                     { return Value{raw: s} }
func (v Value) Reveal() string               { return v.raw }
func (v Value) Empty() bool                  { return v.raw == "" }
func (v Value) String() string               { return masked }
func (v Value) GoString() string             { return masked }
func (v Value) LogValue() slog.Value         { return slog.StringValue(masked) }
func (v Value) MarshalJSON() ([]byte, error) { return json.Marshal(masked) }

// Rule은 비밀정보 패턴 하나다.
type Rule struct {
	Name string
	re   *regexp.Regexp
}

var rules = []Rule{
	{"GitHub 토큰", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{36,}`)},
	{"GitHub fine-grained 토큰", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}`)},
	{"Slack Webhook URL", regexp.MustCompile(`hooks\.slack(-gov)?\.com/(services|workflows|triggers)/[A-Za-z0-9/]{20,}`)},
	{"Discord Webhook URL", regexp.MustCompile(`discord(app)?\.com/api/(v\d+/)?webhooks/\d+/[\w-]{20,}`)},
	{"개인 키", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
}

// Find는 text에 들어 있는 첫 비밀정보의 종류를 돌려준다. 없으면 빈 문자열이다.
// 발견한 값 자체는 돌려주지 않는다.
func Find(text string) string {
	for _, r := range rules {
		if r.re.MatchString(text) {
			return r.Name
		}
	}
	return ""
}
