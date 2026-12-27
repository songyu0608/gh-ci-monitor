# 로컬 실행 파일 빌드와 확인

[README의 데모](../README.md#데모-실행)를 실행 파일로 써 보려면 Go 1.26 이상을 설치하고 저장소 루트에서 시작하세요. [빌드 스크립트](../scripts/build-local.go)는 매번 새 임시 폴더에 실행 파일 6개와 `SHA256SUMS` 하나를 만듭니다. 파일을 실행하거나 게시하지 않습니다.

## 1. 내 컴퓨터에 맞는 파일 찾기

`go env GOHOSTOS GOHOSTARCH`로 Go 도구가 실행되는 운영체제와 CPU를 확인합니다. 예를 들어 Apple Silicon용 Go에서 `darwin`과 `arm64`가 나오면 `gh-ci-monitor-darwin-arm64`를 고릅니다.

| 운영체제 (`GOOS`) | Intel·AMD 64비트 (`amd64`) | ARM 64비트 (`arm64`) |
| --- | --- | --- |
| Linux (`linux`) | `gh-ci-monitor-linux-amd64` | `gh-ci-monitor-linux-arm64` |
| macOS (`darwin`) | `gh-ci-monitor-darwin-amd64` | `gh-ci-monitor-darwin-arm64` |
| Windows (`windows`) | `gh-ci-monitor-windows-amd64.exe` | `gh-ci-monitor-windows-arm64.exe` |

## 2. 빌드하고 체크섬 대조하기

스크립트는 각 조합에 대해 `CGO_ENABLED=0`으로 `./cmd/gh-ci-monitor`를 빌드하고, 파일 안의 `GOOS`, `GOARCH`, `CGO_ENABLED`를 검사합니다. 크로스 컴파일이 성공해도 대상 환경에서의 실행 여부는 별도로 확인해야 합니다.

처음에는 Go 표준 라이브러리까지 대상별로 빌드하므로 시간이 걸립니다. 아래 명령을 실행하면 작업 중인 파일명이 차례로 보이고, 성공하면 결과 폴더로 이동해 경로를 표시합니다.

### Linux와 macOS

```sh
out=$(go run ./scripts/build-local.go) && cd "$out" && pwd
```

출력 폴더로 이동한 뒤 운영체제에 맞는 명령을 **하나만** 실행합니다. 파일명 옆에 모두 `OK`가 나오는지 확인합니다.

```sh
sha256sum -c SHA256SUMS       # Linux
shasum -a 256 -c SHA256SUMS  # macOS
```

### Windows PowerShell

```powershell
$out = go run ./scripts/build-local.go
if ($LASTEXITCODE -ne 0) { throw "빌드 실패" }
Set-Location -LiteralPath $out -ErrorAction Stop
Get-Location
$lines = Get-Content .\SHA256SUMS -ErrorAction Stop
if ($lines.Count -ne 6) { throw "체크섬 6개가 필요합니다" }
foreach ($line in $lines) {
    $expected, $name = $line -split '  ', 2
    $actual = (Get-FileHash -LiteralPath $name -Algorithm SHA256 -ErrorAction Stop).Hash
    if ($actual -ne $expected) { throw "체크섬 불일치 - $name" }
    "$name OK"
}
```

여섯 개가 모두 일치할 때만 계속하세요. 실패하면 실행을 멈추고 원본 소스에서 다시 빌드하세요. 체크섬은 생성 시점과 파일 내용이 같은지 비교하는 용도입니다. 파일과 체크섬이 함께 바뀌면 이 검사로는 알 수 없습니다.

## 3. 버전과 가상 데모 확인하기

출력 폴더에서 **현재 환경과 일치하는 파일 하나만** 실행합니다. 아래 명령은 Go 도구의 운영체제와 CPU에 맞춰 파일명을 조합합니다.

```sh
# Linux 또는 macOS
bin="./gh-ci-monitor-$(go env GOHOSTOS)-$(go env GOHOSTARCH)"
"$bin" version
"$bin" help
"$bin" demo
```

```powershell
# Windows PowerShell
$bin = ".\gh-ci-monitor-windows-$(go env GOHOSTARCH).exe"
& $bin version
& $bin help
& $bin demo
```

- `version`은 Go가 기록한 모듈 버전을 출력합니다. 커밋 정보가 들어간 버전이나 `(devel)`이 나올 수 있습니다. `+dirty`가 붙으면 빌드할 때 커밋하지 않은 변경이 있었다는 뜻입니다.
- `help`로 명령 목록을 봅니다. `demo -h`로 서버를 열지 않고 데모 옵션만 볼 수도 있습니다.
- `demo`를 실행한 동안 [로컬 대시보드](http://127.0.0.1:8090)에서 가상 조직 `acme-demo`를 확인합니다. 개인 설정이나 토큰을 읽지 않고 외부 알림을 보내지 않습니다. `Ctrl+C`로 종료합니다.

다른 환경용 파일도 `go version -m gh-ci-monitor-darwin-arm64`처럼 실행 없이 살펴볼 수 있습니다. 첫 줄은 Go 버전이고 `mod` 줄이 모듈 버전입니다. Git 정보가 있으면 `vcs.revision`에서 전체 커밋 SHA를, `vcs.modified`에서 변경 여부를 확인하세요.

확인이 끝나면 저장소로 돌아가 위에서 출력한 임시 폴더만 삭제하세요.
