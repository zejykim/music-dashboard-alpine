#!/bin/sh
# ==============================================================================
# Music Server Web GUI Dashboard Auto Installer (Alpine Linux / OpenRC Edition)
# (Go Static Binary, minimal install: no Nginx, no nqptp, no normalizer)
# ==============================================================================

set -eu
export PATH="$HOME/.local/bin:/usr/local/bin:$PATH:/usr/sbin:/sbin"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
CURRENT_USER="$(id -un)"
SERVER_MODE="${SERVER_MODE:-}"
INSTALL_DIR="${INSTALL_DIR:-/srv/music-dashboard}"
APP_PORT="${APP_PORT:-}"

while [ $# -gt 0 ]; do
    case "$1" in
        --mode)
            if [ -z "${2:-}" ]; then
                echo "❌ --mode 옵션에는 dedicated 또는 shared 값이 필요합니다." >&2
                exit 1
            fi
            SERVER_MODE="$2"
            shift 2
            ;;
        --mode=*)
            SERVER_MODE="${1#*=}"
            shift
            ;;
        --install-dir)
            if [ -z "${2:-}" ]; then
                echo "❌ --install-dir 옵션에는 설치 경로가 필요합니다." >&2
                exit 1
            fi
            INSTALL_DIR="$2"
            shift 2
            ;;
        --install-dir=*)
            INSTALL_DIR="${1#*=}"
            shift
            ;;
        -h|--help)
            cat <<'USAGE'
사용법: ./install.sh [--mode dedicated|shared] [--install-dir <경로>]

옵션:
  --mode dedicated      전용 오디오 기기 모드 (기본값: 전원/호스트명/SSH/APK/USB 마운트/시스템 서비스 제어 포함)
  --mode shared         공용 서버 모드 (유저 공간 서비스/오디오·미디어 제어만 허용, 호스트 전역 제어 비활성화)
  --install-dir <경로>  실행 파일 및 런타임 데이터 설치 경로 (기본값: /srv/music-dashboard)
USAGE
            exit 0
            ;;
        *)
            echo "❌ 알 수 없는 옵션: $1" >&2
            exit 1
            ;;
    esac
done

INSTALL_DIR="${INSTALL_DIR%/}"
if [ -z "$INSTALL_DIR" ]; then
    echo "❌ 유효하지 않은 --install-dir 값입니다 (루트 '/' 또는 빈 경로 불가)." >&2
    exit 1
fi

OPENRC_USER_DIR="$HOME/.config/rc/init.d"
PREV_DIR=""
if [ -f "$OPENRC_USER_DIR/music-dashboard" ]; then
    PREV_DIR="$(awk -F= '/^directory=/{val=substr($0, index($0,$2)); gsub(/["'\'']/, "", val); print val; exit}' "$OPENRC_USER_DIR/music-dashboard" 2>/dev/null | sed 's:/*$::' || true)"
fi

if [ -z "$SERVER_MODE" ] && [ -t 0 ]; then
    echo "🖥️  서버 운영 모드를 선택하세요:"
    echo "   1) dedicated — 전용 오디오 기기 모드 (전원/호스트명/SSH/APK 업데이트/USB 마운트 포함) [기본값]"
    echo "   2) shared    — 공용 서버 모드 (다른 서비스와 공존, 호스트 전역 제어 비활성화)"
    printf "   선택 [1/2, 기본값: 1]: "
    read -r INPUT_MODE || INPUT_MODE=""
    case "${INPUT_MODE:-1}" in
        2|shared) SERVER_MODE="shared" ;;
        *) SERVER_MODE="dedicated" ;;
    esac
fi
SERVER_MODE="${SERVER_MODE:-dedicated}"

if [ "$SERVER_MODE" != "dedicated" ] && [ "$SERVER_MODE" != "shared" ]; then
    echo "❌ 지원하지 않는 SERVER_MODE 값입니다: $SERVER_MODE (dedicated 또는 shared만 가능)" >&2
    exit 1
fi

APP_CONF_DIR="$HOME/.config/music-dashboard"
DEFAULT_APP_PORT="8000"
if [ -f "${APP_CONF_DIR}/web.env" ]; then
    SAVED_PORT="$(awk -F= '/^[[:space:]]*(export[[:space:]]+)?APP_PORT=/{val=substr($0, index($0,$2)); gsub(/["'\''[:space:]]/, "", val); print val; exit}' "${APP_CONF_DIR}/web.env" 2>/dev/null || true)"
    if [ -n "$SAVED_PORT" ] && [ "$SAVED_PORT" -ge 1024 ] 2>/dev/null && [ "$SAVED_PORT" -le 65535 ] 2>/dev/null; then
        DEFAULT_APP_PORT="$SAVED_PORT"
    fi
fi

if [ -z "$APP_PORT" ] && [ -t 0 ]; then
    printf "🔌 대시보드 백엔드 포트를 입력하세요 [기본값: %s]: " "$DEFAULT_APP_PORT"
    read -r INPUT_PORT || INPUT_PORT=""
    APP_PORT="${INPUT_PORT:-$DEFAULT_APP_PORT}"
fi
APP_PORT="${APP_PORT:-$DEFAULT_APP_PORT}"

check_port_conflict() {
    p="$1"
    if command -v ss >/dev/null 2>&1; then
        sudo ss -tlnp 2>/dev/null | grep -E ":${p}([^0-9]|$)" | grep -v "music-dashboard" || true
    elif command -v netstat >/dev/null 2>&1; then
        sudo netstat -tlnp 2>/dev/null | grep -E ":${p}([^0-9]|$)" | grep -v "music-dashboard" || true
    fi
}

if command -v sudo >/dev/null 2>&1; then
    while true; do
        PORT_CONFLICT="$(check_port_conflict "$APP_PORT")"
        if [ -z "$PORT_CONFLICT" ]; then
            break
        fi
        echo "⚠️  포트 ${APP_PORT}번이 이미 다른 서비스에서 사용 중입니다:"
        echo "$PORT_CONFLICT"
        if [ -t 0 ]; then
            printf "   다른 백엔드 포트를 입력하세요 [예: 18000]: "
            read -r NEW_PORT || NEW_PORT=""
            APP_PORT="${NEW_PORT:-18000}"
        else
            echo "   비대화형 모드: 대체 포트 18000으로 자동 변경합니다."
            APP_PORT="18000"
            break
        fi
    done
fi

echo "🎵 [1/5] 필요한 Alpine 패키지 확인 중 (mpv, curl, sudo, dbus, openrc-user)..."
MISSING_PKGS=""
command -v mpv >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS mpv"
command -v curl >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS curl"
command -v sudo >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS sudo"
command -v dbus-send >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS dbus"
if [ ! -e /etc/init.d/user ]; then
    MISSING_PKGS="$MISSING_PKGS openrc-user"
fi
if [ "$SERVER_MODE" = "dedicated" ]; then
    command -v lsblk >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS lsblk"
    command -v findmnt >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS findmnt"
    command -v blkid >/dev/null 2>&1 || MISSING_PKGS="$MISSING_PKGS blkid"
fi

if [ -n "$MISSING_PKGS" ]; then
    echo "   누락된 패키지 설치:$MISSING_PKGS"
    if command -v sudo >/dev/null 2>&1; then
        # shellcheck disable=SC2086
        sudo apk add --no-cache $MISSING_PKGS
    else
        echo "⚠️  sudo가 없어 자동 설치를 건너뜁니다. root로 'apk add --no-cache$MISSING_PKGS'를 먼저 실행하세요." >&2
    fi
else
    echo "   필수 패키지가 이미 설치되어 있습니다."
fi

echo "⚙️  [2/5] Go 정적 바이너리 배치 및 yt-dlp 설치 중 (모드: ${SERVER_MODE})..."
ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
    x86_64|amd64) GO_ARCH="amd64" ;;
    aarch64|arm64) GO_ARCH="arm64" ;;
    *)
        echo "❌ 지원하지 않는 아키텍처입니다: $ARCH_RAW (x86_64 또는 aarch64만 지원)" >&2
        exit 1
        ;;
esac

cd "$SCRIPT_DIR"
if [ -d "$INSTALL_DIR" ] && [ -w "$INSTALL_DIR" ]; then
    mkdir -p "$INSTALL_DIR/data"
elif [ -w "$(dirname "$INSTALL_DIR")" ]; then
    mkdir -p "$INSTALL_DIR" "$INSTALL_DIR/data"
else
    if ! sudo install -d -o "$CURRENT_USER" -g "$CURRENT_USER" "$INSTALL_DIR" "$INSTALL_DIR/data"; then
        echo "❌ 설치 디렉터리($INSTALL_DIR)를 생성할 수 없습니다 (sudo 권한 없음)." >&2
        echo "   권한이 없는 환경에서는 --install-dir \"\$HOME/.local/share/music-dashboard\" 옵션을 사용하세요." >&2
        exit 1
    fi
fi
if [ ! -w "$INSTALL_DIR" ] || [ ! -w "$INSTALL_DIR/data" ]; then
    if ! sudo chown "$CURRENT_USER:$CURRENT_USER" "$INSTALL_DIR" "$INSTALL_DIR/data"; then
        echo "❌ 설치 디렉터리($INSTALL_DIR)에 쓰기 권한이 없습니다." >&2
        exit 1
    fi
fi

BUNDLED_BIN="$SCRIPT_DIR/dist/music-dashboard-linux-${GO_ARCH}"
SRC_BIN="$SCRIPT_DIR/music-dashboard"
TARGET_BIN="$INSTALL_DIR/music-dashboard"
if [ -f "$BUNDLED_BIN" ]; then
    STAGE_BIN="$(mktemp "${INSTALL_DIR}/.music-dashboard.bin.XXXXXX")"
    install -m 0755 "$BUNDLED_BIN" "$STAGE_BIN"
    mv -f "$STAGE_BIN" "$TARGET_BIN"
elif command -v go >/dev/null 2>&1 && [ -f "$SCRIPT_DIR/go.mod" ]; then
    echo "   Go 툴체인으로 정적 바이너리를 빌드합니다 (GOOS=linux GOARCH=${GO_ARCH})..."
    STAGE_BIN="$(mktemp "${INSTALL_DIR}/.music-dashboard.build.XXXXXX")"
    CGO_ENABLED=0 GOOS=linux GOARCH="$GO_ARCH" go build -trimpath -ldflags="-s -w" -o "$STAGE_BIN" ./cmd/music-dashboard
    chmod 0755 "$STAGE_BIN"
    mv -f "$STAGE_BIN" "$TARGET_BIN"
elif [ -x "$SRC_BIN" ] && [ "$SCRIPT_DIR" != "$INSTALL_DIR" ]; then
    STAGE_BIN="$(mktemp "${INSTALL_DIR}/.music-dashboard.bin.XXXXXX")"
    install -m 0755 "$SRC_BIN" "$STAGE_BIN"
    mv -f "$STAGE_BIN" "$TARGET_BIN"
elif [ -x "$TARGET_BIN" ]; then
    echo "   기존 실행 파일($TARGET_BIN)을 사용합니다."
else
    echo "❌ 실행 가능한 music-dashboard 바이너리를 찾을 수 없습니다." >&2
    echo "   dist/music-dashboard-linux-${GO_ARCH} 또는 Go 1.24+ 환경이 필요합니다." >&2
    exit 1
fi

if [ "$SCRIPT_DIR" != "$INSTALL_DIR" ]; then
    if [ -f "$SCRIPT_DIR/uninstall.sh" ]; then
        install -m 0755 "$SCRIPT_DIR/uninstall.sh" "$INSTALL_DIR/uninstall.sh"
    fi
    if [ -d "$SCRIPT_DIR/init.d" ]; then
        mkdir -p "$INSTALL_DIR/init.d"
        cp -a "$SCRIPT_DIR/init.d/." "$INSTALL_DIR/init.d/"
    fi
fi

migrate_data_dir() {
    src_data="$1"
    [ -d "$src_data" ] || return 0
    for item in "$src_data"/*; do
        [ -f "$item" ] || continue
        base="$(basename "$item")"
        if [ ! -e "$INSTALL_DIR/data/$base" ]; then
            cp -p "$item" "$INSTALL_DIR/data/$base"
            echo "   기존 데이터 이관: $item -> $INSTALL_DIR/data/$base"
        fi
    done
}
if [ -n "$PREV_DIR" ] && [ "$PREV_DIR" != "$INSTALL_DIR" ]; then
    migrate_data_dir "$PREV_DIR/data"
fi
if [ "$SCRIPT_DIR" != "$INSTALL_DIR" ]; then
    migrate_data_dir "$SCRIPT_DIR/data"
fi

# 서버 모드 및 포트 설정 저장
mkdir -p "$APP_CONF_DIR"
MODE_TMP="$(mktemp "${APP_CONF_DIR}/server_mode.json.XXXXXX")"
printf '{\n  "mode": "%s"\n}\n' "$SERVER_MODE" > "$MODE_TMP"
chmod 0600 "$MODE_TMP"
mv "$MODE_TMP" "${APP_CONF_DIR}/server_mode.json"

WEB_ENV_TMP="$(mktemp "${APP_CONF_DIR}/web.env.XXXXXX")"
printf 'APP_PORT=%s\n' "$APP_PORT" > "$WEB_ENV_TMP"
chmod 0600 "$WEB_ENV_TMP"
mv "$WEB_ENV_TMP" "${APP_CONF_DIR}/web.env"

# yt-dlp 설치 (Alpine musl 환경: 네이티브 apk 패키지 우선, 미설치 시 python3 공식 zipapp 래퍼 폴백)
LOCAL_BIN_DIR="$HOME/.local/bin"
mkdir -p "$LOCAL_BIN_DIR"
YTDLP_DEST="${LOCAL_BIN_DIR}/yt-dlp"
YTDLP_INSTALLED=0

if command -v yt-dlp >/dev/null 2>&1; then
    YTDLP_INSTALLED=1
    echo "   yt-dlp가 이미 설치되어 있습니다: $(command -v yt-dlp) ($(yt-dlp --version 2>/dev/null || echo unknown))"
elif command -v sudo >/dev/null 2>&1 && sudo apk add --no-cache yt-dlp >/dev/null 2>&1; then
    YTDLP_INSTALLED=1
    echo "   Alpine apk로 yt-dlp 설치 완료: $(command -v yt-dlp)"
elif command -v python3 >/dev/null 2>&1; then
    YTDLP_BASE_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/music-dashboard"
    YTDLP_APP_DIR="${YTDLP_BASE_DIR}/yt-dlp"
    mkdir -p "$YTDLP_BASE_DIR"
    YTDLP_ZIP_TMP="$(mktemp "${YTDLP_BASE_DIR}/yt-dlp.zip.XXXXXX")"
    YTDLP_STAGE_DIR="$(mktemp -d "${YTDLP_BASE_DIR}/yt-dlp.stage.XXXXXX")"
    if curl -fsSL "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp" -o "$YTDLP_ZIP_TMP" \
        && python3 -m zipfile -e "$YTDLP_ZIP_TMP" "$YTDLP_STAGE_DIR"; then
        python3 -m compileall -q -j 0 -x 'yt_dlp/extractor/(?!(_|common|generic|youtube))' "$YTDLP_STAGE_DIR" >/dev/null 2>&1 || true
        if YTDLP_VER="$(python3 "$YTDLP_STAGE_DIR" --version 2>/dev/null)" && [ -n "$YTDLP_VER" ]; then
            YTDLP_OLD_DIR="${YTDLP_BASE_DIR}/yt-dlp.old.$$"
            rm -rf "$YTDLP_OLD_DIR"
            if [ -e "$YTDLP_APP_DIR" ]; then
                mv "$YTDLP_APP_DIR" "$YTDLP_OLD_DIR"
            fi
            if mv "$YTDLP_STAGE_DIR" "$YTDLP_APP_DIR"; then
                rm -rf "$YTDLP_OLD_DIR"
                YTDLP_WRAPPER_TMP="$(mktemp "${LOCAL_BIN_DIR}/yt-dlp.XXXXXX")"
                cat <<'EOF' > "$YTDLP_WRAPPER_TMP"
#!/bin/sh
set -eu
BASE_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/music-dashboard"
APP_DIR="${BASE_DIR}/yt-dlp"

case "${1:-}" in
    -U|--update)
        mkdir -p "$BASE_DIR"
        ZIP_TMP="$(mktemp "${BASE_DIR}/yt-dlp.zip.XXXXXX")"
        STAGE_DIR="$(mktemp -d "${BASE_DIR}/yt-dlp.stage.XXXXXX")"
        OLD_DIR="${BASE_DIR}/yt-dlp.old.$$"
        cleanup() {
            rm -f "$ZIP_TMP"
            rm -rf "$STAGE_DIR"
        }
        trap cleanup EXIT INT TERM
        curl -fsSL "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp" -o "$ZIP_TMP"
        python3 -m zipfile -e "$ZIP_TMP" "$STAGE_DIR"
        python3 -m compileall -q -j 0 -x 'yt_dlp/extractor/(?!(_|common|generic|youtube))' "$STAGE_DIR" >/dev/null 2>&1 || true
        VER="$(python3 "$STAGE_DIR" --version)"
        rm -rf "$OLD_DIR"
        if [ -e "$APP_DIR" ]; then
            mv "$APP_DIR" "$OLD_DIR"
        fi
        if ! mv "$STAGE_DIR" "$APP_DIR"; then
            if [ -e "$OLD_DIR" ] && [ ! -e "$APP_DIR" ]; then
                mv "$OLD_DIR" "$APP_DIR" || true
            fi
            exit 1
        fi
        rm -rf "$OLD_DIR"
        echo "Updated yt-dlp to ${VER}"
        exit 0
        ;;
esac

exec python3 "$APP_DIR" "$@"
EOF
                chmod 0755 "$YTDLP_WRAPPER_TMP"
                mv "$YTDLP_WRAPPER_TMP" "$YTDLP_DEST"
                YTDLP_INSTALLED=1
                echo "   yt-dlp 사전 컴파일 zipapp 래퍼 설치 완료: $YTDLP_DEST ($YTDLP_VER)"
            fi
        fi
    fi
    rm -f "$YTDLP_ZIP_TMP"
    rm -rf "$YTDLP_STAGE_DIR"
fi

if [ "$YTDLP_INSTALLED" -eq 0 ]; then
    echo "⚠️  yt-dlp 자동 설치에 실패했습니다. YouTube 기능이 필요하면 'apk add yt-dlp'를 수동 실행하세요."
fi

if [ "$SERVER_MODE" = "dedicated" ]; then
    echo "🔑 [3/5] 웹 관리용 Sudoers, 호스트 이름, APK 및 USB 마운트 헬퍼 설정 중..."
    sudo install -d -m 0755 -o root -g root /usr/local/sbin /etc/conf.d
    sudo install -m 0755 -o root -g root "$SCRIPT_DIR/scripts/music-dashboard-set-hostname" /usr/local/sbin/music-dashboard-set-hostname
    sudo install -m 0755 -o root -g root "$SCRIPT_DIR/scripts/music-dashboard-usb-mount" /usr/local/sbin/music-dashboard-usb-mount
    sudo install -m 0755 -o root -g root "$SCRIPT_DIR/scripts/music-dashboard-wifi" /usr/local/sbin/music-dashboard-wifi
    sudo install -m 0755 -o root -g root "$SCRIPT_DIR/scripts/music-dashboard-apk" /usr/local/sbin/music-dashboard-apk

    USB_DEFAULT_TMP="$(mktemp /tmp/music_dashboard_usb_default.XXXXXX)"
    printf 'DASHBOARD_USER="%s"\n' "$CURRENT_USER" > "$USB_DEFAULT_TMP"
    sudo install -m 0644 -o root -g root "$USB_DEFAULT_TMP" /etc/conf.d/music-dashboard-usb
    sudo rm -f /etc/default/music-dashboard-usb
    rm -f "$USB_DEFAULT_TMP"

    if [ -d /etc/udev/rules.d ]; then
        UDEV_USB_TMP="$(mktemp /tmp/music_dashboard_usb_udev.XXXXXX)"
        cat <<'EOF' > "$UDEV_USB_TMP"
ACTION=="add", SUBSYSTEM=="block", ENV{ID_BUS}=="usb", ENV{ID_FS_USAGE}=="filesystem", RUN+="/bin/sh -c '/usr/local/sbin/music-dashboard-usb-mount mount %k >/dev/null 2>&1 &'"
ACTION=="remove", SUBSYSTEM=="block", ENV{ID_BUS}=="usb", RUN+="/bin/sh -c '/usr/local/sbin/music-dashboard-usb-mount cleanup %k >/dev/null 2>&1 &'"
EOF
        sudo install -m 0644 -o root -g root "$UDEV_USB_TMP" /etc/udev/rules.d/99-music-dashboard-usb.rules
        rm -f "$UDEV_USB_TMP"
        if command -v udevadm >/dev/null 2>&1; then
            sudo udevadm control --reload-rules 2>/dev/null || true
        fi
    fi

    SUDOERS_FILE="/etc/sudoers.d/010_music_dashboard"
    SUDOERS_TMP="$(mktemp /tmp/music_dashboard_sudoers.XXXXXX)"
    cat <<EOF > "$SUDOERS_TMP"
# Music Server Web Dashboard Sudoers Privileges (Alpine / OpenRC)
Cmnd_Alias MUSIC_SVC  = /sbin/rc-service shairport-sync start, /sbin/rc-service shairport-sync stop, /sbin/rc-service shairport-sync restart, /sbin/rc-service gmediarender start, /sbin/rc-service gmediarender stop, /sbin/rc-service gmediarender restart, /sbin/rc-service upmpdcli start, /sbin/rc-service upmpdcli stop, /sbin/rc-service upmpdcli restart, /sbin/rc-service mpd start, /sbin/rc-service mpd stop, /sbin/rc-service mpd restart, /sbin/rc-service bluetooth start, /sbin/rc-service bluetooth stop, /sbin/rc-service bluetooth restart, /sbin/rc-service bluealsa start, /sbin/rc-service bluealsa stop, /sbin/rc-service bluealsa restart, /sbin/rc-service bt-agent start, /sbin/rc-service bt-agent stop, /sbin/rc-service bt-agent restart, /sbin/rc-update add shairport-sync default, /sbin/rc-update del shairport-sync default, /sbin/rc-update add gmediarender default, /sbin/rc-update del gmediarender default, /sbin/rc-update add upmpdcli default, /sbin/rc-update del upmpdcli default, /sbin/rc-update add mpd default, /sbin/rc-update del mpd default, /sbin/rc-update add bluetooth default, /sbin/rc-update del bluetooth default, /sbin/rc-update add bluealsa default, /sbin/rc-update del bluealsa default, /sbin/rc-update add bt-agent default, /sbin/rc-update del bt-agent default
Cmnd_Alias MUSIC_APK  = /usr/local/sbin/music-dashboard-apk update, /usr/local/sbin/music-dashboard-apk upgrade, /usr/local/sbin/music-dashboard-apk clean
Cmnd_Alias MUSIC_PWR  = /sbin/reboot, /usr/sbin/reboot, /sbin/poweroff, /usr/sbin/poweroff
Cmnd_Alias MUSIC_BT   = /usr/bin/l2ping -c 1 -t 1 *, /usr/sbin/l2ping -c 1 -t 1 *, /usr/bin/hcitool dc *, /usr/sbin/hcitool dc *
Cmnd_Alias MUSIC_HOST = /usr/local/sbin/music-dashboard-set-hostname *
Cmnd_Alias MUSIC_USB  = /usr/local/sbin/music-dashboard-usb-mount *
Cmnd_Alias MUSIC_WIFI = /usr/local/sbin/music-dashboard-wifi *, /usr/bin/nmcli radio wifi on, /usr/bin/nmcli radio wifi off, /usr/sbin/rfkill block wifi, /usr/sbin/rfkill unblock wifi, /sbin/rfkill block wifi, /sbin/rfkill unblock wifi
$CURRENT_USER ALL=(ALL) NOPASSWD: MUSIC_SVC, MUSIC_APK, MUSIC_PWR, MUSIC_BT, MUSIC_HOST, MUSIC_USB, MUSIC_WIFI
EOF
    sudo visudo -cf "$SUDOERS_TMP"
    sudo install -m 0440 -o root -g root "$SUDOERS_TMP" "$SUDOERS_FILE"
    rm -f "$SUDOERS_TMP"
else
    echo "🔒 [3/5] 공용 서버 모드(shared): 최소 권한 기기 이름 헬퍼만 설정합니다 (전역 호스트 제어 비활성화)..."
    if sudo install -d -m 0755 -o root -g root /usr/local/sbin && sudo install -m 0755 -o root -g root "$SCRIPT_DIR/scripts/music-dashboard-set-device-name" /usr/local/sbin/music-dashboard-set-device-name; then
        SUDOERS_FILE="/etc/sudoers.d/010_music_dashboard"
        SUDOERS_TMP="$(mktemp /tmp/music_dashboard_sudoers.XXXXXX)"
        cat <<EOF > "$SUDOERS_TMP"
# Music Server Web Dashboard Sudoers Privileges (shared mode: device name helper only)
Cmnd_Alias MUSIC_DEVNAME = /usr/local/sbin/music-dashboard-set-device-name
$CURRENT_USER ALL=(ALL) NOPASSWD: MUSIC_DEVNAME
EOF
        sudo visudo -cf "$SUDOERS_TMP"
        sudo install -m 0440 -o root -g root "$SUDOERS_TMP" "$SUDOERS_FILE"
        rm -f "$SUDOERS_TMP"
    else
        echo "⚠️  AirPlay/Bluetooth 기기 이름 헬퍼 설치를 건너뛰었습니다 (sudo 권한 없음). DLNA/대시보드 이름만 연동됩니다."
    fi
fi

echo "⚙️  [4/5] OpenRC 사용자 서비스(music-dashboard) 등록 중..."
mkdir -p "$OPENRC_USER_DIR" "$HOME/.config/rc/runlevels/default"
INIT_TMP="$(mktemp "${OPENRC_USER_DIR}/music-dashboard.XXXXXX")"
cat <<EOF > "$INIT_TMP"
#!/sbin/openrc-run

name="music-dashboard"
description="Music Server Web Management Dashboard"

export PATH="\${HOME}/.local/bin:/usr/local/bin:\${PATH}"
export XDG_RUNTIME_DIR="\${XDG_RUNTIME_DIR:-/run/user/\$(id -u)}"

: "\${APP_PORT:=${APP_PORT}}"
if [ -f "\${HOME}/.config/music-dashboard/web.env" ]; then
    # shellcheck disable=SC1091
    . "\${HOME}/.config/music-dashboard/web.env"
fi

directory="${INSTALL_DIR}"
command="${INSTALL_DIR}/music-dashboard"
command_args="--host 0.0.0.0 --port \${APP_PORT} --data-dir ${INSTALL_DIR}/data"

supervisor="supervise-daemon"
respawn_delay=3
respawn_period=60
respawn_max=0
output_log="/tmp/music-dashboard.log"
error_log="/tmp/music-dashboard.log"

depend() {
    after pipewire pipewire-pulse wireplumber
}
EOF
chmod 0755 "$INIT_TMP"
mv -f "$INIT_TMP" "$OPENRC_USER_DIR/music-dashboard"

# 헤드리스 A2DP Sink 수신 설정 (dedicated 모드 & BlueALSA 미사용 시)
WP_CONF_CHANGED=0
if [ "$SERVER_MODE" = "dedicated" ] && [ ! -e /etc/init.d/bluealsa ]; then
    WP_CONF_DIR="$HOME/.config/wireplumber/wireplumber.conf.d"
    mkdir -p "$WP_CONF_DIR"
    WP_BLUEZ_TMP="$(mktemp "${WP_CONF_DIR}/51-bluez-receiver.conf.XXXXXX")"
    cat <<'EOF' > "$WP_BLUEZ_TMP"
wireplumber.profiles = {
  main = {
    monitor.bluez.seat-monitoring = disabled
  }
}

monitor.bluez.properties = {
  bluez5.roles = [ a2dp_sink ]
  bluez5.enable-sbc-xq = true
  bluez5.enable-msbc = false
}
EOF
    if [ ! -f "$WP_CONF_DIR/51-bluez-receiver.conf" ] || ! cmp -s "$WP_BLUEZ_TMP" "$WP_CONF_DIR/51-bluez-receiver.conf"; then
        if [ -f "$WP_CONF_DIR/51-bluez-receiver.conf" ] && [ ! -f "$WP_CONF_DIR/51-bluez-receiver.conf.bak" ]; then
            cp "$WP_CONF_DIR/51-bluez-receiver.conf" "$WP_CONF_DIR/51-bluez-receiver.conf.bak"
        fi
        chmod 0644 "$WP_BLUEZ_TMP"
        mv -f "$WP_BLUEZ_TMP" "$WP_CONF_DIR/51-bluez-receiver.conf"
        WP_CONF_CHANGED=1
    else
        rm -f "$WP_BLUEZ_TMP"
    fi
fi

# 부팅 시 로그인 없이 OpenRC 유저 런레벨 자동 기동 (/etc/init.d/user.<user>)
if [ -e /etc/init.d/user ]; then
    if [ ! -e "/etc/init.d/user.${CURRENT_USER}" ]; then
        sudo ln -sf /etc/init.d/user "/etc/init.d/user.${CURRENT_USER}" || true
    fi
    sudo rc-update add "user.${CURRENT_USER}" default >/dev/null 2>&1 || true
    sudo rc-service "user.${CURRENT_USER}" start >/dev/null 2>&1 || true
fi

rc-update --user add music-dashboard default >/dev/null 2>&1 || true
rc-service --user music-dashboard restart >/dev/null 2>&1 || rc-service --user music-dashboard start >/dev/null 2>&1 || true

if [ "$WP_CONF_CHANGED" -eq 1 ] && rc-service --user wireplumber status >/dev/null 2>&1; then
    rc-service --user wireplumber restart >/dev/null 2>&1 || true
fi

IP_ADDR="$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -n1 || true)"
IP_ADDR="${IP_ADDR:-<서버_IP>}"

echo ""
echo "=============================================================================="
echo "🎉 [5/5] 설치가 성공적으로 완료되었습니다! (모드: ${SERVER_MODE})"
echo "📁 설치 경로: ${INSTALL_DIR}"
echo "👉 대시보드 접속: http://${IP_ADDR}:${APP_PORT}"
if [ "$SCRIPT_DIR" != "$INSTALL_DIR" ]; then
    echo "🧹 소스/압축 해제 폴더(${SCRIPT_DIR})는 이제 삭제해도 서비스가 정상 동작합니다."
fi
echo "=============================================================================="
