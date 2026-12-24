// Package config는 개인용 모드의 설정 파일과 비밀정보를 읽는다.
// 데모 모드는 이 패키지를 사용하지 않는다.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

const (
	minInterval = 30 * time.Second
	maxHistory  = 100 // GitHub API가 한 페이지로 돌려주는 최대 실행 수
)

// Example은 init 명령이 만들어 주는 설정 파일이다. config.example.json과 같아야 한다.
const Example = `{
  "listen": "127.0.0.1:8080",
  "poll_interval": "60s",
  "history": 50,
  "repositories": [
    { "name": "OWNER/REPOSITORY" },
    { "name": "OWNER/ANOTHER-REPOSITORY", "branch": "release" }
  ],
  "notify": {
    "recovery": true,
    "deploy_failure": true
  }
}
`

type Config struct {
	Listen              string
	PollInterval        time.Duration
	History             int
	APIBaseURL          string
	StateDir            string
	Repos               []model.RepoRef
	DeployRules         map[string][]model.DeployRule // 키는 RepoRef.Key()
	PrivateDetails      bool                          // Private 저장소 알림에 이름과 내용을 포함할지
	public              map[string]bool               // 모든 등록 건에 public을 명시한 저장소
	NotifyRecovery      bool
	NotifyDeployFailure bool
}

type file struct {
	Listen       string `json:"listen"`
	PollInterval string `json:"poll_interval"`
	History      *int   `json:"history"`
	APIBaseURL   string `json:"api_base_url"`
	StateDir     string `json:"state_dir"`
	Repositories []struct {
		Name   string `json:"name"`
		Branch string `json:"branch"`
		Public bool   `json:"public"`
		Deploy []struct {
			Name     string `json:"name"`
			Workflow string `json:"workflow"`
			Job      string `json:"job"`
			Step     string `json:"step"`
			AnyRef   bool   `json:"any_ref"`
		} `json:"deploy"`
	} `json:"repositories"`
	Notify struct {
		Recovery       *bool `json:"recovery"`
		DeployFailure  *bool `json:"deploy_failure"`
		PrivateDetails bool  `json:"private_details"`
	} `json:"notify"`
}

var repoName = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_-]*)/([A-Za-z0-9._-]+)$`)

// Parse는 설정을 검증한다. 비밀정보로 보이는 값이 있으면 내용을 드러내지 않고 거부한다.
func Parse(b []byte) (Config, error) {
	if kind := secret.Find(string(b)); kind != "" {
		return Config{}, fmt.Errorf("설정 파일에 %s(으)로 보이는 값이 있습니다. 비밀정보는 환경변수로만 전달하세요", kind)
	}
	var f file
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("설정 형식 오류: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("설정 형식 오류: JSON 객체 뒤에 다른 내용이 있습니다")
	}

	c := Config{
		Listen: or(f.Listen, "127.0.0.1:8080"), PollInterval: time.Minute, History: 50,
		APIBaseURL: strings.TrimRight(or(f.APIBaseURL, "https://api.github.com"), "/"), StateDir: f.StateDir,
		DeployRules: map[string][]model.DeployRule{}, PrivateDetails: f.Notify.PrivateDetails, public: map[string]bool{},
		NotifyRecovery:      f.Notify.Recovery == nil || *f.Notify.Recovery,
		NotifyDeployFailure: f.Notify.DeployFailure == nil || *f.Notify.DeployFailure,
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return Config{}, fmt.Errorf("listen은 \"주소:포트\" 형식이어야 합니다: %q", c.Listen)
	}
	if f.PollInterval != "" {
		d, err := time.ParseDuration(f.PollInterval)
		if err != nil || d < minInterval {
			return Config{}, fmt.Errorf("poll_interval은 %s 이상이어야 합니다 (예: \"60s\", \"5m\")", minInterval)
		}
		c.PollInterval = d
	}
	if f.History != nil {
		c.History = *f.History
	}
	if c.History < 1 || c.History > maxHistory {
		return Config{}, fmt.Errorf("history는 1~%d이어야 합니다", maxHistory)
	}
	if !secureURL(c.APIBaseURL) {
		return Config{}, errors.New("api_base_url은 https 주소여야 합니다")
	}

	if len(f.Repositories) == 0 {
		return Config{}, errors.New("repositories에 저장소를 1개 이상 등록하세요")
	}
	seen := map[string]bool{}
	for i, r := range f.Repositories {
		m := repoName.FindStringSubmatch(r.Name)
		if m == nil || m[2] == "." || m[2] == ".." {
			return Config{}, fmt.Errorf("repositories[%d].name은 \"소유자/저장소\" 형식이어야 합니다: %q", i, r.Name)
		}
		ref := model.RepoRef{Owner: m[1], Name: m[2], Branch: r.Branch}
		if seen[ref.Key()] {
			return Config{}, fmt.Errorf("repositories[%d]가 중복입니다: %q", i, r.Name)
		}
		seen[ref.Key()] = true
		c.Repos = append(c.Repos, ref)

		// 같은 저장소를 브랜치별로 등록했는데 표시가 엇갈리면 공개로 보지 않는다.
		full := model.RepoRef{Owner: ref.Owner, Name: ref.Name}.Key()
		before, registered := c.public[full]
		c.public[full] = r.Public && (before || !registered)

		names := map[string]bool{}
		for j, d := range r.Deploy {
			at := fmt.Sprintf("repositories[%d].deploy[%d]", i, j)
			switch {
			case d.Name == "" || d.Workflow == "":
				return Config{}, fmt.Errorf("%s에는 name과 workflow가 필요합니다", at)
			case d.Step != "" && d.Job == "":
				return Config{}, fmt.Errorf("%s.step을 쓰려면 job도 지정하세요", at)
			case names[d.Name]:
				return Config{}, fmt.Errorf("%s.name이 중복입니다: %q", at, d.Name)
			}
			names[d.Name] = true
			c.DeployRules[ref.Key()] = append(c.DeployRules[ref.Key()], model.DeployRule{Name: d.Name, Workflow: d.Workflow, Job: d.Job, Step: d.Step, AnyRef: d.AnyRef})
		}
	}
	return c, nil
}

// ProtectedNames는 공개 파일에 나오면 안 되는 저장소 이름이다.
// 설정에 public을 명시했고 마지막 조회에서도 공개로 확인된 저장소만 제외한다.
// unverified는 명시했지만 확인되지 않아 보호한 저장소의 수다.
func (c Config) ProtectedNames(confirmedPublic map[string]bool) (names []string, unverified int) {
	seen := map[string]bool{}
	for _, r := range c.Repos {
		full := model.RepoRef{Owner: r.Owner, Name: r.Name}.Key()
		if seen[full] || c.public[full] && confirmedPublic[full] {
			continue
		}
		seen[full] = true
		names = append(names, r.FullName())
		if c.public[full] {
			unverified++
		}
	}
	return names, unverified
}

func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := Parse(b)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// DefaultPath는 저장소 밖의 사용자 설정 디렉터리다. 실수로 커밋할 수 없는 위치를 기본값으로 쓴다.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "gh-ci-monitor", "config.json"), nil
}

// StatePath는 상태 파일 경로다. Private 저장소 이름이 들어가므로 역시 저장소 밖에 둔다.
func (c Config) StatePath() (string, error) {
	dir := c.StateDir
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "gh-ci-monitor")
	}
	return filepath.Join(dir, "state.json"), nil
}

type Secrets struct {
	GitHubToken secret.Value
	SlackURL    secret.Value
	DiscordURL  secret.Value
	WebhookURL  secret.Value
	UIPassword  secret.Value
}

// LoadSecrets는 GHCM_ 접두사가 붙은 환경변수만 읽는다.
// 권한이 넓을 수 있는 GITHUB_TOKEN과 GH_TOKEN은 일부러 사용하지 않는다.
func LoadSecrets(getenv func(string) string) (Secrets, error) {
	get := func(k string) secret.Value { return secret.New(strings.TrimSpace(getenv(k))) }
	s := Secrets{
		GitHubToken: get("GHCM_GITHUB_TOKEN"),
		SlackURL:    get("GHCM_SLACK_WEBHOOK_URL"),
		DiscordURL:  get("GHCM_DISCORD_WEBHOOK_URL"),
		WebhookURL:  get("GHCM_WEBHOOK_URL"),
		UIPassword:  get("GHCM_UI_PASSWORD"),
	}
	if path := getenv("GHCM_GITHUB_TOKEN_FILE"); s.GitHubToken.Empty() && path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return Secrets{}, fmt.Errorf("토큰 파일을 읽을 수 없습니다: %w", err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return Secrets{}, fmt.Errorf("토큰 파일을 다른 사용자가 읽을 수 있습니다. chmod 600 %s 를 실행하세요", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return Secrets{}, fmt.Errorf("토큰 파일을 읽을 수 없습니다: %w", err)
		}
		s.GitHubToken = secret.New(strings.TrimSpace(string(b)))
	}
	for name, v := range map[string]secret.Value{"GHCM_SLACK_WEBHOOK_URL": s.SlackURL, "GHCM_DISCORD_WEBHOOK_URL": s.DiscordURL, "GHCM_WEBHOOK_URL": s.WebhookURL} {
		if !v.Empty() && !secureURL(v.Reveal()) {
			return Secrets{}, fmt.Errorf("%s은 https 주소여야 합니다", name)
		}
	}
	return s, nil
}

// secureURL은 https이거나, 로컬 테스트용 루프백 http인지 확인한다.
func secureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && IsLoopback(net.JoinHostPort(u.Hostname(), "0"))
}

// IsLoopback은 listen 주소가 이 컴퓨터에서만 접근 가능한지 확인한다.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
