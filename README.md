# gh-ci-monitor

여러 GitHub 저장소의 GitHub Actions와 배포 상태를 한 화면에서 보는 모니터입니다. Go 바이너리 하나로 실행되며 외부 서비스, 데이터베이스, 외부 Go 모듈이 필요 없습니다.

*A self-hosted, read-only dashboard for GitHub Actions and deployment status across repositories. Single Go binary, no dependencies.*

![가상 데이터로 실행한 대시보드](docs/dashboard.png)

화면의 저장소, 사람, 커밋은 모두 가상입니다.

## 기능

- 저장소와 워크플로별 최근 CI 결과, 실패한 Job과 단계
- 최근 실행의 성공률과 실행시간
- 환경별 최신 배포 상태
- 실패와 복구 알림: Slack, Discord, 일반 Webhook, 브라우저
- 터미널용 `check` 명령
- 공개 전에 토큰과 Private 저장소 이름을 찾는 `guard` 명령

## 데모 실행

Go 1.26 이상이 필요합니다. 토큰과 설정은 필요 없습니다.

```sh
git clone https://github.com/songyu0608/gh-ci-monitor
cd gh-ci-monitor
go run ./cmd/gh-ci-monitor demo
```

http://127.0.0.1:8080 을 엽니다. 1분 안에 `notification-worker`가 실패하고 몇 분 뒤 복구되어 알림 흐름을 볼 수 있습니다.

정적 데모 사이트는 다음 명령으로 만듭니다. 결과물은 GitHub Pages 같은 정적 호스팅에 그대로 올릴 수 있습니다.

```sh
go run ./cmd/gh-ci-monitor export -out site
```

## 내 저장소 모니터링

### 1. 설치와 설정

```sh
go build -o gh-ci-monitor ./cmd/gh-ci-monitor
./gh-ci-monitor init
```

`init`은 이 저장소 밖의 사용자 설정 디렉터리에 설정 파일을 만들고 경로를 출력합니다. `repositories`를 실제 저장소로 바꾸세요.

```json
{
  "listen": "127.0.0.1:8080",
  "poll_interval": "60s",
  "history": 50,
  "repositories": [
    { "name": "OWNER/REPOSITORY" },
    { "name": "OWNER/ANOTHER-REPOSITORY", "branch": "release" }
  ],
  "notify": { "recovery": true, "deploy_failure": true }
}
```

| 항목 | 기본값 | 설명 |
| --- | --- | --- |
| `listen` | `127.0.0.1:8080` | 대시보드 주소 |
| `poll_interval` | `60s` | 조회 주기. 30초 이상 |
| `history` | `50` | 성공률과 실행시간을 계산할 완료 실행 수. 1~100 |
| `repositories[].branch` | 기본 브랜치 | 모니터링할 브랜치. 여러 브랜치를 보려면 같은 저장소를 브랜치별로 등록 |
| `notify.recovery` | `true` | 복구 알림 전송 |
| `notify.deploy_failure` | `true` | 배포 실패 알림 전송 |
| `api_base_url` | `https://api.github.com` | GitHub Enterprise Server는 `https://HOST/api/v3` |
| `state_dir` | 사용자 캐시 디렉터리 | 상태 파일 위치 |

### 2. 토큰

[Fine-grained personal access token](https://github.com/settings/personal-access-tokens/new)을 만들고, 모니터링할 저장소만 선택해 다음 권한을 줍니다. 쓰기 권한은 필요 없습니다.

- Actions: Read-only
- Deployments: Read-only
- Metadata: Read-only (자동 포함)

토큰은 환경변수 또는 본인만 읽을 수 있는 파일(`chmod 600`)로 전달합니다. 설정 파일에 넣으면 실행을 거부합니다.

| 환경변수 | 용도 |
| --- | --- |
| `GHCM_GITHUB_TOKEN` | GitHub 토큰 |
| `GHCM_GITHUB_TOKEN_FILE` | 토큰을 담은 파일 경로 |
| `GHCM_SLACK_WEBHOOK_URL` | Slack Incoming Webhook |
| `GHCM_DISCORD_WEBHOOK_URL` | Discord Webhook |
| `GHCM_WEBHOOK_URL` | 이벤트를 JSON으로 받을 주소 |
| `GHCM_UI_PASSWORD` | 대시보드 비밀번호. 다른 컴퓨터에서 접근하게 할 때 필수 (12자 이상) |

`GITHUB_TOKEN`과 `GH_TOKEN`은 읽지 않습니다. 다른 용도의 권한이 넓은 토큰을 모르고 쓰는 일을 막기 위해서입니다. 토큰이 없으면 Public 저장소만 조회하며, API 한도(시간당 60회)에 맞춰 조회 주기를 저장소당 10분으로 늘립니다.

### 3. 실행

```sh
./gh-ci-monitor serve
```

터미널에서 한 번만 확인하려면 `check`를 씁니다. 종료 코드는 0(정상), 1(CI 실패), 2(조회 실패)이며, `-json`을 붙이면 전체 상태를 출력합니다.

```sh
./gh-ci-monitor check
```

다른 컴퓨터에서 접근하려면 `listen`을 바꾸고 `GHCM_UI_PASSWORD`를 지정합니다. 이 프로그램은 HTTPS를 제공하지 않으므로 HTTPS 리버스 프록시나 VPN 뒤에 두세요.

## 공개 코드와 개인 정보의 분리

| | 공개 데모 (`demo`, `export`) | 개인용 (`serve`, `check`) |
| --- | --- | --- |
| 데이터 | 코드에 있는 가상 데이터 | GitHub API |
| 설정, 환경변수, 상태 파일 | 읽지 않음 | 저장소 밖에 보관 |
| 외부 요청과 알림 | 없음 | GitHub API(GET)와 지정한 Webhook |

- 데모 패키지는 설정, 토큰, 네트워크 패키지를 가져올 수 없으며 테스트가 이를 검사합니다.
- 실제 데이터를 정적 사이트로 내보내는 기능은 없습니다.
- 토큰과 Webhook URL은 로그, 오류 메시지, API 응답에 나오지 않습니다.
- 상태 파일에는 Private 저장소 이름과 커밋 제목이 평문으로 들어갑니다. 권한은 `0600`입니다.
- Slack 등으로 보내는 알림에도 저장소 이름과 커밋 제목이 포함됩니다. 채널 공개 범위를 확인하세요.

커밋하기 전에 다음 명령으로 토큰, Webhook URL, 설정에 등록한 Private 저장소 이름이 섞였는지 검사할 수 있습니다. CI는 저장소 이름을 모르므로 토큰 패턴만 검사합니다.

```sh
./gh-ci-monitor guard
```

`guard`는 현재 파일과 스테이징된 내용만 봅니다. 과거 커밋은 검사하지 않으며, 저장소 이름은 `소유자/저장소` 형태만 찾습니다.

## 판정 기준

- **상태**: 워크플로마다 취소나 건너뜀을 제외한 최신 완료 실행으로 판정합니다. 하나라도 실패면 저장소를 실패로 봅니다.
- **대상 실행**: 지정한 브랜치의 실행만 셉니다. PR 실행, 포크에서 온 실행, 비활성화하거나 삭제한 워크플로는 제외합니다.
- **성공률**: 성공 ÷ (성공 + 실패). 시간 초과와 시작 실패는 실패로 셉니다.
- **실행시간**: 성공한 실행의 중앙값입니다. 저장소 단위로는 가장 오래 걸리는 워크플로의 값을 보여 줍니다.
- **배포**: 환경별 최신 배포 1건입니다. PR 미리보기처럼 임시로 표시된 환경은 제외하고 최대 8개까지 보여 줍니다.
- **알림**: 처음 등록한 저장소의 기존 실패는 알리지 않습니다. 이후 실패한 실행마다 한 번씩 알리고, 끝난 지 24시간이 넘은 실패는 알리지 않습니다. 전송에 실패하면 다음 조회 때 다시 보냅니다.

## 한계

- 폴링 방식이라 알림이 조회 주기만큼 늦을 수 있습니다.
- 저장소와 브랜치당 최근 실행 100개까지만 조회합니다.
- 실행 목록 API에 완료 시각이 없어 마지막 갱신 시각으로 실행시간을 계산합니다. 드물게 실제보다 길 수 있습니다.
- 전송 직후 프로그램이 강제 종료되면 같은 알림이 한 번 더 갈 수 있습니다.

## 개발

```sh
go vet ./...
go test -race ./...
```

구조와 설계 이유는 [docs/DESIGN.md](docs/DESIGN.md)에 있습니다.
