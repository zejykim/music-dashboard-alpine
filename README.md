# 🎵 Music Dashboard (Alpine Linux / OpenRC Edition)

Alpine Linux(**OpenRC / `openrc-user`**) 최소 설치 기반 오디오 스트리밍 서버를 위한 웹 관리 콘솔(Web GUI Dashboard)과 **Streamable HTTP MCP(Model Context Protocol) 서버**입니다.

> [!IMPORTANT]
> **프로젝트 범위 안내 (관리·제어 인터페이스)**
> - 이 프로젝트는 오디오 스트리밍 서버 전체를 설치하는 올인원 패키지가 아니라, **사용자가 미리 설치·구성해 둔 시스템 오디오/스트리밍 서비스를 제어하기 위한 웹 관리 인터페이스**입니다.
> - **사전 구성 필요**: `PipeWire` / `WirePlumber` 및 연동할 외부 OpenRC 서비스(`shairport-sync` AirPlay 1, DLNA/UPnP `gmediarender` 또는 `upmpdcli`+`mpd`, 블루투스 오디오, `pipewire_patchbay`, `mono-audio` 등)는 사용자가 먼저 설치·설정해 두어야 합니다.
> - **대시보드가 직접 제공**: `install.sh`는 대시보드 본체와 `mpv`, `yt-dlp`, `curl` 등 자체 재생에 필요한 도구만 설치하므로 **유튜브 음악·인터넷 라디오·로컬 USB 음악** 재생은 별도 스트리밍 데몬 없이도 사용할 수 있습니다.

Debian 메인 버전([music-dashboard](https://github.com/zejykim/music-dashboard))과 버전(`2.4.1`)을 동기화하되, 최소 설치 목적에 맞춰 **Nginx 리버스 프록시, 볼륨 노멀라이저, AirPlay 2용 `nqptp`, `midi-dashboard` 연동을 제거**한 경량 에디션입니다. 외부 런타임(`.venv`, Python 의존성) 없이 단일 정적 Go 바이너리(`linux/amd64`, `linux/arm64`)로 동작하며, 스마트폰·태블릿·PC 브라우저에서 마스터 볼륨과 통합 재생 제어, 모노/스테레오 출력 전환, 유튜브 음악, 한국 인터넷 라디오, 블루투스, 로컬 음악, OpenRC 서비스, APK 패키지 업데이트, 시스템/SSH/MCP 접속 상태를 원클릭으로 관리할 수 있습니다.

> [!WARNING]
> **보안 안내 (내부 네트워크 전용)**
> - 이 대시보드와 내장 MCP 서버는 **신뢰된 내부 네트워크(LAN) 전용**으로 설계되었습니다. 포트 포워딩 등을 통해 **외부 인터넷에 직접 노출하지 마세요.** (외부 접속이 필요하면 VPN 또는 별도 인증이 적용된 HTTPS 리버스 프록시를 사용하세요.)
> - 설치 직후 초기 관리자 암호는 **`0000`** 입니다. 설치 완료 후 반드시 `시스템 정보` → `관리자 암호 관리`에서 **초기 암호를 변경**하세요.

---

## 🌟 주요 기능 (7개 탭 구성)

### 1. 🎧 오디오 제어 (`audio`)
* **마스터 볼륨 & 통합 재생 컨트롤**:
  * 터치 친화적 마스터 볼륨 슬라이더(0~100%), 프리셋(20/40/60/80%), 음소거 토글
  * 마스터 볼륨 카드 상단의 **통합 재생 컨트롤(`재생` / `일시정지` / `중지`)** 및 현재 활성 소스 배지·곡/채널명 표시
    * **유튜브 음악 / 라디오 / 로컬 음악**: 재생·일시정지·중지 전체 제어 및 대기 시 최근 곡/채널 바로 재개
    * **다중 사용자 추출·로딩 안내**: 유튜브 오디오 추출 또는 라디오 스트림 연결 중일 때 마스터 볼륨 카드 상단에도 진행 상태를 표시
    * **블루투스**: D-Bus(`MediaPlayer1` / `MediaControl1`, `dbus-send`) 기반 AVRCP 원격 제어 및 기기명 표시, PipeWire PCM 샘플링 기반 무음 대기 자동 필터링
    * **AirPlay / DLNA (`gmediarender` · `upmpdcli`+`mpd`) / Line-In**: 활성 스트리밍 감지 및 `중지` 버튼 지원 (`Line-In` 중지 시 음소거, `upmpdcli`+`mpd` 사용 시 재생/일시정지 및 현재 곡 제목 표시 지원)
  * **2초 크로스페이드 자동 전환 (`시스템 정보` 탭에서 ON/OFF, 기본값 `ON`)**: 재생 중인 소스가 있을 때 새 입력이 들어오면 2초간 페이드아웃하며 자동 전환하고, 2초 이내 새 입력이 끊기거나 짧은 알림음인 경우 기존 출력을 자동 복구 (OFF 시 PipeWire 기본 동시 믹싱)
* **입력 소스 볼륨 제어 (컴팩트 5행 가로 믹서)**:
  * `AirPlay`, `DLNA / UPnP`, `블루투스 오디오`, `내장 미디어` 및 `외부 입력`(`pipewire_patchbay` 서비스 구성 시 자동 표시)을 중첩 카드 없는 5행 가로 믹서(상태 배지 · 얇은 슬라이더 · 50/80/100 프리셋 · 음소거 아이콘)로 조절하고 WirePlumber 설정과 동기화
  * `Line-In`이 구성된 환경에서는 디지털 음원 재생 시작 시 Bitperfect 클럭 전환을 위해 자동으로 일시중지하고, 디지털 재생 종료 후 유휴 5초 뒤에 자동 복구
* **출력 장치(Sink) & Bitperfect / 스트림 모니터**:
  * 다중 오디오 출력 싱크 실시간 전환 (`Mono` 활성화 시 경유 상태 표시 및 출력 장치 전환 시에도 체인 유지)
  * **Bitperfect 지원 클럭**: 현재 DAC의 실제 출력 비트 해상도(bit) 배지 표시 및 지원 클럭 목록 중 재생 중인 클럭 하이라이트 (`Mono` 활성 시 DSP 경유 상태 안내)
  * **현재 오디오 스트림**: 재생 중인 각 입력 스트림의 원본 포맷(비트 깊이 · 샘플레이트) 개별 표시

### 2. ▶️ 유튜브 음악 (`youtube`)
* **`yt-dlp` + `mpv` 오디오 전용 스트리밍**: 영상 디코딩 없이 최고 음질 오디오 스트림(`-f bestaudio/ba`)만 서버 스피커로 재생
* **스마트 검색 & 직접 재생**: 키워드 검색 또는 YouTube URL/영상 ID 입력으로 즉시 재생
* **재생 제어 및 보관함**: 타임바 탐색(Seek), 일시정지/중지, 플레이어 볼륨 조절, 최근 재생 기록(최대 30곡) 및 즐겨찾기 관리
* **엔진 업데이트**: `yt-dlp` 버전 조회 및 원클릭 최신 버전 업그레이드 (`yt-dlp -U`)

### 3. 📻 라디오 (`radio`)
* **국내 주요 15개 인터넷 라디오 채널 지원**:
  * **KBS**: 1FM(클래식FM), 2FM(쿨FM), 제1라디오, 제2라디오(해피FM)
  * **MBC**: FM4U, 표준FM, 올댓뮤직
  * **SBS**: 파워FM, 러브FM, 고릴라디오M
  * **CBS / EBS / 기타**: CBS 음악FM, CBS 표준FM, EBS FM, TBS FM, TBN 한국교통방송
* **동적 스트림 주소 해석**: KBS·MBC·SBS 공식 API에서 실시간 스트림(`.m3u8`) 주소를 직접 획득해 `mpv`로 재생

### 4. 📶 블루투스 (`bluetooth`) *(선택 기능)*
* **컨트롤러 자동 복구 & 120초 페어링 보안**: 페어링 검색 허용 시 `Discoverable`과 `Pairable`을 120초 타이머로 동시에 열어 외부 기기 연결 후 자동으로 닫히며, 컨트롤러 전원이 꺼져 있으면 자동으로 활성화
* **헤드리스 A2DP Sink 자동 구성 & 주변 기기 스캔**: PipeWire 환경에서 로그인 세션 없이도 `Audio Sink` 프로필이 활성화되며, 대시보드에서 직접 주변 블루투스 기기를 검색하고 페어링·신뢰(`trust`)·연결 실행
* **실시간 자동 동기화 & 등록 기기 관리**: 블루투스 탭이 열려 있는 동안 3초 주기로 기기 목록과 실제 연결 상태(BlueALSA PCM 또는 PipeWire 네이티브 블루투스 오디오 노드 기준)를 자동 동기화하며 연결·해제·기기 삭제 지원
* **미지원 기기 탭 비활성화**: 블루투스 어댑터가 없는 시스템에서는 UI 레이아웃을 유지하기 위해 탭을 숨기지 않고 선택만 비활성화 처리

### 5. 💾 로컬 음악 (`local`)
* **USB 마운트 & 안전 제거**: `udev` 환경에서는 USB 저장장치 연결 시 자동 마운트되며, 미마운트 장치 수동 마운트 및 안전 제거(Unmount) 지원
* **폴더 브라우저 & 다중·재귀 선택**: 마운트된 USB 폴더를 탐색하며 개별/다중 파일 선택 또는 하위 폴더를 포함한 폴더 단위 재귀 재생·재생목록 추가 지원 (`FLAC`, `WAV`, `MP3`, `M4A`, `AAC`, `OGG`, `OPUS`, `DSF` 등)
* **재생목록 및 트랜스포트**: 현재 재생목록 관리(트랙 이동·개별 삭제·초기화), 이전/다음 곡, 셔플, 반복(`끄기`/`전체`/`1곡`), 타임바 탐색(Seek) 및 오디오 제어 탭과 크로스페이드 연동

### 6. 🧩 시스템 서비스 (`services`)
* **SSH 원격 접속 관리 (시스템 계정 인증)**: 상단 토글 스위치 클릭 시 대시보드 실행 리눅스 계정의 비밀번호 검증(`sudo -k -S true`)을 거쳐 `sshd` 서비스 제어
* **MCP 서버 (Streamable HTTP)**: 대시보드 관리자 세션으로 On/Off·포트 변경(`1024~65535`, 기본 `8100`)·**선택적 Bearer 토큰 인증(기본값: 꺼짐)** 및 토큰 복사/재발급 제어 (최초 설치 기본값: `OFF`)
* **Wi-Fi 무선 네트워크 관리**: Wi-Fi 하드웨어가 감지된 기기에서 자동 표시되며 On/Off 제어, 현재 연결 SSID·신호 세기 확인, 주변 Wi-Fi 스캔 및 접속, 숨겨진 SSID 직접 연결, 연결 해제·저장된 네트워크 삭제 지원 (`dedicated` 모드 전용, 미지원 기기에서는 자동 숨김)
* 주요 오디오·스트리밍 데몬(총 13개) 상태 모니터링 및 원클릭 **시작 / 중지 / 재시작** (`openrc-user` 우선, `/etc/init.d/` 시스템 서비스 자동 폴백):
  * 필수 서비스: `shairport-sync` (AirPlay 1), `pipewire`, `wireplumber`
  * 선택 서비스(설치·구성된 기기에서만 자동 표시): `gmediarender`, `upmpdcli`, `mpd`, `pipewire-pulse`, `mono-audio`, `pipewire_patchbay`, `bluealsa-pipewire`, `bluealsa`, `bt-agent`, `bluetooth`

### 7. 💻 시스템 정보 (`system`)
* **관리 메뉴 잠금 보호 (기본 암호: `0000`)**: `시스템 서비스`, `시스템 정보`, 상단 **호스트 이름 변경**, **전원 관리** 진입 시 대시보드 관리자 암호 인증을 거치며(세션 30분 유지), `시스템 정보`의 `관리자 암호 관리` 카드에서 암호 변경·즉시 잠금 가능
* CPU 사용률, CPU 온도, RAM·디스크 사용량, 가동 시간(Uptime), 운영체제, 네트워크 IP 주소(`IP:포트`), 프로그램 버전 실시간 표시
* **호스트 이름(또는 기기 이름) 및 아이콘 변경 (상단 헤더 편집 버튼)**: 대시보드 관리자 인증 상태에서 상단 이름 옆 연필 아이콘으로 이름과 대시보드 아이콘(12종 프리셋 또는 커스텀 PNG 이미지 업로드)을 변경할 수 있으며, 좌측 상단과 브라우저 탭 파비콘에 함께 반영 (`dedicated` 모드에서는 OS 호스트명과 `AirPlay`·`DLNA`·블루투스에 반영되며, `shared` 모드에서는 OS 호스트명을 유지한 채 대시보드 헤더 및 오디오 노출 이름만 변경 가능)
* **오디오 출력 및 전환 설정 (2열)**: `Mono` 다운믹스와 새 입력 `자동 전환`(2초 크로스페이드, 기본값 `ON`)을 한 줄에서 ON/OFF 제어
* **프로그램 업데이트 (GitHub Releases)**: `시스템 및 패키지 업데이트 관리` 위 카드에서 최신 릴리즈 버전과 릴리즈 노트를 확인(성공 결과 15분 캐시 및 수동 확인 지원)하고, `SHA256SUMS.txt` 무결성 검증 후 `sudo` 없이 실행 파일을 원자적으로 교체·자동 재시작할 수 있습니다 (`dedicated` / `shared` 모드 모두 지원; 루트 헬퍼·`sudoers`·OpenRC 스크립트가 변경된 릴리즈는 `install.sh` 재실행 필요)
* **시스템 및 패키지 업데이트 관리 (`apk`)**: 저장소 인덱스 확인(`apk update`), **업그레이드 (`apk upgrade`)**, 완료 시 패키지 캐시 정리(`apk cache clean`), 커널 업데이트 후 재부팅 필요 감지 배너 및 실시간 WebSocket 터미널 콘솔을 제공 *(메이저 버전 전환 시에는 SSH에서 `apk upgrade --available` 직접 실행 권장)*
* **웹 대시보드 포트 변경**: `시스템 정보` 탭의 네트워크 IP 영역 아래에서 웹 대시보드 포트(`1024~65535`)를 관리자 인증 후 변경 가능하며, 충돌 검사·`~/.config/music-dashboard/web.env` 영구 저장·OpenRC 서비스 자동 재시작 후 약 2초 뒤 새 주소로 자동 이동
* **테마 전환 & 헤더 바로가기**: 웜 크림(라이트) / 웜 에스프레소(다크) + 플랫 레드 포인트 테마를 지원하며, 상단 좌측 음표 아이콘 클릭 시 `오디오 제어` 첫 화면으로 이동하고 상단 우측 전원 버튼 왼쪽 아이콘으로 `시스템 설정`(기본) → `라이트` → `다크` 테마를 원클릭 전환 가능
* **Developer & 오픈소스 라이선스 고지**: 개발자 정보와 사용된 외부 라이브러리 및 시스템 도구의 라이선스 요약·전문 보기(`THIRD_PARTY_LICENSES.md`) 제공
* **운영 모드 분리 (`dedicated` / `shared`)**:
  * **`dedicated` (기본값)**: 전용 오디오 기기용으로 전원·호스트 이름·SSH·APK 업데이트·USB 마운트·시스템 서비스 제어를 모두 제공합니다.
  * **`shared` (공용 서버 모드)**: 다른 서비스와 공존하는 서버용으로 호스트 전역 제어 API(`403`) 및 UI 버튼을 자동 비활성화하고 상단 `공용 모드` 배지와 잠금 안내를 표시하며, 대시보드 기기 표시 이름(`AirPlay`·`DLNA`·`Bluetooth` 연동) 및 아이콘 변경은 지원합니다.
* **전원 관리**: 상단 전원 버튼으로 관리자 인증 후 시스템 재부팅 및 안전 종료 지원 (`dedicated` 모드)

---

## 🤖 Streamable HTTP MCP 서버

표준 **Streamable HTTP** 전용 MCP 서버가 내장되어 있어, Claude Desktop, Cursor, Gemini CLI 등 MCP 지원 AI 에이전트에서 음악 서버를 직접 제어할 수 있습니다. (보안을 위해 최초 설치 시 `OFF` 상태이며, `시스템 서비스` 탭에서 대시보드 관리자 인증 후 켜거나 포트·토큰 인증을 설정할 수 있습니다.)

* **엔드포인트**:
  * **Streamable HTTP**: 전용 포트 `http://<서버_IP>:<MCP_PORT>/mcp` (기본 포트 `8100`, `POST`, `GET`, `DELETE`, `Mcp-Session-Id` 지원)
  * **서버 정보 조회**: `GET /api/mcp/info`
* **제공 기능**:
  * **도구 (`tools`, 총 34개)**: 오디오(`audio_*`, `media_transport_control`, `audio_set_mono`, `audio_set_auto_switch` 포함), 유튜브(`youtube_*`), 라디오(`radio_*`), 블루투스(`bluetooth_*`), 로컬 음악(`local_*`), 서비스(`services_*`), 시스템(`system_get_info`) 제어 및 조회 (`ToolAnnotations` 메타데이터 포함)
  * **리소스 (`resources`, 2개)**: `musicbox://status/overview`, `musicbox://radio/channels`
  * **프롬프트 (`prompts`, 2개)**: `dj_assistant`, `system_health_check`

#### 클라이언트 연결 설정 예시
```json
{
  "mcpServers": {
    "musicbox": {
      "url": "http://<서버_IP>:8100/mcp"
    }
  }
}
```
*(포트는 `시스템 서비스` 탭의 `MCP 서버 (Streamable HTTP)` 카드에서 변경 가능)*

---

## 🚀 설치 및 실행

### 사전 요구사항
* **운영체제**: Alpine Linux (OpenRC + `openrc-user`, `x86_64` / `aarch64`)
  *(Windows/macOS 개발 환경에서는 UI·API 확인용 `--mock` 모드로 동작하며 실제 오디오/시스템 제어는 수행되지 않습니다.)*
* **필수 기본 패키지**: `sudo`, `dbus`, `pipewire`, `pipewire-pulse`, `wireplumber`, `pactl`, `wpctl`, `pw-record`, `pw-link`
* **선택 스트리밍 백엔드** (`시스템 서비스` 탭 연동 시): `shairport-sync` (AirPlay 1), `gmediarender` 또는 `upmpdcli`+`mpd`, PipeWire 네이티브 블루투스 또는 BlueALSA(`bluealsa`, `bt-agent`)

> [!NOTE]
> `install.sh`는 위 기본 오디오 환경(`PipeWire` / `WirePlumber`)과 선택 OpenRC 스트리밍·DSP 백엔드(`shairport-sync`, `gmediarender`, `upmpdcli`/`mpd`, 블루투스, `mono-audio`, `pipewire_patchbay` 등)를 **자동 설치하지 않습니다.** 필요한 서비스는 사전에 설치·구성해 두어야 하며, 설치되지 않은 선택 서비스는 UI에서 자동으로 숨기거나 비활성화됩니다.

### 1. 자동 설치 (권장)

```sh
git clone https://github.com/zejykim/music-dashboard-alpine.git ~/music-dashboard-alpine
cd ~/music-dashboard-alpine
chmod +x install.sh
./install.sh                  # 전용 기기(dedicated) 또는 대화형 모드 선택
# 또는 공용 서버 모드 비대화형 설치:
./install.sh --mode shared
```

`install.sh`는 다음 5단계를 순서대로 구성합니다:
1. 서버 운영 모드(`dedicated` / `shared`) 및 백엔드 포트(`APP_PORT`, 기본 `8000`) 충돌 확인
2. 필수 도구(`mpv`, `curl`, `findmnt`) 확인·설치, `/srv/music-dashboard`(`--install-dir`로 변경 가능)에 Go 정적 바이너리 배치(사전 빌드 `dist/` 또는 Go 툴체인 빌드), 기존 `data/*` 비파괴 자동 이관, `server_mode.json`·`web.env` 저장 및 `yt-dlp` 설치(기존 바이너리 → `apk add yt-dlp` → `python3` 사전 컴파일 zipapp 래퍼 순)
3. (`dedicated` 모드) `/etc/sudoers.d/010_music_dashboard` 및 루트 헬퍼(`/usr/local/sbin/music-dashboard-{set-hostname,usb-mount,wifi,apk}`), USB 자동 마운트 `udev` 규칙 등록 / (`shared` 모드) `/usr/local/sbin/music-dashboard-set-device-name` 실행만 허용하는 최소 권한 `sudoers` 등록
4. OpenRC 사용자 서비스(`~/.config/rc/init.d/music-dashboard`), `51-bluez-receiver.conf`(BlueALSA 미사용 `dedicated` 환경), 부팅 시 무로그인 자동 기동(`/etc/init.d/user.<user>`) 등록 및 시작
5. 설치 완료 및 접속 주소(`http://<서버_IP>:<APP_PORT>`) 안내

> **업그레이드 안내**: 일반 버전 업그레이드는 `시스템 정보` → `프로그램 업데이트`에서 원클릭으로 진행할 수 있으며, 루트 헬퍼·`sudoers`·OpenRC 스크립트가 변경되는 경우에는 `git pull && ./install.sh`를 다시 실행하면 기존 설정(`~/.config/music-dashboard/`, `web.env` 포트 포함)과 재생 기록(`/srv/music-dashboard/data/`)을 유지한 채 교체·재시작됩니다.

### 2. 소스에서 빌드 및 수동 실행

```sh
# Linux 정적 바이너리 빌드 (amd64 / arm64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o music-dashboard ./cmd/music-dashboard

# 실행 (개발 검증 시 --mock 추가 가능)
./music-dashboard --host 0.0.0.0 --port 8000
```

주요 CLI 플래그: `--host`, `--port`, `--static-dir`, `--config-dir`, `--data-dir`, `--mock`

### 3. 제거 (Uninstall)

설치된 OpenRC 사용자 서비스, WirePlumber 설정, `dedicated` 모드 시스템 구성(`sudoers`, `udev`, 루트 헬퍼)을 안전하게 제거하려면 `uninstall.sh`를 실행합니다. (공용 OS 패키지 `mpv`, `curl`, `sudo`, `dbus`, `openrc-user`는 유지됩니다.)

```sh
chmod +x /srv/music-dashboard/uninstall.sh
/srv/music-dashboard/uninstall.sh                                     # 대화형 제거 (설정·yt-dlp 보존 여부 확인)
/srv/music-dashboard/uninstall.sh -y --purge-config --remove-ytdlp    # 설정·데이터·yt-dlp까지 일괄 제거
```

---

## ⚙️ 설치 및 실행 환경변수 옵션

비대화형 실행이나 기본값 오버라이드가 필요할 때 다음 환경변수를 사용할 수 있습니다.

| 변수명 | 기본값 | 적용 대상 | 설명 |
| :--- | :--- | :--- | :--- |
| `SERVER_MODE` | `dedicated` | `install.sh` | 설치 시 서버 운영 모드 (`dedicated` / `shared`) |
| `INSTALL_DIR` | `/srv/music-dashboard` | `install.sh`, `uninstall.sh` | 바이너리 및 런타임 `data/` 설치 경로 (`--install-dir` 옵션 동일) |
| `APP_PORT` | `8000` | `install.sh` | 백엔드 리슨 포트 |
| `MUSIC_DASHBOARD_MODE` | `dedicated` | `music-dashboard` | 런타임 서버 모드 오버라이드 (`env > server_mode.json > dedicated`) |
| `MUSIC_DASHBOARD_UPDATE_REPO` | `zejykim/music-dashboard-alpine` | `music-dashboard` | 프로그램 셀프 업데이트 대상 GitHub 저장소 오버라이드 |
| `MUSIC_DASHBOARD_MPD_ADDR` | `127.0.0.1:6600` | `music-dashboard` | `upmpdcli` 연동 MPD TCP 주소 오버라이드 |

---

## 📄 관련 문서 및 라이선스

* 변경 이력: [CHANGELOG.md](CHANGELOG.md)
* 개발자·유지보수 컨텍스트: [AGENTS.md](AGENTS.md)
* 프로젝트 라이선스: [GNU AGPL-3.0](LICENSE)
* 외부 오픈소스 라이선스 고지: [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)
* 유튜브 및 인터넷 라디오 스트림 재생 기능은 개인·비상업적 용도를 전제로 하며, 각 플랫폼 및 방송사의 이용약관을 준수해야 합니다.
