# my-library

영화, 드라마(OTT), 유튜브, 책을 한곳에 기록하고 평가하는 **개인용 셀프호스팅 미디어 로그**입니다.
왓챠피디아·Letterboxd 같은 기록 서비스를 내 서버에서, 내 데이터로 쓰고 싶어서 만들었습니다.

- **3초 기록** — `⌘K`(모바일은 ＋)로 검색 → 선택 → 숫자 키로 별점 → 저장. 별점을 주면 '봤어요'와 오늘 날짜가 자동으로 들어갑니다.
- **시네마틱 갤러리** — 다크 모드에서 포스터·표지·썸네일이 주인공입니다. 세로(2:3)와 가로(16:9) 아트워크가 섞여도 한 줄에는 한 가지 비율만 씁니다.
- **자동 메타데이터** — TMDB(영화·드라마, 시즌별), 유튜브 링크, 카카오 책 검색. 아트워크는 서버에 저장해 원본이 사라져도 남습니다.
- **기록** — 0.5 단위 별점, 한줄평, 상태(보고 싶어요·보는 중·봤어요·하차), 어디서 봤는지(OTT), N회차 감상 기록, 출연진.
- **탐색과 통계** — 타입·상태 필터, 정렬, 검색, 월·연도별 통계. 감독·배우·저자 이름으로 찾고, 상세에서 이름을 누르면 그 사람의 작품이 열립니다.
- **시리즈 묶기** — 시즌과 시리즈 영화를 카드 하나로 묶습니다. 원하는 작품을 골라 직접 묶을 수도 있습니다.
- **셀프호스팅** — Go 바이너리 하나 + SQLite 파일 하나. Docker 컨테이너 하나로 돌고, 원클릭 백업·복원과 JSON/CSV 내보내기를 지원합니다. PWA로 홈 화면에 설치할 수 있습니다.

> 1인용 앱입니다. 로그인은 단일 비밀번호이며, 공인 인터넷이 아니라 내부망이나 Tailscale 같은 사설망에서 쓰는 것을 전제로 합니다.

## 기술 스택

| 영역 | 사용 |
|---|---|
| 서버 | Go, chi + Huma(OpenAPI 자동 생성), SQLite(modernc, CGO 없음), sqlc, goose |
| 웹 | React, Vite, TypeScript, TanStack Router/Query, Tailwind CSS, cmdk, Motion |
| 배포 | Docker(멀티 아키텍처 amd64/arm64), PWA |
| 폰트 | [SUIT](https://github.com/sun-typeface/SUIT) (SIL OFL 1.1) |

설계와 결정 사항은 [`docs/SPEC.md`](docs/SPEC.md), [`docs/DECISIONS.md`](docs/DECISIONS.md), 화면 시안은 [`docs/design/`](docs/design)에 있습니다.

## 메타데이터 API 키

키가 없으면 해당 공급자만 꺼지고 앱은 그대로 동작합니다(직접 입력 등록은 항상 가능).

| 공급자 | 환경 변수 | 발급 |
|---|---|---|
| TMDB (영화·드라마) | `TMDB_API_KEY`, `TMDB_READ_TOKEN` | [themoviedb.org → Settings → API](https://www.themoviedb.org/settings/api) |
| YouTube Data API v3 (길이·설명) | `YOUTUBE_API_KEY` | Google Cloud Console. 없으면 oEmbed로 제목·채널·썸네일만 |
| 카카오 책 검색 | `KAKAO_REST_API_KEY` | [Kakao Developers](https://developers.kakao.com) |

## 첫 실행 (Docker)

```sh
test -e .env || (umask 077; cp .env.example .env)  # 기존 .env는 보존
# 필수: APP_PASSWORD(8자 이상), SESSION_SECRET(32자 이상 무작위)
docker compose up -d --build
```

열기: <http://localhost:8080> → 비밀번호 로그인. 헬스체크: `GET /healthz`.

| 환경 변수 (이름만) | 설명 |
|---|---|
| `APP_PASSWORD` | 로그인 비밀번호. 필수, 8자 이상 |
| `SESSION_SECRET` | 세션 서명 키. 필수, 32자 이상. 바꾸면 모든 세션이 끊긴다 |
| `COOKIE_SECURE` | `auto`(기본) / `true` / `false`. 아래 HTTPS 절 참고 |
| `TMDB_API_KEY`, `TMDB_READ_TOKEN`, `YOUTUBE_API_KEY`, `KAKAO_REST_API_KEY`, `NAVER_CLIENT_ID`, `NAVER_CLIENT_SECRET` | 메타데이터 공급자 키. 없으면 그 공급자만 꺼진다 |
| `HOST_PORT`, `BIND_ADDR` | 호스트 쪽 포트(기본 8080)와 바인드 주소(기본 `127.0.0.1`, 이 기기에서만 접속). NAS·내부망·Tailscale로 접속하려면 `BIND_ADDR`을 NAS의 LAN IP·Tailscale IP(또는 `0.0.0.0`)로 명시 |
| `TZ` | 시간대(기본 `Asia/Seoul`). 시작일·완료일의 "오늘" 기준 |

비밀번호와 키는 `.env`에만 둔다. 이미지와 로그에는 들어가지 않는다(`.dockerignore`가 `.env`와 `data/`를 빌드에서 제외).

### 컨테이너 구성
- 컨테이너 포트 `8080`, 데이터 볼륨 `data` → `/data` (`library.db`와 `images/`).
- 비루트(uid/gid `10001`), 읽기 전용 루트 파일시스템, 모든 capability 제거.
- **DB 하나에 서버 하나.** 같은 `/data`를 두 컨테이너가 동시에 열지 않는다.
- 로컬 폴더를 `/data`에 마운트하려면(`./data:/data`) 먼저 `chown -R 10001:10001 ./data`.

## 개발

```sh
make dev      # Go :8080 + Vite :5173
make lint test build
```

## 이미지와 아키텍처

NAS CPU에 맞는 아키텍처를 고른다. 모르면 NAS에서 `uname -m`: `x86_64`면 `linux/amd64`, `aarch64`면 `linux/arm64`.

```sh
make docker              # 이 Mac 아키텍처로 빌드해 my-library:local 로 로드
make docker-multiarch    # amd64 + arm64 빌드 가능 여부만 확인 (어디에도 올리지 않음)
make docker-save PLATFORM=linux/amd64   # bin/my-library-linux-amd64.tar 생성
# NAS로 옮겨서
docker load -i my-library-linux-amd64.tar
```

레지스트리에 한 이미지로 두 아키텍처를 올리려면 `docker buildx create --use`로 `docker-container` 드라이버를 만든 뒤 `docker buildx build --platform linux/amd64,linux/arm64 -t <레지스트리>/my-library --push .`를 쓴다(기본 `docker` 드라이버는 멀티 플랫폼을 한 번에 지원하지 않는다).

## 접속과 보안 (NAS, 내부망, Tailscale)

- 이 앱은 **단일 비밀번호**만 쓴다. 공유기 포트포워딩 등으로 공인 인터넷에 그대로 열지 않는다.
- 내부망만 쓰려면 NAS의 LAN IP로 접속한다. 기본 바인드는 `127.0.0.1`이라 다른 기기에서 접속하려면 `.env`에 `BIND_ADDR=<NAS의 LAN IP>`처럼 명시해야 한다(`0.0.0.0`은 모든 인터페이스에 노출).
- 외부에서는 Tailscale을 쓰는 것을 권한다. 같은 tailnet 안의 `http://<NAS의 tailnet IP 또는 이름>:<포트>`로 접속한다. 접근 규칙(ACL)은 본인 계정 정책에서 관리한다.
- 로그인 실패는 접속 주소별로 제한되고, 서버는 `X-Forwarded-*` 헤더를 신뢰하지 않는다. 앞단에 프록시를 두면 모든 요청이 프록시 주소로 보여 제한이 합쳐진다.

### HTTPS와 PWA
- PWA 설치(홈 화면 추가)와 서비스 워커는 **HTTPS 또는 `localhost`**에서만 동작한다. 평문 HTTP LAN 주소에서는 앱이 일반 웹페이지로만 동작한다.
- HTTPS는 앞단에서 종료한다(예: Tailscale Serve, 리버스 프록시). 이때 `COOKIE_SECURE=true`로 설정한다. 평문 HTTP로 접속하는 동안 `true`면 브라우저가 쿠키를 저장하지 않아 로그인이 안 된다.
- 평문 HTTP(내부망·tailnet IP)만 쓸 때는 `auto`(기본)를 그대로 둔다.

## iPhone 단축어 (공유 링크 API)

넷플릭스·티빙·왓챠·유튜브·TMDB 등에서 공유한 링크를 바로 기록한다.

1. `.env`에 `API_TOKEN`을 32자 이상 무작위 값으로 넣고 재시작한다(예: `openssl rand -hex 32`). 비워 두면 Bearer 인증은 꺼진다.
2. 단축어에서 "공유 시트에 표시"를 켜고, **URL 콘텐츠 가져오기**로 보낸다.
   - URL: `https://<내 서버 주소>/api/works/from-link`, 방법: `POST`
   - 헤더: `Authorization: Bearer <API_TOKEN 값>`, `Content-Type: application/json`
   - 본문(JSON):

```json
{ "input": "단축어 입력(공유 텍스트와 링크)", "status": "done", "rating": 8 }
```

- `input` 대신 `url`만 보내도 되고, `title`, `review`, `platform`(예: `넷플릭스`)을 함께 보낼 수 있다. 플랫폼을 비우면 링크 주소로 알아낸다.
- 새로 등록하면 `201`, 이미 있는 작품이면 기록을 건드리지 않고 `200`을 준다. 응답의 `matchedBy`로 찾은 방법을 알 수 있다.
- 잘못된 토큰은 로그인 실패처럼 접속 주소별로 제한된다(15분에 5회). 토큰 값은 로그나 응답에 남지 않는다.

## MCP (에이전트 연결)

Claude Code 같은 에이전트가 기록을 읽고 남길 수 있다. 주소는 `https://<내 서버 주소>/mcp`(Streamable HTTP)이고, 위의 `API_TOKEN`을 Bearer로 보낸다. `API_TOKEN`이 비어 있으면 연결할 수 없다.

```sh
# Claude Code. 토큰은 셸 기록에 남지 않게 환경 변수로 넘긴다.
claude mcp add --transport http my-library https://<내 서버 주소>/mcp \
  --header "Authorization: Bearer $MY_LIBRARY_TOKEN"
```

| 도구 | 하는 일 |
| --- | --- |
| `list_works` | 보관함 목록. 유형·상태·검색어·별점·완료일로 거른다 |
| `get_work` | 작품 상세, 회차, 유튜브 요약 |
| `search_catalog` | 등록할 작품 찾기(TMDB, 책) |
| `add_work`, `add_work_from_link` | 작품 등록(검색 결과, 직접 입력, 공유 링크) |
| `update_record` | 상태·별점·한줄평·플랫폼·날짜 수정 |
| `add_round`, `update_round` | 회차 추가·수정 |
| `get_stats` | 월·연 통계 |
| `list_reports`, `get_report` | 저장된 AI 리포트 읽기 |
| `list_platforms` | 플랫폼 값 목록 |

- 삭제, 설정, 백업, AI 생성(추천·요약·리포트 만들기)은 도구에 없다.
- 도구로 바꾼 기록은 열려 있는 화면에 바로 반영된다.
- 서버가 내부망·tailnet에만 있으므로 에이전트가 같은 망의 기기에서 돌아야 한다. claude.ai 웹 커넥터처럼 밖에서 접속하는 클라이언트는 닿지 않는다.

## 백업과 복원

`/data` 하나가 전부다. 백업 ZIP에는 `manifest.json`, SQLite 스냅샷(`library.db`), 그 스냅샷이 참조하는 `images/`만 들어간다(`.env`, 키, 임시 파일 제외).

### 백업 (로그인한 상태)
브라우저에서 `GET /api/backup`을 열거나 로그인 쿠키로 받는다. 사람이 읽는 내보내기는 `GET /api/export.json`, `GET /api/export.csv`.

```sh
# 셸 기록에 비밀번호를 남기지 않는다. Python 3로 JSON 인코딩한다.
(
  set -eu
  jar=$(mktemp)
  trap 'rm -f "$jar"' EXIT
  python3 -c 'import getpass,json; print(json.dumps({"password":getpass.getpass()}))' |
    curl -fsS -c "$jar" -H 'Content-Type: application/json' -d @- http://localhost:8080/api/auth/login
  curl -fsS -b "$jar" -OJ http://localhost:8080/api/backup
)
```

### 복원: 새 빈 볼륨에만
복원은 **비어 있는 대상**에만 쓴다. 운영 데이터를 덮어쓰지 않으며, 비어 있지 않으면 아무것도 쓰지 않고 실패한다. **서버를 띄우기 전에** 복원한다(서버가 먼저 뜨면 빈 DB가 생겨 복원이 거부된다).

```sh
# 1) 새 프로젝트 이름 = 새 빈 볼륨 (운영 프로젝트와 다른 이름)
docker compose -p my-library-restore run --rm --no-deps \
  -v "$PWD/my-library-20260101-000000.zip:/backup.zip:ro" app restore /backup.zip
# 2) 복원본으로 실행 (HOST_PORT를 운영과 다르게)
HOST_PORT=8081 docker compose -p my-library-restore up -d
```

확인이 끝나 운영으로 쓰기로 했다면, 운영 프로젝트를 멈추고 데이터 볼륨을 교체한다. 지우기 전에 기존 볼륨 백업이 있는지 먼저 확인한다. 잘못된 ZIP(경로 이탈, 해시 불일치, 무결성 오류 등)은 쓰기 전에 거부된다.

### 검증 스크립트
```sh
make docker-smoke       # 격리된 compose 실행, 헬스체크, 볼륨 유지 확인
make docker-verify-restore   # 기록 생성 → 백업 → 새 빈 볼륨 복원 → 데이터 동일 확인
```
둘 다 별도 프로젝트 이름, 임시 볼륨, 임시 자격 증명, 로컬 포트를 쓰고 자기가 만든 것만 지운다.

## 출처 표기

This product uses the TMDB API but is not endorsed or certified by TMDB. OTT 제공처 정보는 JustWatch 데이터를 TMDB를 통해 사용합니다.

## 라이선스

[MIT](LICENSE). 번들된 SUIT 폰트는 [SIL Open Font License 1.1](web/public/fonts/OFL.txt)을 따릅니다.
