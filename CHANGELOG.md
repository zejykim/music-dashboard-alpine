# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [2.4.1] - 2026-12-30

### Fixed
- **브라우저 탭 파비콘 색상 테마 자동 연동**: 기존 보라–인디고 그라데이션 하드코딩을 제거하고 현재 라이트/다크 테마의 플랫 레드 포인트 색상(`#D92638` / `#E12D39`)과 실시간으로 연동되도록 수정했습니다. (커스텀 PNG 아이콘 업로드 시에는 기존과 동일하게 PNG가 우선 표시됩니다.)
- **셀프 업데이트·포트 변경 시 서비스 `stopped` 상태 고착 수정**: `rc-service --user music-dashboard restart`가 부모 프로세스의 파이프 종료(`SIGPIPE`)나 컨텍스트 취소에 영향을 받지 않도록 분리 실행해 업데이트·포트 변경 후에도 대시보드 서비스가 정상적으로 재시작됩니다.

## [2.4.0] - 2026-12-29

### Added
- **선택적 `safe-upgrade` 연동 및 저용량 디스크 가이드**: `/usr/local/bin/safe-upgrade`가 설치된 환경에서 웹 UI 업그레이드 시 자동으로 사용하도록 `music-dashboard-apk` 분기를 추가하고 `docs/safe-upgrade-low-disk.md` 가이드를 제공합니다.

### Changed
- **웜 크림(라이트) / 웜 에스프레소(다크) + 플랫 레드 포인트 테마 적용**: 기존 쿨 슬레이트·퍼플 중심 UI를 라이트/다크 모두 따뜻한 뉴트럴 배경과 그림자를 제거한 플랫 레드 포인트 버튼·활성 탭·슬라이더 스타일로 통일했습니다.
- **오디오 제어 탭 입력 소스 믹서 개편**: 입력 소스 볼륨 제어 영역을 중첩 카드 대신 헤어라인 구분선으로 정리된 컴팩트 5행 가로 믹서(이름·상태 배지, 얇은 슬라이더, 퍼센트·프리셋·음소거 아이콘)로 변경했습니다.
- **Alpine `apk` 업그레이드 UI·인터페이스 단순화**: 일상 사용 빈도가 낮은 `전체 업그레이드` 버튼을 제거하고 `업그레이드` 단일 버튼(`apk upgrade`)으로 통합했습니다.
  - WebSocket 업데이트 러너(`/api/updates/ws/run`)에서 `apk_dist_upgrade` 액션을 제거했습니다.
  - `GET /api/updates/status` 응답에서 `safe_upgrade_count`, `dist_upgrade_count`, 항목별 `kept_back` 필드를 제거했습니다.
  - `music-dashboard-apk` 루트 헬퍼 및 `sudoers` 허용 서브커맨드를 `update`, `upgrade`, `clean` 3종으로 축소했습니다 *(기존 설치 기기는 `install.sh` 재실행 권장)*.

### Fixed
- **Alpine 최소 설치 환경 `/etc/default` 부재 설치 오류 수정**: USB 마운트 설정 파일 경로를 `/etc/conf.d/music-dashboard-usb`로 이전하고 `/usr/local/sbin`·`/etc/conf.d` 디렉터리 생성을 보장하도록 `install.sh`를 수정했으며, 기존 `/etc/default/music-dashboard-usb` 설치 기기 호환 폴백 및 재설치·제거 시 정리를 추가했습니다.

## [2.3.0] - 2026-12-26

### Added
- **Alpine Linux (OpenRC / `openrc-user`) 경량 에디션 최초 릴리즈**: 메인 프로젝트(`music-dashboard` v2.3.0)와 버전을 동기화하여 단일 정적 Go 바이너리(`linux/amd64`, `linux/arm64`) 기반 웹 관리 대시보드를 Alpine Linux 환경에 맞게 제공합니다.
- **7개 탭 웹 관리 콘솔**: 오디오 제어(`Mono`, 2초 크로스페이드 자동 전환, 통합 재생 컨트롤, 입력 소스별 볼륨, Bitperfect/스트림 모니터), 유튜브 음악(`yt-dlp` + `mpv`), 한국 인터넷 라디오 15채널, 블루투스(선택 기능), 로컬 USB 음악, OpenRC 시스템 서비스, 시스템 정보(관리자 잠금, 아이콘·기기명 변경, 웹 포트 변경, 테마 전환, 라이선스 고지).
- **OpenRC 서비스 제어 (`openrc-user` 우선 + 시스템 폴백)**: 총 13개 오디오·스트리밍 서비스(`shairport-sync`, `pipewire`, `wireplumber`, 선택적 `gmediarender`·`upmpdcli`·`mpd`·`pipewire-pulse`·`mono-audio`·`pipewire_patchbay`·`bluealsa-pipewire`·`bluealsa`·`bt-agent`·`bluetooth`) 상태 조회 및 시작/중지/재시작을 지원합니다.
- **`apk` 패키지 업데이트 콘솔 및 최소 권한 헬퍼**: 실시간 WebSocket 터미널 콘솔로 저장소 확인, 일반/전체 업그레이드, 캐시 정리, 커널 변경 시 재부팅 필요 감지를 제공하며, 고정 서브커맨드 4종(`update`, `upgrade`, `dist-upgrade`, `clean`)만 허용하는 전용 루트 헬퍼(`/usr/local/sbin/music-dashboard-apk`)로 권한을 제한합니다.
- **GitHub Releases 원클릭 셀프 업데이트**: `zejykim/music-dashboard-alpine` 릴리즈 버전·노트 확인, `SHA256SUMS.txt` 무결성 검증, `sudo` 없는 원자적 바이너리 교체 및 자동 재시작을 지원합니다 (`GET /api/updates/app`, `POST /api/updates/app/apply`).
- **Streamable HTTP MCP 서버 (34개 도구)**: 전용 포트(`/mcp`, 기본 `8100`, 최초 설치 시 `OFF`)에서 오디오·유튜브·라디오·블루투스·로컬 음악·서비스·시스템 제어 도구 34종, 리소스 2종, 프롬프트 2종과 `Origin` 검증 및 선택적 Bearer 토큰 인증을 제공합니다.
- **운영 모드 분리 (`dedicated` / `shared`) 및 POSIX 설치·제거 스크립트**: 전용 기기와 공용 서버 모드를 분리해 호스트 전역 제어 API(`403`)와 `sudoers` 권한을 최소화하며, BusyBox/POSIX `sh` 호환 `install.sh`·`uninstall.sh`를 제공합니다.

### Changed
- **최소 설치 정책에 따른 구성 경량화 (`music-dashboard` v2.3.0 대비)**: Nginx 리버스 프록시(`setup-nginx.sh`, `nginx/`), 실시간 볼륨 노멀라이저(`normalizer-audio`, `swh-plugins`), AirPlay 2용 `nqptp`(AirPlay 1 기준으로 운영), `midi-dashboard`(`mt32-pipewire`) 자동 바로가기 및 연동 기능을 제거했습니다.
- **Alpine Linux 시스템 인터페이스 전환**: 서비스 관리를 `systemd`에서 OpenRC(`openrc-user`)로, 패키지 관리를 `apt`에서 `apk`로, D-Bus 상태 조회를 `busctl`에서 `dbus-send`로 전환했습니다.
