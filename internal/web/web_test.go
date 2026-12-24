package web

import (
	"encoding/json"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(Files(), name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// dictionary는 언어 → 키 → 문구 목록이다. 복수형이 있으면 문구가 둘 이상이다.
func dictionary(t *testing.T) map[string]map[string][]string {
	t.Helper()
	src := read(t, "i18n.js")
	_, body, ok := strings.Cut(src, "const MESSAGES = ")
	if !ok {
		t.Fatal("MESSAGES를 찾을 수 없음")
	}
	var raw map[string]map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimSpace(body), ";")), &raw); err != nil {
		t.Fatalf("순수 JSON이어야 한다: %v", err)
	}
	out := map[string]map[string][]string{}
	for lang, entries := range raw {
		out[lang] = map[string][]string{}
		for key, v := range entries {
			switch v := v.(type) {
			case string:
				out[lang][key] = []string{v}
			case map[string]any:
				if v["other"] == nil {
					t.Errorf("%s/%s: other가 필요하다", lang, key)
				}
				for _, s := range v {
					out[lang][key] = append(out[lang][key], s.(string))
				}
			}
		}
	}
	return out
}

var placeholder = regexp.MustCompile(`\{\w+\}`)

func placeholders(s string) []string {
	p := placeholder.FindAllString(s, -1)
	slices.Sort(p)
	return slices.Compact(p)
}

func TestEveryLanguageHasTheSameKeysAndPlaceholders(t *testing.T) {
	d := dictionary(t)
	if got := slices.Sorted(maps.Keys(d)); !slices.Equal(got, []string{"en", "ja", "ko"}) {
		t.Fatalf("languages=%v", got)
	}
	for lang, entries := range d {
		for key := range d["ko"] {
			if len(entries[key]) == 0 {
				t.Errorf("%s: %q 번역이 없음", lang, key)
			}
		}
		for key, texts := range entries {
			if len(d["ko"][key]) == 0 {
				t.Errorf("%s: 한국어에 없는 키 %q", lang, key)
				continue
			}
			for _, s := range texts {
				if s == "" || !slices.Equal(placeholders(s), placeholders(d["ko"][key][0])) {
					t.Errorf("%s/%s: 자리표시자가 다르거나 비어 있음: %q", lang, key, s)
				}
			}
		}
	}
}

func TestTranslationsUseTheirOwnScript(t *testing.T) {
	hangul := regexp.MustCompile(`\p{Hangul}`)
	japanese := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]`)
	d := dictionary(t)
	for key, texts := range d["ja"] {
		if hangul.MatchString(texts[0]) {
			t.Errorf("ja/%s에 한글이 있음: %s", key, texts[0])
		}
	}
	for key, texts := range d["en"] {
		for _, s := range texts {
			if hangul.MatchString(s) || japanese.MatchString(s) {
				t.Errorf("en/%s: %s", key, s)
			}
		}
	}
}

func TestServerMessagesAreTranslated(t *testing.T) {
	ko := dictionary(t)["ko"]
	for code, text := range model.Messages {
		if got := ko["msg."+code]; len(got) != 1 || got[0] != text {
			t.Errorf("msg.%s=%v, CLI 문구 %q와 같아야 한다", code, got, text)
		}
	}
	for _, h := range []model.Health{model.HealthPassing, model.HealthFailing, model.HealthUnknown, model.HealthUnconfirmed, model.HealthError} {
		if len(ko["health."+string(h)]) == 0 {
			t.Errorf("health.%s 없음", h)
		}
	}
	for _, k := range []model.EventKind{model.EventCIFailure, model.EventCIRecovery, model.EventDeployFailure} {
		if len(ko["event."+string(k)]) == 0 {
			t.Errorf("event.%s 없음", k)
		}
	}
}

func TestKeysUsedByThePageExist(t *testing.T) {
	ko := dictionary(t)["ko"]
	used := 0
	for name, re := range map[string]*regexp.Regexp{
		"app.js":     regexp.MustCompile(`\bt\("([\w.]+)"`),
		"index.html": regexp.MustCompile(`data-i18n(?:-label)?="([\w.]+)"`),
	} {
		for _, m := range re.FindAllStringSubmatch(read(t, name), -1) {
			used++
			if len(ko[m[1]]) == 0 {
				t.Errorf("%s: 없는 키 %q", name, m[1])
			}
		}
	}
	if used < 60 {
		t.Errorf("검사한 키가 %d개뿐이다", used)
	}
}

// 화면 코드에 문구를 직접 쓰면 번역되지 않는다. 주석은 제외한다.
func TestPageHasNoHardcodedText(t *testing.T) {
	hangul := regexp.MustCompile(`\p{Hangul}`)
	for i, line := range strings.Split(read(t, "app.js"), "\n") {
		code, _, _ := strings.Cut(line, "//")
		if hangul.MatchString(code) {
			t.Errorf("app.js:%d %s", i+1, strings.TrimSpace(line))
		}
	}
	// el(태그, 속성, "문구")처럼 자식으로 직접 넣은 글자는 언어와 관계없이 번역 대상이다.
	child := regexp.MustCompile(`\}, "[^"]*\p{L}[^"]*"`)
	for _, m := range child.FindAllString(read(t, "app.js"), -1) {
		t.Errorf("app.js: 번역되지 않는 문구 %s", m)
	}
	page := regexp.MustCompile(`(?s)<noscript>.*?</noscript>|<button[^>]*data-lang.*?</button>`).ReplaceAllString(read(t, "index.html"), "")
	if hangul.MatchString(page) {
		t.Error("index.html에 번역되지 않는 문구가 있음")
	}
}
