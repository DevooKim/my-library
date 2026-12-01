# Mac 앱 조사

검토: 2026-12-02. 제품이나 바이너리는 만들지 않았고, 이 문서만 썼다. 버전과 배포 조건은 아래 공식 출처에서 그날 확인한 내용이다. 이후 바뀔 수 있다.

## 전제

- 데이터 원천은 지금처럼 **NAS의 Go 서버 하나**다. SQLite DB와 이미지는 NAS의 `/data`에 있고, 접속은 내부망 또는 Tailscale로만 한다(SPEC §1).
- 로그인은 비밀번호 한 개와 HttpOnly 세션 쿠키다. 쿠키의 Secure 여부는 `COOKIE_SECURE`(auto/true/false)로 정한다.
- 웹 앱은 이미 PWA다. vite-plugin-pwa의 `autoUpdate` 방식을 쓰고, 앱 셸은 캐시하며 `/api`는 network-first다(SPEC §7.9).
- 그래서 Mac에서 할 일은 둘 중 하나다. 지금 웹 앱을 "앱처럼" 띄우거나, 같은 서버를 가리키는 얇은 껍데기를 하나 더 만드는 것이다. Mac 쪽에 데이터를 두는 안은 다루지 않는다(동기화 문제가 생긴다).

## 선택지

### A. 지금 PWA를 브라우저에서 설치 (추가 구현 없음)

| | Safari "Dock에 추가" | Chrome/Edge "앱으로 설치" |
|---|---|---|
| 조건 | macOS Sonoma 14 이상 | 데스크톱 Chrome (Mac은 Chrome 73부터) |
| 방법 | 파일 > Dock에 추가, 또는 공유 > Dock에 추가 | 주소창의 설치 아이콘, 또는 메뉴 > 전송, 저장, 공유 > 페이지를 앱으로 설치 |
| 결과 | `~/Applications`에 웹 앱이 생기고 Dock·Spotlight에서 열린다 | Dock·Applications에서 열리는 별도 창 앱 |
| 쿠키 | Safari와 따로 둔다(방문 기록·쿠키·웹사이트 데이터 공유 안 함). Apple 가이드는 대부분 로그인 상태가 이어진다고 설명한다 | Chrome 프로필과 같은 쿠키를 쓴다 |

출처: [Apple, Use Safari web apps on Mac](https://support.apple.com/en-us/104996), [Apple, Turn a website into an app in Safari on Mac](https://support.apple.com/guide/safari/add-to-dock-ibrw9e991864/mac), [Google Chrome 도움말, Use web apps](https://support.google.com/chrome/answer/9658361?hl=en&co=GENIE.Platform%3DDesktop), [Chrome 73 새 기능](https://developer.chrome.com/blog/new-in-chrome-73), [web.dev, PWA Installation](https://web.dev/learn/pwa/installation)

- **장점**
  - 만들 것이 없다. 서버를 배포하면 Mac 쪽도 자동으로 새 버전이 된다(`autoUpdate`).
  - 서명, 공증, 배포 비용이 없다.
  - 폰과 PC가 같은 화면과 같은 코드를 쓴다.
- **단점**
  - 메뉴 막대 아이콘, 전역 단축키, 파일 시스템 접근 같은 네이티브 기능이 없다.
  - Safari 웹 앱은 Safari와 쿠키를 공유하지 않는다. 그래서 웹 앱 안에서 한 번 따로 로그인해야 할 수 있다.
  - PWA 설치 조건(HTTPS 등)을 따라야 한다. Tailscale 주소(HTTPS)는 이 조건을 맞춘다. 평문 HTTP LAN 주소로 열면 설치나 서비스 워커가 제한될 수 있다. 이 점은 실제 기기에서 확인하지 않았다.

### B. Wails 등 얇은 데스크톱 래퍼

**Wails**는 Go 백엔드와 OS 기본 웹뷰(macOS는 WKWebView)로 데스크톱 앱을 만든다. Electron처럼 Chromium을 넣지 않아서 앱이 작다.

- **버전 (GitHub releases API로 확인)**
  - `v3.1.0`: 2026-11-01, 정식
  - `v2.17.1`: 2026-11-01, 정식
  - 이후 `v3.2.0-nightly.*`: 프리릴리스
- **참고 자료**
  - [Wails v3.0.0 발표](https://wails.io/blog/wails-v3-released/)
  - [v3.1.0 발표](https://wails.io/blog/wails-v3-1-released/)
  - [저장소](https://github.com/wailsapp/wails)
  - v3 문서는 모바일(iOS/Android)을 실험 단계로 둔다.

이 앱에서 래퍼를 쓰는 방식은 두 가지다.

1. **원격 URL 래퍼:** 앱 창이 NAS의 Tailscale HTTPS 주소를 그대로 연다. Go 코드는 거의 없다.
   - PWA 설치와 기능 차이가 작다. 대신 메뉴 막대, 전역 단축키(예: 빠른 등록), 알림 같은 네이티브 기능을 붙일 수 있다.
2. **로컬 서버 내장:** my-library Go 서버를 Mac 앱 안에서 돌린다.
   - **이번 전제(NAS가 원천)와 맞지 않는다.** DB가 두 개가 되어 동기화가 필요해진다. 권하지 않는다.

- **장점 (1번 기준)**
  - 진짜 `.app`이 된다. Dock, 메뉴 막대, 전역 단축키, 파일 드래그로 CSV 가져오기 같은 Mac 전용 기능을 붙일 수 있다.
  - Go 스택이라 서버 코드를 재사용하기 쉽다(SPEC §2.1의 "Wails 검토 여지").
- **단점**
  - **배포:** 다른 Mac에서 Gatekeeper 경고 없이 열리려면 Developer ID 인증서로 서명하고 Apple 공증(notarization)을 받아야 한다. Developer ID는 Apple Developer Program(유료)에 가입해야 쓸 수 있다.
    - 공증은 hardened runtime과 secure timestamp를 요구한다.
    - 도구는 `xcrun notarytool`과 `stapler`다.
    - 출처: [Notarizing macOS software before distribution](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution), [Signing Mac Software with Developer ID](https://developer.apple.com/developer-id/), [Apple Developer Program](https://developer.apple.com/programs/)
    - 본인 Mac 한 대에서만 쓴다면 서명 없이 직접 빌드해 여는 것도 가능하다. 다만 macOS 버전마다 첫 실행 승인 절차가 다르다.
  - **업데이트:** PWA는 서버 배포만으로 갱신된다. 래퍼는 앱 껍데기를 따로 빌드·배포해야 한다.
    - 1번 방식이면 껍데기가 바뀔 일은 드물다. 그래도 웹뷰나 Wails 보안 업데이트는 직접 챙겨야 한다.
  - **유지보수:** CI에 macOS 빌드(Wails는 Mac에서 CGO 기본, v3.1의 CGO 없는 빌드는 실험 단계)가 추가된다. 웹뷰가 WKWebView라서 Safari와 같은 렌더링 차이를 그대로 안는다.

**다른 래퍼:** Tauri(Rust)도 시스템 웹뷰를 쓰는 비슷한 구조다. Electron은 Chromium을 포함해 크다. 스택이 Go라서 이번 조사에서는 Wails만 깊게 봤고, Tauri와 Electron의 버전은 확인하지 않았다.

## NAS를 원천으로 둘 때의 영향

| 항목 | PWA 설치 | Wails(원격 URL) |
|---|---|---|
| 인증 | 지금 세션 쿠키 그대로. Safari 웹 앱은 쿠키 저장소가 따로라 한 번 로그인 | WKWebView 쿠키 저장소가 앱별이라 한 번 로그인. 쿠키 Secure 설정(`COOKIE_SECURE`)과 접속 주소(HTTPS/HTTP)가 맞아야 함 |
| 네트워크 | Tailscale 연결 필요(밖에서는) | 같음. 앱이 Tailscale 연결 상태를 알려 주면 좋지만 추가 구현 |
| 오프라인 | 앱 셸은 뜨고 "오프라인이에요" 배너. 기록·조회는 연결 뒤에 됨(쓰기 대기열 없음) | 같은 웹 코드라 같음. 오프라인 쓰기를 원하면 웹 쪽에 대기열을 만들어야 하고, 래퍼만으로는 해결 안 됨 |
| 업데이트 | 서버 배포 = 즉시 반영 | 웹 화면은 즉시 반영, 껍데기는 수동 배포 |
| 키·비밀 | 클라이언트에 없음 | 껍데기에 넣지 않아야 함(서버 주소만) |

## 합리적인 다음 선택

1. **지금은 A(PWA 설치)를 공식 Mac 사용법으로 둔다.**
   - Chrome/Edge 사용자: "앱으로 설치"
   - Safari 사용자(Sonoma 이상): "Dock에 추가"
   - 할 일은 README나 설정 화면에 한 줄 안내를 넣는 것뿐이다. 서명·공증·별도 배포가 필요 없고, 데이터 원천·인증·업데이트 방식이 그대로다.
2. 실제 Mac에서 다음 세 가지를 확인한다. 이번 조사에서는 실기기로 확인하지 못했다.
   - Tailscale HTTPS 주소로 설치되는지
   - Safari 웹 앱에서 로그인이 유지되는지
   - 오프라인 배너가 뜨는지
3. 그 뒤에 **메뉴 막대 빠른 등록이나 전역 단축키가 꼭 필요해지면** B-1(Wails v3, 원격 URL 래퍼)을 검토한다. 시작 전에 정할 것은 다음과 같다.
   - 본인 Mac 전용이면 서명 없이 시작할지, 배포하려면 Apple Developer Program 비용을 낼지
   - 래퍼가 서버 주소를 어떻게 설정할지(첫 실행 시 입력)
   - 껍데기 업데이트 방법
4. 로컬 서버를 내장하는 안(B-2)은 동기화 설계가 생길 때까지 보류한다.
