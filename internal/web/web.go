// Package web은 대시보드 정적 파일을 바이너리에 내장한다.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

// Files는 index.html이 최상위에 오는 파일 시스템이다.
func Files() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // 내장 경로가 틀린 경우뿐이므로 빌드 오류와 같다
	}
	return sub
}
