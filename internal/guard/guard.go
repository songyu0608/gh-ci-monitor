// Package guard는 공개 저장소에 올라갈 파일에 비밀정보나 Private 저장소 이름이 섞였는지 검사한다.
package guard

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/songyu0608/gh-ci-monitor/internal/secret"
)

// Finding은 발견 위치다. 발견한 값 자체는 담지 않는다.
type Finding struct {
	File string
	Line int
	Rule string
}

// Scan은 git이 추적하거나 추적할 수 있는(무시되지 않은) 파일을 검사한다.
// 커밋되는 내용은 작업 파일과 다를 수 있으므로 스테이징된 내용도 함께 본다. 과거 커밋은 검사하지 않는다.
func Scan(dir string, privateNames []string) ([]Finding, error) {
	root, err := git(dir, "rev-parse", "--show-toplevel") // 하위 폴더에서 실행해도 전체를 검사한다
	if err != nil {
		return nil, err
	}
	dir = strings.TrimRight(string(root), "\r\n")

	names := make([]*regexp.Regexp, len(privateNames))
	for i, n := range privateNames {
		names[i] = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(n) + `($|[^A-Za-z0-9_-])`)
	}
	tracked, err := list(dir, "--cached")
	if err != nil {
		return nil, err
	}
	untracked, err := list(dir, "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}

	var out []Finding
	add := func(file string, content []byte) {
		for i, line := range strings.Split(string(content), "\n") {
			rule := secret.Find(line)
			if rule == "" && slices.ContainsFunc(names, func(re *regexp.Regexp) bool { return re.MatchString(line) }) {
				rule = "Private 저장소 이름"
			}
			if f := (Finding{file, i + 1, rule}); rule != "" && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	for _, file := range slices.Concat(tracked, untracked) {
		b, err := os.ReadFile(filepath.Join(dir, file))
		switch {
		case err == nil:
			add(file, b)
		case errors.Is(err, fs.ErrNotExist): // 삭제했지만 아직 스테이징하지 않은 파일
		default:
			if info, serr := os.Stat(filepath.Join(dir, file)); serr != nil || !info.IsDir() { // 서브모듈은 디렉터리다
				return nil, err
			}
		}
	}
	changed, err := git(dir, "diff", "--name-only", "--relative", "-z") // 작업 파일과 스테이징 내용이 다른 파일
	if err != nil {
		return nil, err
	}
	for _, file := range split(changed) {
		b, err := git(dir, "show", ":./"+file)
		if err != nil {
			return nil, err
		}
		add(file, b)
	}
	return out, nil
}

func list(dir string, args ...string) ([]string, error) {
	b, err := git(dir, append([]string{"ls-files", "-z"}, args...)...)
	return split(b), err
}

func split(b []byte) []string {
	return strings.FieldsFunc(string(b), func(r rune) bool { return r == 0 })
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s 실패: %s", args[0], strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
