# Docker로 가상 CI 스냅샷 만들기

Go를 설치하지 않고 가상 조직 `acme-demo`의 대시보드 파일을 내 컴퓨터에 만들어 봅니다. 토큰, 설정 파일, 실제 저장소가 필요 없습니다.

## 1. 빈 폴더에 내보내기

Linux 컨테이너를 지원하는 로컬 Docker와 BuildKit을 사용합니다. 저장소 루트에서 터미널을 열고, 두 단계 모두 같은 셸에서 실행하세요. 처음에는 [Go 기본 이미지](https://hub.docker.com/_/golang)를 받기 위한 인터넷 연결이 필요할 수 있습니다.

```sh
site=$(mktemp -d) &&
docker build -f docker/demo/Dockerfile --output "type=local,dest=$site" . &&
printf '결과 폴더: %s\n' "$site"
```

- `mktemp -d`가 매번 새 폴더를 만들어 이전 결과가 섞이지 않습니다.
- 마지막 `.`은 빌드에 사용할 파일을 찾는 기준 폴더입니다. [Dockerfile.dockerignore](../docker/demo/Dockerfile.dockerignore)가 Go 소스와 내장 웹 파일만 허용합니다.
- [Dockerfile](../docker/demo/Dockerfile)의 첫 단계에서 비루트 사용자로 `export`를 실행합니다. [`RUN --network=none`](https://docs.docker.com/reference/dockerfile/#run---networknone)은 이 단계의 외부 통신을 차단합니다.
- 빈 파일 시스템인 `scratch`에 결과만 복사합니다. [`--output type=local`](https://docs.docker.com/build/exporters/local-tar/)은 마지막 단계의 파일을 내 컴퓨터로 꺼냅니다. 실행할 프로그램이나 서버는 남지 않습니다.

## 2. 결과 읽기

```sh
find "$site" -type f
grep -oE '"(demo|static)":true|"generated_at":"[^"]+"' "$site/api/snapshot.json"
```

`index.html`과 화면에 필요한 파일들, `api/snapshot.json`이 보입니다. JSON의 `"demo":true`는 가상 데이터, `"static":true`는 자동 갱신이 없는 화면을 뜻합니다. 둘 중 하나라도 빠지면 빌드가 중단됩니다. `generated_at`은 스냅샷을 만든 시각입니다.

1단계부터 한 번 더 실행했을 때 시각이 같다면 빌드 로그에서 `CACHED`를 찾아보세요. 1단계의 `docker build` 뒤에 `--no-cache`를 추가해 새로 만든 시각과 비교해 보세요.

## 포트를 열지 않는 이유

실시간 `demo`의 기본 주소 `127.0.0.1:8090`은 컨테이너 안에서는 그 컨테이너 자신을 가리킵니다. 기본 브리지 네트워크에서 [포트를 연결하면](https://docs.docker.com/engine/network/port-publishing/) 요청은 컨테이너의 네트워크 주소로 전달됩니다. 루프백 주소에서만 대기하는 서버는 이 요청을 받지 못합니다. 이 실습은 주소를 바꾸지 않고 정적 파일만 생성합니다. 화면은 HTTP로 JSON을 읽으므로 `index.html`을 더블클릭하면 데이터가 표시되지 않을 수 있습니다.
