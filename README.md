# gh-ci-monitor

여러 GitHub 저장소의 GitHub Actions와 배포 상태를 한 화면에서 보는 모니터입니다. Go 바이너리 하나로 실행되며 외부 서비스, 데이터베이스, 외부 Go 모듈이 필요 없습니다.

*A self-hosted, read-only dashboard for GitHub Actions and deployment status across repositories. Single Go binary, no dependencies.*

![가상 데이터로 실행한 대시보드](docs/dashboard.png)

화면의 저장소, 사람, 커밋은 모두 가상입니다.

## 기능

- 저장소와 워크플로별 최근 CI 결과, 실패한 Job과 단계
- 최근 실행의 성공률과 실행시간
- 환경별 최신 배포 상태. GitHub 배포 기록 또는 지정한 Actions 단계로 확인
- 실패와 복구 알림: Slack, Discord, 일반 Webhook, 브라우저
- 한국어, 日本語, English 화면과 다크, 라이트 모드
- 터미널용 `check` 명령
- 공개 전에 토큰과 Private 저장소 이름을 찾는 `guard` 명령

## 데모 실행

Go 1.26 이상이 필요합니다. 토큰과 설정은 필요 없습니다.

```sh
git clone https://github.com/songyu0608/gh-ci-monitor
cd gh-ci-monitor
go run ./cmd/gh-ci-monitor demo
```

[로컬 대시보드](http://127.0.0.1:8090/)를 엽니다. 1분 안에 `notification-worker`가 실패하고 몇 분 뒤 복구되어 알림 흐름을 볼 수 있습니다. [데모 실습](docs/DEMO.md)에서는 `storefront-web`에 실패와 실행 중이 함께 표시되는 이유를 확인합니다.

개인용 `serve`의 기본 포트는 8080입니다. 같은 주소를 재사용해도 새 서버는 이전 탭의 조회 요청을 거부합니다. 서버를 다시 시작하면 주소와 실행 모드를 확인한 뒤 대시보드를 다시 여세요.

### 정적 데모 내보내기

`export`는 내보낼 파일과 이름이 같은 파일을 덮어쓰고, 그 밖의 파일은 그대로 둡니다. 이전 파일이 섞이지 않도록 매번 **새 빈 폴더**를 사용하세요. Linux와 macOS에서는 저장소 루트에서 다음 명령을 실행합니다.

```sh
site=$(mktemp -d) &&
go run ./cmd/gh-ci-monitor export -out "$site" &&
find "$site" -type f
```

공유하기 전에 `index.html`, `app.js`, `i18n.js`, `prefs.js`, `style.css`, `icon.svg`, `api/snapshot.json`만 있는지 확인하세요. 정적 데모는 만든 시점의 가상 데이터를 보여 줍니다. Go 없이 만들려면 [Docker 실습](docs/DOCKER.md)을 참고하세요.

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
| `repositories[].public` | `false` | 공개해도 되는 저장소. 마지막 조회에서도 Public으로 확인되면 `guard`의 이름 검사에서 제외 |
| `repositories[].deploy` | 없음 | 배포로 볼 Actions 단계. [아래](#actions에서-직접-배포하는-경우) 참고 |
| `notify.recovery` | `true` | CI 복구 알림을 외부 채널로 전송 |
| `notify.deploy_failure` | `true` | 배포 실패 알림을 외부 채널로 전송 |
| `notify.private_details` | `false` | Private 저장소 알림에 이름, 제목, 링크를 포함 |
| `api_base_url` | `https://api.github.com` | GitHub Enterprise Server는 `https://HOST/api/v3` |
| `state_dir` | 사용자 캐시 디렉터리 | 상태 파일 위치 |

외부 알림을 끄려면 해당 항목에 따옴표 없이 `false`를 쓰고 `serve`를 다시 시작하세요. 예를 들어 `"notify": { "recovery": false }`로 설정하면 CI 복구 알림은 전송에 실패해 대기 중이던 건까지 취소됩니다. CI 실패와 배포 실패 알림은 계속 보냅니다. 대시보드의 알림 기록과 브라우저 알림은 이 설정에 영향을 받지 않습니다.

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

### Actions에서 직접 배포하는 경우

GitHub 배포 기록은 Job에 `environment`를 지정하거나 Deployments API를 호출할 때만 생깁니다. 기록 없이 Actions 단계에서 Cloudflare Workers 같은 곳에 직접 배포한다면 그 단계를 지정하세요.

```json
{
  "name": "OWNER/REPOSITORY",
  "deploy": [
    { "name": "production", "workflow": "deploy.yml", "job": "deploy", "step": "Publish" }
  ]
}
```

| 항목 | 설명 |
| --- | --- |
| `name` | 화면에 표시할 환경 이름 |
| `workflow` | 워크플로 이름 또는 파일 이름 |
| `job` | Actions 화면에 보이는 Job 이름. 생략하면 워크플로 전체 결과를 사용. 매트릭스 Job은 하나라도 실패하면 실패 |
| `step` | 단계 이름. 생략하면 Job 전체 결과를 사용 |
| `any_ref` | `true`이면 태그와 다른 브랜치의 실행도 확인. 태그로 배포할 때 사용 |

최신 실행에서 그 단계의 결과를 성공, 실패, 건너뜀, 취소, 진행 중으로 표시합니다. 워크플로, Job, 단계를 찾지 못하면 성공으로 추정하지 않고 이유와 함께 "미확인"으로 표시합니다. 단계의 성공은 배포 명령이 성공했다는 뜻이며, 서비스가 정상 응답하는지는 확인하지 않습니다.

### 3. 실행

```sh
./gh-ci-monitor serve
```

터미널에서 한 번만 확인하려면 `check`를 씁니다. 종료 코드는 0(정상), 1(CI 실패), 2(조회 실패 또는 미확인)이며, `-json`을 붙이면 전체 상태를 출력합니다.

```sh
./gh-ci-monitor check
```

다른 컴퓨터에서 접근하려면 `listen`을 바꾸고 `GHCM_UI_PASSWORD`를 지정합니다. 이 프로그램은 HTTPS를 제공하지 않으므로 HTTPS 리버스 프록시나 VPN 뒤에 두세요.

### 화면 언어와 테마

화면 위쪽에서 언어와 테마를 바꿉니다. 처음에는 브라우저 언어와 운영체제 테마를 따르고, 직접 고른 값은 브라우저에 저장되어 다시 접속해도 유지됩니다. 주소나 포트가 바뀌면 다른 사이트로 취급되어 다시 골라야 합니다.

저장소 이름, 커밋 제목, Job과 단계 이름은 GitHub의 원문을 그대로 보여 줍니다. Slack 등 외부 알림, `check` 출력, 로그는 한국어입니다.

## 공개 코드와 개인 정보의 분리

| | 공개 데모 (`demo`, `export`) | 개인용 (`serve`, `check`) |
| --- | --- | --- |
| 데이터 | 코드에 있는 가상 데이터 | GitHub API |
| 설정, 환경변수, 상태 파일 | 읽지 않음 | 저장소 밖에 보관 |
| 외부 요청과 알림 | 없음 | GitHub API(GET)와 지정한 Webhook |

- 데모 패키지는 설정, 토큰, 네트워크 패키지를 가져올 수 없으며 테스트가 이를 검사합니다.
- 실제 데이터를 정적 사이트로 내보내는 기능은 없습니다.
- 토큰과 Webhook URL은 로그, 오류 메시지, API 응답에 나오지 않습니다.
- 상태 파일에는 Private 저장소 이름과 커밋 제목이 평문으로 들어갑니다. 권한은 `0600`입니다. 이전 버전으로 돌아갈 계획이라면 업데이트 전에 상태 파일을 안전한 곳에 백업하세요. `serve`가 v6로 저장한 파일은 이전 버전에서 열 수 없습니다.
- 외부 알림은 기본적으로 이벤트 감지 시점과 전송 시점 모두에서 저장소 ID와 정규 이름이 일치하고, 이전 이름으로 등록한 브랜치까지 모두 공개로 확인돼야 상세 내용을 보냅니다. 재시작 후 재전송할 때도 같습니다. 404 등으로 어느 저장소인지 식별할 수 없는 항목이 있으면 해당 조회 주기에는 모든 저장소의 알림에 종류와 시각만 보냅니다.
- 비공개이거나 공개 여부를 확인하지 못한 저장소의 이름, 제목, 실패 단계, 링크까지 보내려면 채널의 공개 범위를 확인하고 `notify.private_details`를 켜세요. 감지 때와 전송 때 모두 켜져 있어야 합니다. v1~v4에서 이관한 대기 알림은 상세 없이 전송합니다. v5의 대기 알림은 감지 당시와 현재 모두 이 설정을 켠 경우에만 상세를 보냅니다.

### 공개 전 점검

1. `guard`로 작업 파일과 스테이징된 내용에서 GitHub 토큰, Slack과 Discord의 Webhook URL, 개인 키, 등록한 저장소 이름을 찾습니다.

   ```sh
   ./gh-ci-monitor guard
   ```

   등록한 저장소는 모두 비공개로 간주합니다. 이름이 나와도 되는 저장소에만 설정에서 `"public": true`를 지정하세요. 지정했더라도 `serve`의 마지막 조회에서 Public으로 확인되지 않았다면(조회한 적 없음, 조회 실패, API 한도 초과 포함) 계속 검사하며, `guard`가 그 개수를 알려 줍니다. `serve`를 끈 뒤에 바뀐 공개 여부는 알 수 없으므로 검사 직전에 `serve`로 다시 조회하는 것이 안전합니다.

2. `guard`가 보지 않는 것을 직접 확인합니다.

   - 과거 커밋: `git log -p origin/main..HEAD`로 올릴 커밋 전체를 확인합니다. 나중에 지운 값도 기록에 남습니다.
   - 이미지: 스크린샷은 `demo` 화면으로만 만듭니다.
   - 일반 Webhook URL, 다른 서비스의 토큰, `소유자/저장소` 형태가 아닌 저장소 이름, 사내 도메인
   - 의도하지 않은 파일: `git diff --stat origin/main...HEAD`로 추가된 파일 목록을 확인합니다.

3. 실제 토큰이 한 번이라도 커밋되었다면 파일을 지우는 것으로는 부족합니다. 토큰을 폐기하고 다시 발급하세요.

CI는 등록한 저장소 이름을 모르므로 1번의 토큰 패턴만 검사합니다.

## 판정 기준

- **상태**: 워크플로마다 취소나 건너뜀을 제외한 최신 완료 실행으로 판정합니다. 하나라도 실패면 저장소를 실패로 봅니다.
- **미확인**: 활성 워크플로의 최신 결과를 확인하지 못하면 나머지가 성공이어도 정상으로 보지 않습니다. 조회가 끊겨 이전 데이터를 보여 줄 때도 정상으로 표시하지 않습니다.
- **대상 실행**: 지정한 브랜치의 실행만 셉니다. PR 실행, 포크에서 온 실행, 비활성화하거나 삭제한 워크플로는 제외합니다.
- **성공률**: 성공 ÷ (성공 + 실패). 시간 초과와 시작 실패는 실패로 셉니다.
- **실행시간**: 성공한 실행의 중앙값입니다. 저장소 단위로는 가장 오래 걸리는 워크플로의 값을 보여 줍니다.
- **배포**: GitHub 배포 기록에서 환경별 최신 1건을 보여 주고, `deploy`로 지정한 단계는 따로 표시합니다. CI 성공이나 "배포 기록 없음"은 배포 성공을 뜻하지 않습니다. PR 미리보기처럼 임시로 표시된 환경은 제외하고 최대 8개까지 보여 줍니다.
- **알림**: 처음 등록한 저장소의 기존 실패는 알리지 않습니다. 이후 실패한 실행마다 한 번씩 알리고, 끝난 지 24시간이 넘은 실패는 알리지 않습니다. 전송에 실패하면 다음 조회 때 다시 보냅니다.

## 한계

- 폴링 방식이라 알림이 조회 주기만큼 늦을 수 있습니다.
- 성공률과 실행시간은 저장소와 브랜치당 최근 실행 100개 안에서 계산합니다. 여기에 없는 활성 워크플로는 워크플로별 최근 30개를 따로 조회합니다.
- 실행 하나당 Job은 500개까지 조회하며, 넘으면 화면과 알림에 일부만 조회했다고 표시합니다. 이때 배포 Job의 실패가 보이지 않으면 배포는 "미확인"입니다.
- `continue-on-error`로 실패를 무시하는 단계를 배포 단계로 지정하면, GitHub API가 돌려주는 결과에 따라 실패가 드러나지 않을 수 있습니다. 이 동작은 확인하지 못했습니다.
- 실행 목록 API에 완료 시각이 없어 마지막 갱신 시각으로 실행시간을 계산합니다. 드물게 실제보다 길 수 있습니다.
- 전송 직후 프로그램이 강제 종료되면 같은 알림이 한 번 더 갈 수 있습니다.

## 개발

```sh
go vet ./...
go test -race ./...
```

구조와 설계 이유는 [docs/DESIGN.md](docs/DESIGN.md)에 있습니다.
