# AGENTS.md

## 1. 프로젝트 개요 및 기술 스택
- **목적**: Alpine Linux(**OpenRC / `openrc-user`**) 최소 설치 기반 오디오 스트리밍 서버용 웹 관리 대시보드 및 Streamable HTTP MCP 서버. 메인 저장소(`music-dashboard`, Debian 13 기준)와 버전(`2.4.1`)을 동기화하되, Nginx·볼륨 노멀라이저(`swh-plugins`)·AirPlay 2용 `nqptp`·`midi-dashboard`(`mt32-pipewire`) 연동을 제거한 별도 경량 저장소.
- **백엔드**: Go 1.24+ 표준 라이브러리 중심 (`net/http` `ServeMux` 메서드·경로 패턴, `os/exec`, `encoding/json`, `crypto/pbkdf2`, `log/slog`, `embed`). 외부 웹 프레임워크는 사용하지 않으며 직접 의존 모듈은 3개(`github.com/google/uuid v1.6.0`, `github.com/gorilla/websocket v1.5.3`, `github.com/shirou/gopsutil/v4 v4.25.1`)로 최소화.
- **정적 빌드 타겟**: 항상 `CGO_ENABLED=0`으로 완전 정적 바이너리(`linux/amd64`, `linux/arm64`)를 빌드.
- **프론트엔드**: 단일 HTML([static/index.html](static/index.html)) 기반 Vue 3 CDN + Tailwind CSS CDN + Lucide Icons CDN + [static/js/app.js](static/js/app.js) + [static/css/style.css](static/css/style.css) (별도 Node/번들러 빌드 없음, 바이너리 실행 시 외부 `static/` 우선 로드 후 [assets.go](assets.go) `//go:embed static` 폴백).
- **시스템 연동 대상**: OpenRC / `openrc-user`(`rc-service --user`, `rc-update --user`, `supervise-daemon`), `apk`, `sudo`, `dbus-send`, PipeWire / WirePlumber (`pactl`, `wpctl`, `pw-record`, `pw-link`), `mpv`(JSON IPC 소켓), `yt-dlp`, `bluetoothctl` / `bluealsa-cli` / `l2ping` / `hcitool`, `nmcli` / `rfkill`.

## 2. 구조 및 핵심 진입점
```text
music-dashboard-alpine/
├── .github/workflows/release.yml      # v*.*.* 태그 / workflow_dispatch 시 go vet·go test 후 linux/{amd64,arm64} 정적 바이너리 + SHA256SUMS.txt GitHub Releases 게시
├── assets.go                          # //go:embed static 및 //go:embed THIRD_PARTY_LICENSES.md
├── go.mod / go.sum                    # Go 1.24 모듈 정의 (직접 의존 3개)
├── cmd/music-dashboard/
│   ├── main.go                        # CLI(--host, --port, --static-dir, --config-dir, --data-dir, --mock), 9개 도메인·MCP 배선, 우아한 종료
│   ├── signals_unix.go / signals_other.go
│   ├── main_test.go
│   └── contract_test.go               # dedicated/shared 블랙박스 HTTP·WS·MCP 계약 테스트
├── internal/
│   ├── config/                        # AppVersion("2.4.1", -ldflags -X 주입 지원), ServerMode(dedicated/shared), Capabilities 6종(CapAPKUpdates), web.env 포트 로드, MockMode, slog stderr 로거
│   ├── platform/                      # CmdRunner(run_cmd/stream, Detached Setsid), proc_unix.go/proc_other.go, fsatomic(0600 임시파일→os.Rename), auth(PBKDF2·30분 슬라이딩·5회 429), mpv JSON IPC, httpjson(AppError·RequireAdmin·RequireCap)
│   ├── system/                        # 시스템 리소스(gopsutil/v4), server_mode/capabilities, embedded/disk 라이선스, 관리자 인증, SSH(sshd) sudo, 호스트명/기기 표시 이름 헬퍼, POST /api/system/port(web.env 갱신·Detached 재시작), 전원 관리, icon.go, wifi.go
│   ├── services/                      # ManagedServices 13개(optional 10개, bluetooth 포함, user 우선→system 폴백) 병렬 OpenRC 조회, shared 모드 system 스코프 403 차단, LineInHook
│   ├── updates/                       # apk 업그레이드 목록 파싱, 커널 모듈 디렉터리 불일치 기반 재부팅 필요 감지, TryLock 409, WS /api/updates/ws/run, app_update.go(zejykim/music-dashboard-alpine 기본, SHA-256 검증·원자적 교체·Detached rc-service --user restart)
│   ├── bluetooth/                     # 어댑터 유무(available) 판별, 전원 자동 복구, 120s Discoverable/Pairable, dbus-send 기반 상태 조회, BlueALSA→PipeWire pactl 폴백
│   ├── radio/                         # 15개 국내 채널(KBS/MBC/SBS 동적 토큰 + 고정 HLS) 및 mpv-radio.sock
│   ├── youtube/                       # TryLock 429, yt-dlp 탐색/single-flight 버전 쿨다운/검색(30s·11자 ID 필터·504/502)/추출(40s), youtube_history.json(최대 30+즐겨찾기), mpv-youtube.sock
│   ├── local/                         # lsblk USB 탐색, mount_linux.go/mount_other.go, EvalSymlinks 경로 탈출 403, 자연정렬 재귀(최대 2,000곡), shared 마운트 차단, mpv-local.sock
│   ├── audio/                         # 마스터/소스 볼륨, mpd.go(표준 net TCP MPD 클라이언트), silence.go(pw-record + dbus-send GetManagedObjects 파싱), Mono DSP 체인(노멀라이저 제거), 2초 크로스페이드, Line-In 자동 일시중지, 통합 트랜스포트
│   └── mcp/                           # 전용 포트 동적 http.Server, Origin/Bearer 보안, Streamable HTTP(/mcp), 34개 도구(audio_set_normalizer 제외, annotations)+2 리소스+2 프롬프트, shared 가드
├── tests/contract/test_contract.py    # Python 3 stdlib 기반 라이브 서버 블랙박스 계약 테스트
├── static/                            # Vue 3 SPA UI (노멀라이저·Nginx·midi-dashboard 바로가기 제거)
├── init.d/music-dashboard             # OpenRC user unit 템플릿 (/srv/music-dashboard, supervise-daemon)
├── scripts/                           # POSIX sh 루트 헬퍼: music-dashboard-{apk,set-hostname,set-device-name,usb-mount,wifi}
├── install.sh                         # POSIX sh 설치 스크립트 (--mode dedicated|shared, --install-dir, web.env, OpenRC user 및 /etc/init.d/user.<user> 등록)
└── uninstall.sh                       # POSIX sh 공용 제거 스크립트 (--yes, --purge-config, --remove-ytdlp, --install-dir 자동 감지)
```

- **런타임 설정/상태 경로**:
  - `~/.config/music-dashboard/server_mode.json`: 서버 모드(`dedicated` / `shared`) 및 선택적 `capabilities` (`0600`)
  - `~/.config/music-dashboard/admin_auth.json`: 관리자 암호 PBKDF2-SHA256 해시 (`0600`, 미존재 시 기본 `"0000"`)
  - `~/.config/music-dashboard/source_volumes.json`: 입력 소스별 볼륨/음소거 상태 (원자적 교체)
  - `~/.config/music-dashboard/audio_settings.json`: 자동 전환 설정(`{"auto_switch": bool}`, 기본 `true`)
  - `~/.config/music-dashboard/mcp_config.json`: MCP 설정(`enabled=false`, `port=8100`, `auth_enabled=false`, `0600`)
  - `~/.config/music-dashboard/ui_settings.json`: 대시보드 아이콘 및 공용 모드 기기 표시 이름(`app_icon`, `icon_version`, `device_name`, `0600`)
  - `~/.config/music-dashboard/custom_icon.png`: 커스텀 PNG 아이콘(최대 512KB, `0600`)
  - `~/.config/music-dashboard/web.env`: 웹 대시보드 포트(`APP_PORT=<port>`, `0600`, OpenRC init 스크립트 및 `config.Load` 폴백)
  - `~/.config/rc/init.d/music-dashboard`: OpenRC 사용자 서비스 스크립트 (`supervise-daemon`)
  - `/srv/music-dashboard/data/youtube_history.json`: 유튜브 최근 재생(최대 30개) 및 즐겨찾기 (`--data-dir` 기준)
  - `/tmp/music-dashboard.log`: OpenRC `output_log` / `error_log`
  - `/tmp/mpv-youtube.sock`, `/tmp/mpv-radio.sock`, `/tmp/mpv-local.sock`: `mpv` JSON IPC Unix 소켓

## 3. 핵심 설계 원칙 및 제약사항
- **Go 표준 라이브러리 우선 및 구조 불변식**:
  - 외부 웹 프레임워크 도입 및 CGO 라이브러리 추가(`CGO_ENABLED=0` 유지) 금지. 직접 모듈 3개 유지.
  - 패키지 간 순환 참조 방지를 위해 소비자 측 인터페이스(`AudioCoordinator`, `YouTubePlayer`/`RadioPlayer`/`LocalPlayer`, `LineInHook`, `MCPStatusProvider`)를 두고 `cmd/music-dashboard/main.go`에서 배선.
- **OpenRC `openrc-user` 연동 및 셀프 재시작 안전성**:
  - 모든 서비스 제어는 `rc-service --user` / `rc-update --user`를 우선 시도하고, 없으면 시스템(`/etc/init.d/`)으로 폴백한다.
  - `POST /api/system/port`와 `POST /api/updates/app/apply`의 비동기 셀프 재시작(`rc-service --user music-dashboard restart`)은 `platform.CmdOptions{Detached: true}`(`Setsid: true`, `internal/platform/proc_unix.go`, `os.DevNull` 분리·`exec.Command` 컨텍스트 미연결)로 실행해 부모 종료 시 `SIGPIPE`나 컨텍스트 취소로 재시작이 중단되어 `stopped` 상태로 남지 않도록 보호한다.
- **공용 서버 모드(`shared`) 정책 및 우선순위**:
  - 우선순위: 환경변수(`MUSIC_DASHBOARD_MODE`, `MUSIC_DASHBOARD_ALLOW_APK_UPDATES` 등) > `~/.config/music-dashboard/server_mode.json` > 기본값 `dedicated`.
  - `shared` 모드에서는 호스트 전역 제어 6종(`power_control`, `hostname_control`, `ssh_control`, `apk_updates`/`CapAPKUpdates`, `usb_mount_control`, `system_services_control`)을 `platform.RequireCap`, `updates` WS 가드, MCP `services_control` 가드에서 차단(`403` / `feature_disabled`).
  - 대시보드 아이콘, 기기 표시 이름(`POST /api/system/device-name`), 웹 포트(`POST /api/system/port`), 셀프 업데이트(`GET /api/updates/app`, `POST /api/updates/app/apply`)는 관리자 인증 하에 `shared` 모드에서도 허용.
- **`apk` 업데이트 및 D-Bus 처리**:
  - `updates`는 `sudo /usr/local/sbin/music-dashboard-apk <update|upgrade|clean>` 고정 서브커맨드만 호출하며(선택적 `/usr/local/bin/safe-upgrade` 연동 지원) `/etc/sudoers.d/010_music_dashboard`의 `MUSIC_APK` 규칙(와일드카드 없음)과 정확히 일치해야 한다.
  - 재부팅 필요 여부는 실행 중인 커널(`uname -r`)의 모듈 디렉터리 존재 여부/불일치로 감지한다.
  - Alpine 최소 설치에 `busctl`이 없으므로 D-Bus 조회는 `dbus-send` 기반(`internal/audio/silence.go`의 `GetManagedObjects` 파싱, `internal/bluetooth/bluetooth.go`)으로 구현한다.
- **인증, 파일 원자성, 경로 보안 및 스크립트 표준**:
  - 리눅스 계정 비밀번호(`sudo -k -S true`)는 `POST /api/system/ssh`만 검증하며, 관리 기능은 `X-Admin-Token` 30분 슬라이딩 세션으로 보호(IP별 5회 실패 시 5분 `429` 잠금).
  - 민감 설정 파일은 임시 파일 → `0600`/`0644` → `os.Rename` 원자적 교체.
  - `local` 탐색·재생은 `filepath.EvalSymlinks` 허용 루트 검증으로 경로 탈출(`403`) 차단.
  - MCP는 Streamable HTTP(`/mcp`)만 노출하며, 34개 도구 모두 `annotations`를 포함하고 `Origin` 검증(`403`) 및 선택적 Bearer 인증(`401`, 기본 `OFF`) 적용.
  - 오디오: 2.0초/20단계 크로스페이드, `mono_downmix -> 물리 DAC` 체인 직렬화(노멀라이저 제거), Line-In 유휴 5초 자동 복구.
  - 모든 셸/init 스크립트(`install.sh`, `uninstall.sh`, `init.d/*`, `scripts/*`)는 순수 POSIX `#!/bin/sh` + BusyBox 호환 및 LF(`\n`) 줄바꿈(`.gitattributes` 강제) 유지.

## 4. 개발 환경 세팅 및 빌드·배포 절차
- **로컬 개발 실행 (Mock 모드)**:
  ```sh
  go run ./cmd/music-dashboard --mock --port 8000
  ```
- **검증 게이트**:
  ```sh
  gofmt -l .
  go vet ./...
  go test -race -count=1 ./...
  sh -n install.sh uninstall.sh init.d/music-dashboard scripts/*
  # 실행 중인 서버 대상 계약 검증:
  BASE_URL=http://127.0.0.1:8000 ALLOW_MUTATIONS=0 python3 tests/contract/test_contract.py
  ```
- **정적 크로스 컴파일 (`linux/amd64`, `linux/arm64`)**:
  ```sh
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/music-dashboard-linux-amd64 ./cmd/music-dashboard
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/music-dashboard-linux-arm64 ./cmd/music-dashboard
  ```
- **자동 릴리즈 (GitHub Actions)**: [.github/workflows/release.yml](.github/workflows/release.yml)은 `v*.*.*` 태그 푸시 또는 `workflow_dispatch` 실행 시 `go vet`/`go test` 통과 후 `linux/amd64`·`linux/arm64` 정적 바이너리와 `SHA256SUMS.txt`를 GitHub Releases에 업로드한다.
- **Alpine 설치**:
  ```sh
  chmod +x install.sh
  ./install.sh                  # 또는 ./install.sh --mode shared
  ```

## 5. 주의사항 및 알려진 한계 (Gotchas)
- **임베드 정적 자산 및 라이선스 문서 재빌드**: [assets.go](assets.go)가 `static/`과 `THIRD_PARTY_LICENSES.md`를 바이너리에 임베드하므로 수정 후에는 반드시 정적 바이너리를 재빌드해야 하며, [static/index.html](static/index.html)의 `?v=...` 캐시 버스팅 쿼리도 함께 갱신해야 한다.
- **UI 테마 및 플랫 컨트롤 불변식 (`v2.4.0`)**: 기본(다크)은 `:root`(웜 에스프레소), 라이트는 `html.light-mode`(웜 크림)로 `--hb-*` CSS 변수를 공유하며, 오디오 제어 입력 소스는 `divide-y hb-divide` 기반 컴팩트 5행 가로 믹서와 `.hb-slider`를 사용한다. `.hb-logo-badge`·`.hb-tab-active`·`.hb-btn-accent`·`.bg-red-600`·슬라이더 썸은 `box-shadow: none`을 유지하고, [static/css/style.css](static/css/style.css)에서 솔리드 버튼 흰 글자(`#ffffff !important`) 규칙은 반드시 `.text-white` 오버라이드 뒤에 두어야 하며, 모든 모달 카드에는 `hb-panel` 클래스를 부여해야 한다.
- **OpenRC `PATH` 보존 필수**: `init.d/music-dashboard`에서 `PATH`를 덮어쓰지 않고 `export PATH="${HOME}/.local/bin:/usr/local/bin:${PATH}"`처럼 기존 `${PATH}`를 유지해야 OpenRC 내부 헬퍼(`/usr/libexec/rc/bin` 등)가 정상 호출된다.
- **커스텀 바이너리 우선 탐색**: `install.sh`는 `/usr/local/bin`을 `PATH` 앞에 두어 사용자가 직접 빌드한 `mpv` 등을 먼저 인식하고 `apk add mpv`로 가려지지 않도록 한다.
- **비대화형 환경의 `XDG_RUNTIME_DIR`**: SSH 비대화형 세션 등에서는 `XDG_RUNTIME_DIR`이 자동 설정되지 않으므로 `install.sh`와 `init.d/music-dashboard`에서 `/run/user/$(id -u)`를 기본값으로 지정한다. 헤드리스 부팅 자동 기동은 `/etc/init.d/user.<user>` 심볼릭 링크와 `rc-update add user.<user> default`에 의존한다.
- **`yt-dlp` musl 설치 순서**: 기존 `yt-dlp` 바이너리 → `apk add yt-dlp` → 시스템 `python3` 기반 공식 zipapp 사전 컴파일(`.pyc`) 래퍼 순으로 설치한다.
- **바이너리 셀프 업데이트 범위**: `internal/updates/app_update.go`의 원클릭 업데이트는 실행 바이너리만 원자적으로 교체하며 `/usr/local/sbin/music-dashboard-*`, `/etc/sudoers.d/010_music_dashboard`, OpenRC init 스크립트는 수정하지 않는다. 해당 항목이 변경되는 릴리즈는 `install.sh` 재실행이 필요하다.
- **`sudoers` 권한 범위 (`dedicated` vs `shared`)**: `dedicated` 모드에서만 관리 대상 시스템 OpenRC 유닛, `/usr/local/sbin/music-dashboard-apk`(고정 서브커맨드 3종: `update`, `upgrade`, `clean`), `reboot`/`poweroff`, `l2ping`/`hcitool dc`, 루트 헬퍼를 등록하며, `shared` 모드에서는 `/usr/local/sbin/music-dashboard-set-device-name` 단일 헬퍼만 최소 권한으로 등록한다.
- **USB 마운트 설정 경로 호환**: `install.sh`는 Alpine 관례 경로인 `/etc/conf.d/music-dashboard-usb`를 생성하고(기존 `/etc/default/music-dashboard-usb`는 정리), `scripts/music-dashboard-usb-mount`는 `/etc/conf.d` 우선·`/etc/default` 폴백으로 읽으며, `uninstall.sh`는 두 경로를 모두 제거한다.
- **외부 API·CDN 의존성**: KBS/MBC/SBS 스트림 URL과 `yt-dlp` 추출은 외부 API 변경에 영향을 받을 수 있으며, 클라이언트 브라우저에 인터넷 연결이 없으면 외부 CDN(Vue 3, Tailwind CSS, Lucide) UI가 로드되지 않는다.
