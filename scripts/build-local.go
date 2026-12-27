//go:build ignore

// 저장소 루트에서 go run ./scripts/build-local.go 로 실행한다.
package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	dir, err := os.MkdirTemp("", "gh-ci-monitor-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := buildAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
	fmt.Println(dir)
}

func buildAll(dir string) error {
	var sums strings.Builder
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			name := "gh-ci-monitor-" + goos + "-" + arch
			if goos == "windows" {
				name += ".exe"
			}
			fmt.Fprintln(os.Stderr, name)
			path := filepath.Join(dir, name)
			if err := build(path, goos, arch); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
		}
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0600)
}

func build(path, goos, arch string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-mod=readonly", "-o", path, "./cmd/gh-ci-monitor")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0",
		"GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}

	// 다른 플랫폼의 파일도 실행하지 않고 실제 빌드 대상을 검사한다.
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return err
	}
	settings := make(map[string]string)
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != goos || settings["GOARCH"] != arch || settings["CGO_ENABLED"] != "0" {
		return fmt.Errorf("빌드 대상 불일치 (GOOS=%s GOARCH=%s CGO_ENABLED=%s)",
			settings["GOOS"], settings["GOARCH"], settings["CGO_ENABLED"])
	}
	return nil
}
