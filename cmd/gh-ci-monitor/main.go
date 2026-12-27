// gh-ci-monitor는 여러 GitHub 저장소의 CI/CD 상태를 한곳에서 보여 주는 모니터다.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/config"
	"github.com/songyu0608/gh-ci-monitor/internal/demo"
	"github.com/songyu0608/gh-ci-monitor/internal/github"
	"github.com/songyu0608/gh-ci-monitor/internal/guard"
	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/monitor"
	"github.com/songyu0608/gh-ci-monitor/internal/notify"
	"github.com/songyu0608/gh-ci-monitor/internal/secret"
	"github.com/songyu0608/gh-ci-monitor/internal/server"
	"github.com/songyu0608/gh-ci-monitor/internal/web"
)

const usage = `사용법: gh-ci-monitor <명령> [옵션]

개인용
  init     설정 파일 예시를 만듭니다
  serve    저장소를 주기적으로 조회하고 대시보드를 엽니다
  check    한 번 조회해 결과를 출력합니다 (종료 코드: 0 정상, 1 CI 실패, 2 확인 실패)
  guard    공개할 git 저장소에 토큰이나 Private 저장소 이름이 섞였는지 검사합니다

공개 데모 (설정과 토큰을 읽지 않습니다)
  demo     가상 데이터로 대시보드를 엽니다
  export   가상 데이터로 정적 데모 사이트를 만듭니다

  version  버전을 출력합니다

명령별 옵션은 gh-ci-monitor <명령> -h 로 확인하세요.
`

const (
	minPassword  = 12
	demoInterval = 5 * time.Second
	// 토큰이 없으면 시간당 60회로 제한되고 조건부 요청도 한도를 쓴다.
	// 저장소당 요청을 최대 10회로 보고 주기를 늘린다.
	anonymousPerRepo = 10 * time.Minute
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

type app struct {
	ctx            context.Context
	getenv         func(string) string
	stdout, stderr io.Writer
}

// errUsage는 flag 패키지가 이미 메시지를 출력한 경우다.
var errUsage = errors.New("usage")

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	a := app{ctx, getenv, stdout, stderr}
	cmds := map[string]func([]string) (int, error){
		"init": a.init, "serve": a.serve, "check": a.check, "guard": a.guard, "demo": a.demo, "export": a.export,
		"version": func([]string) (int, error) { fmt.Fprintln(stdout, version()); return 0, nil },
	}
	if len(args) == 0 || cmds[args[0]] == nil {
		fmt.Fprint(stderr, usage)
		if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	code, err := cmds[args[0]](args[1:])
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case err != nil:
		fmt.Fprintln(stderr, "오류:", err)
		return 2
	}
	return code
}

func (a app) parse(name string, args []string, define func(*flag.FlagSet)) error {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(a.stderr)
	define(f)
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if f.NArg() > 0 {
		return fmt.Errorf("알 수 없는 인자: %s", f.Arg(0))
	}
	return nil
}

func configFlag(f *flag.FlagSet, p *string) {
	f.StringVar(p, "config", "", "설정 파일 경로 (기본값: 사용자 설정 디렉터리의 gh-ci-monitor/config.json)")
}

func configPath(p string) (string, error) {
	if p != "" {
		return p, nil
	}
	return config.DefaultPath()
}

func loadConfig(p string) (config.Config, error) {
	p, err := configPath(p)
	if err != nil {
		return config.Config{}, err
	}
	c, err := config.Load(p)
	if errors.Is(err, fs.ErrNotExist) {
		return c, fmt.Errorf("설정 파일이 없습니다: %s\n먼저 gh-ci-monitor init 을 실행하세요", p)
	}
	return c, err
}

func (a app) logger() *slog.Logger { return slog.New(slog.NewTextHandler(a.stderr, nil)) }

func (a app) init(args []string) (int, error) {
	var path string
	if err := a.parse("init", args, func(f *flag.FlagSet) { configFlag(f, &path) }); err != nil {
		return 2, err
	}
	path, err := configPath(path)
	if err != nil {
		return 2, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 2, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return 2, fmt.Errorf("설정 파일이 이미 있습니다: %s", path)
	}
	if err != nil {
		return 2, err
	}
	_, werr := f.WriteString(config.Example)
	if err := errors.Join(werr, f.Close()); err != nil {
		return 2, err
	}
	fmt.Fprintf(a.stdout, "설정 파일을 만들었습니다: %s\nrepositories를 모니터링할 저장소로 바꾸세요. 토큰은 GHCM_GITHUB_TOKEN 환경변수로 전달합니다.\n", path)
	return 0, nil
}

// personal은 개인용 모드의 모니터를 만든다. 실제 데이터와 비밀정보는 이 경로로만 들어온다.
func (a app) personal(c config.Config, s config.Secrets, statePath string, channels []notify.Notifier) (*monitor.Monitor, error) {
	if s.GitHubToken.Empty() {
		if low := time.Duration(len(c.Repos)) * anonymousPerRepo; c.PollInterval < low {
			c.PollInterval = low
		}
		a.logger().Warn("GHCM_GITHUB_TOKEN이 없어 Public 저장소만 조회합니다", "조회 주기", c.PollInterval)
	}
	src := github.New(c.APIBaseURL, s.GitHubToken)
	src.DeployRules = c.DeployRules
	return monitor.New(monitor.Options{
		Refs: c.Repos, Source: src, Interval: c.PollInterval, Window: c.History,
		Notifiers: channels, NotifyRecovery: c.NotifyRecovery, NotifyDeployFailure: c.NotifyDeployFailure, PrivateDetails: c.PrivateDetails,
		StatePath: statePath, Now: func() time.Time { return time.Now().UTC() }, Logger: a.logger(),
	})
}

func (a app) serve(args []string) (int, error) {
	var path string
	if err := a.parse("serve", args, func(f *flag.FlagSet) { configFlag(f, &path) }); err != nil {
		return 2, err
	}
	c, err := loadConfig(path)
	if err != nil {
		return 2, err
	}
	s, err := config.LoadSecrets(a.getenv)
	if err != nil {
		return 2, err
	}
	loopback := config.IsLoopback(c.Listen)
	if !loopback && len(s.UIPassword.Reveal()) < minPassword {
		return 2, fmt.Errorf("%s은 다른 컴퓨터에서도 접근할 수 있는 주소입니다. GHCM_UI_PASSWORD에 %d자 이상의 비밀번호를 지정하세요", c.Listen, minPassword)
	}
	if w := exposureWarning(c.Listen); w != "" {
		a.logger().Warn(w)
	}
	channels := []notify.Notifier{}
	for _, ch := range []struct {
		url  secret.Value
		make func(secret.Value) notify.Notifier
	}{{s.SlackURL, notify.NewSlack}, {s.DiscordURL, notify.NewDiscord}, {s.WebhookURL, notify.NewWebhook}} {
		if !ch.url.Empty() {
			channels = append(channels, ch.make(ch.url))
		}
	}
	state, err := c.StatePath()
	if err != nil {
		return 2, err
	}
	m, err := a.personal(c, s, state, channels)
	if err != nil {
		return 2, err
	}
	return a.listen(c.Listen, m, server.Options{LoopbackOnly: loopback, Password: s.UIPassword})
}

func exposureWarning(addr string) string {
	if config.IsLoopback(addr) {
		return ""
	}
	return addr + "은 다른 컴퓨터에서 접근할 수 있고 HTTP라 비밀번호와 내용이 암호화되지 않습니다. HTTPS 프록시나 VPN 뒤에서만 사용하세요"
}

// listen은 조회와 웹 서버를 함께 실행하고, 종료 신호를 받으면 둘 다 정리한다.
func (a app) listen(addr string, m *monitor.Monitor, opt server.Options) (int, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return 2, err
	}
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	polling := make(chan struct{})
	go func() { m.Run(ctx); close(polling) }()

	srv := &http.Server{Handler: server.New(m, opt), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	fmt.Fprintf(a.stdout, "대시보드: http://%s\n", ln.Addr())
	select {
	case err = <-failed:
	case <-ctx.Done():
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		err = srv.Shutdown(stop)
	}
	cancel()
	<-polling
	if err != nil {
		return 2, err
	}
	return 0, nil
}

func (a app) check(args []string) (int, error) {
	var path string
	var asJSON bool
	if err := a.parse("check", args, func(f *flag.FlagSet) {
		configFlag(f, &path)
		f.BoolVar(&asJSON, "json", false, "전체 상태를 JSON으로 출력합니다")
	}); err != nil {
		return 2, err
	}
	c, err := loadConfig(path)
	if err != nil {
		return 2, err
	}
	s, err := config.LoadSecrets(a.getenv)
	if err != nil {
		return 2, err
	}
	m, err := a.personal(c, s, "", nil)
	if err != nil {
		return 2, err
	}
	m.Poll(a.ctx)
	if err := a.ctx.Err(); err != nil {
		return 2, err
	}
	snap := m.Snapshot()
	if asJSON {
		enc := json.NewEncoder(a.stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(snap)
	} else {
		printSummary(a.stdout, snap)
	}
	return exitCode(snap), err
}

// exitCode는 확인하지 못한 저장소가 하나라도 있으면 2다. 모르는 상태를 성공으로 보고하지 않는다.
func exitCode(snap model.Snapshot) int {
	code := 0
	for _, r := range snap.Repos {
		switch r.Health {
		case model.HealthError, model.HealthUnconfirmed:
			code = 2
		case model.HealthFailing:
			code = max(code, 1)
		}
	}
	return code
}

func printSummary(w io.Writer, snap model.Snapshot) {
	label := map[model.Health]string{model.HealthPassing: "정상", model.HealthFailing: "실패", model.HealthUnknown: "기록 없음", model.HealthUnconfirmed: "미확인", model.HealthError: "조회 실패"}
	for _, r := range snap.Repos {
		verdict := label[r.Health]
		if r.Health == model.HealthUnknown && len(r.Runs) > 0 {
			verdict = "판정 불가" // 취소 등으로 성공이나 실패가 정해진 실행이 없다
		}
		fmt.Fprintf(w, "[%s] %s/%s", verdict, r.Owner, r.Name)
		if r.Branch != "" {
			fmt.Fprintf(w, " (%s)", r.Branch)
		}
		if r.SuccessRate != nil {
			fmt.Fprintf(w, "  성공률 %.0f%% (%d/%d)", *r.SuccessRate*100, r.Succeeded, r.Conclusive)
		}
		if r.MedianDurationSec != nil {
			fmt.Fprintf(w, "  실행시간 %s", time.Duration(*r.MedianDurationSec)*time.Second)
		}
		if r.Running {
			fmt.Fprint(w, "  실행 중")
		}
		fmt.Fprintln(w)
		if !r.Error.IsZero() {
			fmt.Fprintf(w, "    %s\n", r.Error)
		}
		for _, wf := range r.Workflows {
			if wf.Health == model.HealthUnconfirmed {
				name := wf.Name
				if name == "" {
					name = "일부 워크플로(목록 조회 실패)"
				}
				fmt.Fprintf(w, "    %s: 최신 결과를 확인하지 못함\n", name)
			}
			if wf.Health != model.HealthFailing {
				continue
			}
			fmt.Fprintf(w, "    %s #%d 실패 %s\n", wf.Name, wf.Latest.Number, wf.Latest.URL)
			for _, j := range wf.Latest.FailedJobs {
				names := []string{j.Name}
				for _, s := range j.FailedSteps {
					names = append(names, s.Name)
				}
				fmt.Fprintf(w, "      %s\n", strings.Join(names, " > "))
			}
		}
		for _, d := range r.Deployments {
			fmt.Fprintf(w, "    배포 %s: %s", d.Environment, d.State)
			if d.SHA != "" {
				fmt.Fprintf(w, " (%s %.7s)", d.Ref, d.SHA)
			}
			if !d.Detail.IsZero() {
				fmt.Fprintf(w, " %s", d.Detail)
			}
			fmt.Fprintln(w)
		}
		if !r.DeploymentsError.IsZero() {
			fmt.Fprintf(w, "    배포: %s\n", r.DeploymentsError)
		}
	}
}

func (a app) guard(args []string) (int, error) {
	var path, dir string
	var patternsOnly bool
	if err := a.parse("guard", args, func(f *flag.FlagSet) {
		configFlag(f, &path)
		f.StringVar(&dir, "dir", ".", "검사할 git 저장소")
		f.BoolVar(&patternsOnly, "patterns-only", false, "설정 파일 없이 토큰 패턴만 검사합니다 (CI용)")
	}); err != nil {
		return 2, err
	}
	names := []string{}
	if !patternsOnly {
		c, err := loadConfig(path)
		if err != nil {
			return 2, err
		}
		state, err := c.StatePath()
		if err != nil {
			return 2, err
		}
		confirmed, err := monitor.ConfirmedPublic(state)
		if err != nil {
			return 2, err
		}
		var unverified int
		names, unverified = c.ProtectedNames(confirmed)
		if unverified > 0 {
			fmt.Fprintf(a.stdout, "public으로 지정한 저장소 %d개는 마지막 조회에서 공개로 확인되지 않아 이름을 계속 검사합니다. serve로 다시 조회하면 갱신됩니다\n", unverified)
		}
	}
	found, err := guard.Scan(dir, names)
	if err != nil {
		return 2, err
	}
	for _, f := range found {
		fmt.Fprintf(a.stdout, "%s:%d: %s\n", f.File, f.Line, f.Rule)
	}
	if len(found) > 0 {
		fmt.Fprintf(a.stdout, "공개하면 안 되는 값을 %d건 찾았습니다\n", len(found))
		return 1, nil
	}
	fmt.Fprintf(a.stdout, "문제 없음 (토큰 패턴, 저장소 이름 %d개 검사)\n", len(names))
	return 0, nil
}

// demoMonitor는 가상 데이터만 쓰는 모니터를 만든다. 설정, 환경변수, 상태 파일, 외부 알림을 사용하지 않는다.
func (a app) demoMonitor() (*monitor.Monitor, *demo.Source, error) {
	src := demo.New(time.Now())
	m, err := monitor.New(monitor.Options{
		Refs: demo.Refs(), Source: src, Interval: demoInterval, Window: 50, Demo: true,
		Now: src.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return nil, nil, err
	}
	src.Warmup(a.ctx, m.Poll)
	return m, src, nil
}

func (a app) demo(args []string) (int, error) {
	var addr string
	if err := a.parse("demo", args, func(f *flag.FlagSet) { f.StringVar(&addr, "listen", "127.0.0.1:8090", "대시보드 주소") }); err != nil {
		return 2, err
	}
	m, src, err := a.demoMonitor()
	if err != nil {
		return 2, err
	}
	src.Freeze(time.Time{})
	return a.listen(addr, m, server.Options{})
}

func (a app) export(args []string) (int, error) {
	var out string
	if err := a.parse("export", args, func(f *flag.FlagSet) { f.StringVar(&out, "out", "site", "만들 디렉터리") }); err != nil {
		return 2, err
	}
	m, _, err := a.demoMonitor()
	if err != nil {
		return 2, err
	}
	snap := m.Snapshot()
	snap.Static = true
	b, err := json.Marshal(snap)
	if err != nil {
		return 2, err
	}
	if err := os.MkdirAll(filepath.Join(out, "api"), 0o755); err != nil {
		return 2, err
	}
	err = fs.WalkDir(web.Files(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(web.Files(), p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, filepath.FromSlash(p)), content, 0o644)
	})
	if err != nil {
		return 2, err
	}
	if err := os.WriteFile(filepath.Join(out, "api", "snapshot.json"), b, 0o644); err != nil {
		return 2, err
	}
	fmt.Fprintf(a.stdout, "정적 데모를 만들었습니다: %s\n", out)
	return 0, nil
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
