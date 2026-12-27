package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Skipf("git을 실행할 수 없음: %v %s", err, out)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestScanFindsSecretsAndPrivateNames(t *testing.T) {
	tok := "ghp" + "_" + strings.Repeat("a1B2", 10)
	dir := gitRepo(t, map[string]string{
		"clean.go":     "package x\n",
		"docs/a.md":    "첫 줄\ntoken=" + tok + "\n",
		"b.json":       `{"repo":"Octo/Secret-App"}`,
		"similar.md":   "octo/secret-app-demo foo-octo/secret-app",
		".gitignore":   "ignored.json\n",
		"ignored.json": tok,
		"한글 이름.md":     "octo/secret-app",
	})
	got, err := Scan(dir, []string{"octo/secret-app"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"docs/a.md": 2, "b.json": 1, "한글 이름.md": 1}
	if len(got) != len(want) {
		t.Fatalf("findings=%+v", got)
	}
	for _, f := range got {
		if want[f.File] != f.Line {
			t.Errorf("finding=%+v", f)
		}
		if strings.Contains(f.Rule, tok) || strings.Contains(strings.ToLower(f.Rule), "octo") {
			t.Errorf("결과에 민감한 값이 노출됨: %+v", f)
		}
	}
}

func TestScanReadsStagedVersion(t *testing.T) {
	tok := "ghp" + "_" + strings.Repeat("a1B2", 10)
	dir := gitRepo(t, map[string]string{"a.txt": tok})
	if out, err := exec.Command("git", "-C", dir, "add", "a.txt").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// 스테이징한 뒤 작업 파일에서만 지운 경우에도 커밋에는 남는다.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("clean"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Scan(dir, nil)
	if err != nil || len(got) != 1 {
		t.Errorf("findings=%+v err=%v", got, err)
	}
}

func TestScanOutsideGitIsError(t *testing.T) {
	if _, err := Scan(t.TempDir(), nil); err == nil {
		t.Error("검사하지 못했는데 통과로 처리하면 안 된다")
	}
}

// 이 저장소 자체가 항상 깨끗한지 확인한다. go test만 돌려도 토큰 커밋을 막을 수 있다.
func TestThisRepositoryIsClean(t *testing.T) {
	if _, err := os.Stat("../../.git"); err != nil {
		t.Skip("git 저장소가 아님")
	}
	got, err := Scan("../..", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got {
		t.Errorf("%s:%d %s", f.File, f.Line, f.Rule)
	}
}
