# 기록 API (Step 2)

- `GET /api/works` → `Work[]` (최근 갱신순, 비면 `[]`).
- `GET /api/works/{id}` → `Work`.
- `PATCH /api/works/{id}/entry` (`application/json`) → 갱신된 `Work`. URL의 `id`는 작품 ID다.

응답은 기존 화면용 fixture와 같은 camelCase 구조다. `rating`, `review`, `startedAt`, `finishedAt`은 항상 포함하며 미설정 값은 `null`이다. `creators`는 배열이다. 없는 작품은 404다.

PATCH에는 `rating` (반 칸 단위 정수 1~10), `status` (`wishlist`, `in_progress`, `done`, `dropped`), `review` (줄바꿈 없이 최대 1,000자), `startedAt`, `finishedAt` (`YYYY-MM-DD`) 중 바꿀 필드만 보낸다. 미지정은 유지, 명시적 `null`은 지우기다(`status`에는 `null` 금지). 빈 객체는 변경하지 않는다. `in_progress` 또는 `done`으로 최초 전환할 때 대응 날짜가 비었고 요청에서 생략됐으면 서버의 오늘(서버 로컬 시간대)을 채운다. 요청의 날짜 또는 `null`이 우선이며, 지운 날짜는 같은 상태 재저장이나 재진입으로 복구되지 않는다.

# 검색·등록·이벤트 API (Step 3)

- `GET /api/search?q=…&types=movie,tv,book,person` → `SearchResult {mode, items[], people?, peopleFirst?, failures[]}`.
  - 유형별 공급자를 병렬로 부르고 각각 3초 제한이다. 실패하거나 키가 없는 공급자는 `failures[{type, source, reason}]`(`not_configured`·`timeout`·`unavailable`·`not_found`)에만 남고 나머지 결과는 그대로 온다.
  - `items[]`는 유형별로 묶여 온다. 영화와 TV 중 더 맞는 작품이 있는 쪽이 먼저고 책은 마지막이다. 영화와 TV는 제목 일치에 TMDB 인기도와 평가 수를 더해 정렬하고, 기본으로 보여 줄 것이 아니면 `more: true`다.
  - `q`가 유튜브 영상 URL이면 `mode: "youtube"`로 그 영상 하나만 해석한다.
  - 책은 카카오가 주 공급자이고 실패하면 네이버로 넘어간다.
  - `items[]`: `type, source, sourceId`(TMDB 숫자, 영상 ID, ISBN), 제목·창작자·길이 등. `previewUrl`은 허용된 원격 CDN 이미지(검색 미리보기 전용), `workId`는 이미 등록된 작품일 때만 있다.
  - `people[]`: 이름이 맞는 사람. `type: screen`은 TMDB 인물(`id`, `role`), `type: book`은 책 검색 결과에서 찾은 저자(ID 없음). `peopleFirst: true`면 작품보다 먼저 보여 줄 만큼 이름이 정확하다. `types`에 `person`이 없으면 오지 않는다.
- `GET /api/catalog/person?type=screen|book&name=…` → `PersonWorks {name, role?, previewUrl?, items[], more}`. 그 사람의 작품과 맡은 일(`role`)이다.
  - 영화·TV는 이름이 같은 사람이 있어 `work=movie:<id>|tv:<id>-s<n>`(그 이름이 나온 작품)이나 `id`(검색 결과의 인물 ID)를 함께 보내면 정확히 고른다. 둘 다 없으면 이름으로 찾는다.
  - 책 저자는 이름으로만 찾는다(카카오에는 저자 ID가 없다). `more: true`면 다 보여 준 것이 아니다.
- `POST /api/works` (`RegisterRequest`) → `RegisterResult {work, created, undoToken?}`.
  - 공급자 항목은 `{type, source, sourceId}`만 보낸다. 서버가 공급자에서 다시 받아 저장한다. 클라이언트가 보낸 메타데이터·URL·아트워크는 받지 않는다.
  - 수동 등록은 `source: "manual"`과 `manual: {title, …}`. 키가 없어도 된다. `sourceId`에 요청 ID를 넣으면 재시도해도 같은 작품을 돌려준다.
  - 상태 기본값: `rating`이 있으면 `done`(완료일 오늘), 없으면 `wishlist`. `status`로 바꿀 수 있다.
  - 새 작품은 201과 `undoToken`. 이미 있으면 200, `created: false`, 기존 기록은 바꾸지 않는다. 카카오·네이버는 같은 ISBN이면 같은 책으로 본다.
  - 오류: 키 없는 공급자 503, 공급자에 없는 항목 404, 공급자 장애 502, 형식 오류 422.
  - DB의 TMDB `source_id`는 `movie:<id>`/`tv:<id>`다. API의 `sourceId`는 숫자 그대로다.
- `PUT /api/series/groups` `{seriesKey, title, workIds}` → `{groupedSeries}`. 그 시리즈를 홈과 보관함에서 카드 하나로 묶는다. `DELETE /api/series/groups/{seriesKey}`는 푼다.
  - `tv:<id>`·`collection:<id>`는 TMDB 시리즈다. `workIds`는 시리즈 정보가 없던 작품을 채우는 데만 쓴다.
  - `manual:<uuid>`는 직접 묶은 시리즈다. 키는 클라이언트가 만든다. `workIds`가 구성 전체라서 빠진 작품은 묶음에서 나간다. 이름과 보관함에 있는 작품 두 편 이상이 필요하다(아니면 422).
  - 직접 묶은 시리즈는 `works.extra.manualSeries`에 따로 저장한다. `Work.seriesKey`·`seriesTitle`에는 이것이 먼저 나오고, 풀면 TMDB 시리즈가 다시 나온다. 메타데이터를 새로 받아도 남는다.
- `POST /api/works/{id}/undo-registration` `{undoToken}` → 204. 등록 응답의 토큰으로 10분 안에, 기록을 고치기 전에만 지운다. 아니면 409. 서버를 재시작하면 토큰이 무효가 된다. 저장된 이미지 파일은 내용 주소라 지우지 않는다.
- `GET /api/events` (SSE). 이벤트 이름은 `work`, 데이터는 `WorkEvent {workId, change, imageKind?, imageStatus?}`.
  - `change`: `created`·`deleted`·`image`. `imageStatus: done`이면 DB가 이미 갱신된 상태다.
  - 25초마다 주석 heartbeat를 보낸다. 지난 이벤트는 다시 보내지 않으니 재연결하면 목록을 다시 받는다.
- `GET /api/images/<sha256>.jpg`: `DATA_DIR/images`의 아트워크만 읽기 전용으로 준다(Step 6부터 인증 필요, `Cache-Control: no-store`). `Work.posterUrl`·`backdropUrl`이 이미지 작업 뒤 이 경로를 가리키고 `color`·`thumbhash`도 채워진다. 작업 전에는 없다(fixture 경로는 유지).
- 이미지 워커는 서버와 함께 시작하고 종료 시 먼저 멈춘다. DB 하나에 서버 프로세스 하나만 띄운다.

## 키 주입 (로컬)

키는 저장소 루트 `.env`(git 제외, 권한 600)에만 둔다. 서버는 환경 변수만 읽고 키 값이나 공급자 요청 URL을 로그에 남기지 않는다. 키가 없으면 그 공급자만 `not_configured`가 되고 서버는 정상 실행된다.

```sh
# make dev: dev.sh가 루트 .env를 자기 프로세스에만 읽는다(값은 출력하지 않음).
# DATA_DIR은 .env 값 대신 data/dev를 쓴다(호출 시 DATA_DIR/PORT를 주면 그 값 우선).
# APP_PASSWORD나 SESSION_SECRET이 없으면 변수 이름만 알리고 시작하지 않는다.
make dev
# 빌드한 바이너리는 서브셸에서만 export한다.
(set -a; . ./.env; set +a; DATA_DIR="$PWD/data" ./bin/my-library)
```

- `.env`는 셸로 읽히므로 값에 공백이나 특수 문자가 있으면 작은따옴표로 감싼다.
- `cat .env`, `env`, `set -x`처럼 값을 출력하는 명령은 쓰지 않는다. 확인은 `grep -c '^TMDB_API_KEY=.' .env`처럼 존재 여부만 본다.
- 사용 변수: `TMDB_READ_TOKEN`(또는 `TMDB_API_KEY`), `YOUTUBE_API_KEY`(없으면 oEmbed), `KAKAO_REST_API_KEY`, `NAVER_CLIENT_ID`·`NAVER_CLIENT_SECRET`.

## 생성과 로컬 실행

- 루트의 `make gen-server`는 sqlc Go 코드와 `server/openapi.json`을 생성한다. OpenAPI만 생성하려면 `cd server && go run ./cmd/openapi` (JSON을 stdout에 출력). 실행 서버에서도 `/openapi.json`을 제공한다.
- `make gen`은 `gen-server` 뒤 `pnpm --dir web gen:api`를 실행한다. Web 타입 생성 스크립트는 `web/` 기준 `../server/openapi.json`을 읽는다.
- `sh scripts/seed-dev.sh`는 Web fixture를 개발 DB `data/dev/library.db`에만 추가한다. 재실행해도 기존 작품과 기록은 변경하지 않는다. `make dev`는 기본값으로 같은 DB를 사용하지만 시드를 자동 실행하지 않는다.
- 보관함 탐색 검증용 임시 DB: `cd server && go run ./cmd/seed-explore -dir <빈 디렉터리> -n 400`. 이미 `library.db`가 있으면 거부한다. `(set -a; . ../.env; set +a; DATA_DIR=<그 디렉터리> PORT=18080 ../bin/my-library)`로 띄우면 기존 개발 DB와 섞이지 않는다(Step 6부터 로그인 변수가 필요).
- 일반 서버는 `$DATA_DIR/library.db`를 사용한다(`DATA_DIR` 기본값은 실행 디렉터리 기준 `./data`). 스키마는 시작할 때 마이그레이션하지만 fixture는 넣지 않는다.

# 로그인·백업 (Step 6)

- 서버는 `APP_PASSWORD`(8자 이상)와 `SESSION_SECRET`(32자 이상)이 없으면 시작하지 않는다. 서버 바이너리에 우회는 없다. 테스트는 프로세스 안에서 만든 테스트 전용 값만 쓴다.
- `COOKIE_SECURE=auto|true|false`(기본 `auto`: 서버가 직접 TLS를 받을 때만 Secure). `X-Forwarded-*`는 읽지 않는다. HTTPS 프록시 뒤면 `true`.
- 공개: `GET /healthz`, SPA 정적 파일, `/api/auth/login`·`logout`·`session`. 그 밖의 `/api/*`와 `/openapi.*`·`/docs`·`/schemas/*`는 세션이 필요하다(401 problem+json). 쓰기 요청은 `http.CrossOriginProtection`으로 교차 출처를 403 처리한다.
- `POST /api/auth/login {password}` → 204 + 쿠키 `my_library_session`(HttpOnly, SameSite=Strict, 30일). 틀리면 401, 주소별 15분 5회·전체 15분 50회 실패 뒤 429 + `Retry-After`. `POST /api/auth/logout` → 204. `GET /api/auth/session` → 항상 200 `{authenticated, expiresAt?}`, 절반 이상 지나면 쿠키 연장.
- `GET /api/backup` → ZIP(`manifest.json`, `VACUUM INTO` 스냅샷 `library.db`, 참조 이미지만). 임시 파일은 `DATA_DIR/.backup-*`. 동시에 하나만(409).
- `GET /api/export.json`, `GET /api/export.csv`(UTF-8 BOM) → 사람이 읽는 내보내기. 복원용이 아니다.
- 복원: `my-library restore [-data DIR] <backup.zip>`. `DIR`(기본 `DATA_DIR`)이 비어 있어야 한다. 검증(이름·크기·체크섬·이미지 해시·무결성·스키마 버전·참조 이미지)을 모두 통과한 뒤에만 쓰고, 기존 파일은 덮어쓰지 않는다. 서버를 띄우기 전에 실행한다.
- `my-library healthcheck` → `127.0.0.1:$PORT/healthz`가 200이면 종료 코드 0.
