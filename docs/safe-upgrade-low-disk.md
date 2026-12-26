# Alpine Linux 저용량 스토리지 커널 안전 업그레이드 가이드

## 1. 개요 및 적용 대상

512 MB DOM(실사용 루트 약 414 MB)처럼 루트 파티션 여유 공간이 부족한 Alpine Linux 환경에서 `linux-lts` 커널을 업그레이드하면, 기존 커널 모듈(`/lib/modules/<구버전>`, 약 135 MB)과 새 커널 모듈이 일시적으로 공존하면서 `No space left on device` 오류가 발생합니다.

이 문서는 **원본 `music-dashboard` 설치 템플릿을 수정하지 않고**, 저용량 스토리지 기기에만 별도로 적용할 수 있는 OverlayFS 기반 안전 업그레이드 스크립트(`safe-upgrade`)와 `music-dashboard-apk` 연동 방법을 정리합니다.

### 사양별 자동 분기 기준

| 루트(`/`) 여유 공간 | 가용 RAM(`MemAvailable`) / 작업 경로 | 동작 방식 |
|---|---|---|
| **220 MB 이상** | 무관 | 추가 메모리 사용 없이 일반 `apk upgrade` 직접 실행 |
| **220 MB 미만** | RAM 300 MB 이상 & `/tmp` 250 MB 이상 | `/lib/modules`에 RAM(`tmpfs`) OverlayFS를 얹어 업그레이드 후 교체 |
| **220 MB 미만** | RAM 300 MB 미만 (512 MB~1 GB 기기) | OOM 방지를 위해 중단 (`OVL_BASE`로 외부 Linux 스토리지 지정 가능) |

---

## 2. 동작 원리

1. **사전 시뮬레이션 (`apk upgrade -s`):** 커널 패키지(`linux-lts` 등) 또는 `apk-tools` 자가 업그레이드(`Preupgrading:`)가 포함되지 않았거나 루트 여유 공간이 충분하면 일반 `apk upgrade`만 실행합니다.
2. **OverlayFS 마운트:** 기존 `/lib/modules`를 읽기 전용(`lowerdir`)으로 유지한 채, 쓰기 작업(`upperdir`)만 RAM(`/tmp`) 또는 지정된 외부 경로(`OVL_BASE`)로 우회합니다.
3. **검증 후 교체:** `apk upgrade`와 `mkinitfs`가 완전히 끝나고 새 `modules.dep` 및 `/boot/vmlinuz-*`, `/boot/initramfs-*`가 정상 확인된 뒤에만 OverlayFS를 해제하고 구버전 모듈 삭제 → `sync` → 새 모듈 복사 순으로 디스크에 반영합니다.
4. **자동 롤백:** 업그레이드 중 실패하면 디스크의 기존 모듈은 건드리지 않은 채 OverlayFS만 해제하고 종료합니다.

---

## 3. 설치 방법

### 3.1 `/usr/local/bin/safe-upgrade` 설치

```sh
sudo tee /usr/local/bin/safe-upgrade > /dev/null <<'EOF'
#!/bin/sh
set -eu
export PATH="/usr/sbin:/usr/bin:/sbin:/bin"

if [ "$(id -u)" -ne 0 ]; then
    echo "root 권한으로 실행해 주세요: sudo $0" >&2
    exit 1
fi

DO_UPDATE=1
APK_FLAGS=""

for arg in "$@"; do
    case "$arg" in
        --no-update) DO_UPDATE=0 ;;
        --available) APK_FLAGS="--available" ;;
        *)
            echo "Usage: $0 [--no-update] [--available]" >&2
            exit 2
            ;;
    esac
done

if [ "$DO_UPDATE" -eq 1 ]; then
    echo "=== 1. 저장소 인덱스 갱신 (apk update) ==="
    apk update
fi

# shellcheck disable=SC2086
SIM=$(apk upgrade -s $APK_FLAGS)
echo "$SIM"

if ! echo "$SIM" | grep -qE '^\([0-9]+/[0-9]+\)'; then
    echo "업그레이드할 패키지가 없습니다."
    exit 0
fi

# 커널 변경 또는 apk-tools 자가 업그레이드(후속 커널 업그레이드 가능)가 없으면 일반 실행
if ! echo "$SIM" | grep -qE '(Upgrading|Installing|Downgrading|Reinstalling) (linux-(lts|virt|edge|stable)|apk-tools)|^Preupgrading:'; then
    echo "=== 2. 일반 패키지 업그레이드 실행 ==="
    # shellcheck disable=SC2086
    exec apk upgrade $APK_FLAGS
fi

# 루트 여유 공간이 충분하면 RAM/OverlayFS를 쓰지 않고 일반 실행
ROOT_FREE_MB=$(df -m / | awk 'END {print int($(NF-2))}')
if [ "$ROOT_FREE_MB" -ge 220 ]; then
    echo "=== 2. 루트 여유 공간 충분 (${ROOT_FREE_MB}MB) — 일반 업그레이드 실행 ==="
    # shellcheck disable=SC2086
    exec apk upgrade $APK_FLAGS
fi

echo "=== 2. 저용량 루트(${ROOT_FREE_MB}MB) + 커널/사전 업그레이드 감지 — OverlayFS 모드 준비 ==="

if mountpoint -q /lib/modules; then
    echo "ERROR: /lib/modules가 이미 마운트 상태입니다." >&2
    exit 1
fi

OVL_BASE="${OVL_BASE:-/tmp}"
if [ ! -d "$OVL_BASE" ]; then
    echo "ERROR: OVL_BASE 경로가 존재하지 않습니다: $OVL_BASE" >&2
    exit 1
fi

OVL_FSTYPE=$(stat -f -c %T "$OVL_BASE" 2>/dev/null || echo "unknown")
case "$OVL_FSTYPE" in
    msdos|vfat|exfat|fuseblk)
        echo "ERROR: $OVL_BASE ($OVL_FSTYPE)는 OverlayFS upperdir을 지원하지 않습니다. ext4/btrfs/tmpfs를 사용하세요." >&2
        exit 1
        ;;
esac

OVL_FREE_MB=$(df -m "$OVL_BASE" | awk 'END {print int($(NF-2))}')
if [ "$OVL_FREE_MB" -lt 250 ]; then
    echo "ERROR: 작업 경로($OVL_BASE) 여유 공간 부족 (${OVL_FREE_MB}MB, 최소 250MB 필요)" >&2
    exit 1
fi

if [ "$OVL_FSTYPE" = "tmpfs" ] || [ "$OVL_FSTYPE" = "ramfs" ] || [ "$OVL_BASE" = "/tmp" ]; then
    MEM_AVAIL_MB=$(awk '/^MemAvailable:/ {print int($2/1024)}' /proc/meminfo)
    if [ "$MEM_AVAIL_MB" -lt 300 ]; then
        echo "ERROR: 루트(${ROOT_FREE_MB}MB)와 가용 RAM(${MEM_AVAIL_MB}MB) 모두 부족합니다 (최소 300MB 필요)." >&2
        echo "       ext4/btrfs 포맷 USB 등을 마운트해 'sudo env OVL_BASE=/mnt/usb $0'로 실행하세요." >&2
        exit 1
    fi
fi

grep -qw overlay /proc/filesystems || modprobe overlay

OVL_DIR="$OVL_BASE/mod-ovl.$$"
UPPER="$OVL_DIR/upper"
WORK="$OVL_DIR/work"
MOUNTED=0
KEEP_OVL=0

cleanup() {
    if [ "$MOUNTED" -eq 1 ]; then
        umount /lib/modules 2>/dev/null && MOUNTED=0 || true
    fi
    if [ "$KEEP_OVL" -eq 0 ] && [ -d "$OVL_DIR" ]; then
        rm -rf "$OVL_DIR"
    elif [ "$KEEP_OVL" -eq 1 ] && [ -d "$OVL_DIR" ]; then
        echo "WARN: 디스크 복사 중 중단되어 작업 디렉터리를 보존했습니다: $OVL_DIR" >&2
    fi
}
trap cleanup EXIT INT TERM

mkdir -p "$UPPER" "$WORK"
mount -t overlay overlay \
    -o "lowerdir=/lib/modules,upperdir=$UPPER,workdir=$WORK" \
    /lib/modules
MOUNTED=1

echo "OverlayFS 마운트 완료 (/lib/modules -> $OVL_BASE, 여유 ${OVL_FREE_MB}MB)"
echo "=== 3. apk upgrade 실행 ==="
# shellcheck disable=SC2086
apk upgrade $APK_FLAGS

HAS_CHANGES=0
for entry in "$UPPER"/*; do
    if [ -e "$entry" ] || [ -L "$entry" ] || [ -c "$entry" ]; then
        HAS_CHANGES=1
        break
    fi
done

if [ "$HAS_CHANGES" -eq 0 ]; then
    echo "=== 4. 커널 모듈 변경 없음 — OverlayFS 해제 후 종료 ==="
    umount /lib/modules
    MOUNTED=0
    exit 0
fi

echo "=== 4. 새 커널 및 모듈 검증 ==="
MOD_OK=0
for d in /lib/modules/*; do
    if [ -d "$d" ] && [ ! -L "$d" ] && [ -s "$d/modules.dep" ]; then
        MOD_OK=1
        echo "  확인됨: $(basename "$d")/modules.dep"
    fi
done

if [ "$MOD_OK" -ne 1 ]; then
    echo "ERROR: 유효한 커널 모듈(modules.dep)이 확인되지 않았습니다. 디스크 변경 없이 중단합니다." >&2
    exit 1
fi

if ! ls /boot/vmlinuz-* >/dev/null 2>&1 || ! ls /boot/initramfs-* >/dev/null 2>&1; then
    echo "ERROR: /boot의 커널 또는 initramfs 파일 확인 실패. 디스크 변경 없이 중단합니다." >&2
    exit 1
fi

echo "=== 5. OverlayFS 해제 및 디스크 모듈 교체 ==="
umount /lib/modules
MOUNTED=0

# 복사 도중 오류 시 작업 백업 보존
KEEP_OVL=1

for entry in "$UPPER"/*; do
    [ -e "$entry" ] || [ -L "$entry" ] || [ -c "$entry" ] || continue
    name=$(basename "$entry")
    if [ -c "$entry" ]; then
        echo "  - 구버전 모듈 삭제: /lib/modules/$name"
        rm -rf "/lib/modules/$name"
    fi
done

sync
command -v btrfs >/dev/null 2>&1 && btrfs filesystem sync / >/dev/null 2>&1 || true

for entry in "$UPPER"/*; do
    [ -e "$entry" ] || [ -L "$entry" ] || [ -c "$entry" ] || continue
    [ -c "$entry" ] && continue
    name=$(basename "$entry")
    echo "  - 새 모듈 반영: /lib/modules/$name"
    if [ -d "$entry" ] && [ -d "/lib/modules/$name" ]; then
        cp -RPp "$entry/." "/lib/modules/$name/"
    else
        cp -RPp "$entry" "/lib/modules/$name"
    fi
done

sync
KEEP_OVL=0

echo "=== 6. 최종 상태 확인 ==="
ls -lh /boot/vmlinuz-* /boot/initramfs-* /lib/modules/*/modules.dep
apk fix -s
df -h / /boot
echo "완료되었습니다. 커널이 업데이트되었으므로 'sudo reboot'으로 재부팅해 주세요."
EOF
sudo chmod 755 /usr/local/bin/safe-upgrade
```

### 3.2 (선택) `music-dashboard` 웹 UI 업그레이드 연동

`music-dashboard`의 시스템 업데이트 버튼이 `/usr/local/sbin/music-dashboard-apk`를 호출하는 경우, 아래와 같이 조건부 분기를 넣어두면 웹 UI 업그레이드 시에도 `safe-upgrade`가 자동 적용됩니다.

> **참고:** 최신 버전의 저장소 원본(`scripts/music-dashboard-apk`)에는 아래 조건부 분기가 기본 포함되어 있어 `install.sh`를 다시 실행해도 유지됩니다. 구버전으로 설치된 기기에만 아래 명령을 수동으로 적용하면 됩니다.

```sh
sudo tee /usr/local/sbin/music-dashboard-apk > /dev/null <<'EOF'
#!/bin/sh
set -eu
export PATH="/usr/sbin:/usr/bin:/sbin:/bin"

if [ "$#" -ne 1 ]; then
    echo "Usage: $0 <update|upgrade|dist-upgrade|clean>" >&2
    exit 2
fi

ACTION="$1"

case "$ACTION" in
    update)
        exec /sbin/apk update
        ;;
    upgrade)
        if [ -x /usr/local/bin/safe-upgrade ]; then
            exec /usr/local/bin/safe-upgrade --no-update
        fi
        exec /sbin/apk upgrade
        ;;
    dist-upgrade)
        if [ -x /usr/local/bin/safe-upgrade ]; then
            exec /usr/local/bin/safe-upgrade --no-update --available
        fi
        exec /sbin/apk upgrade --available
        ;;
    clean)
        exec /sbin/apk cache clean
        ;;
    *)
        echo "Unknown action: $ACTION" >&2
        exit 2
        ;;
esac
EOF
sudo chmod 755 /usr/local/sbin/music-dashboard-apk
```

---

## 4. 사용법

### 기본 실행 (RAM 2 GB 이상 기기)

```sh
sudo safe-upgrade
```

커널이 업데이트된 경우 `apk fix -s`가 `OK`로 끝나는지 확인한 뒤 재부팅합니다.

```sh
sudo reboot
```

### 저메모리 기기(512 MB~1 GB RAM)에서 외부 스토리지 사용

ext4 또는 btrfs로 포맷된 USB 메모리 등을 임시 마운트한 뒤 `OVL_BASE`를 지정해 실행합니다. *(FAT32/exFAT는 OverlayFS `upperdir` 미지원)*

```sh
sudo mkdir -p /mnt/usb
sudo mount /dev/sdb1 /mnt/usb
sudo env OVL_BASE=/mnt/usb /usr/local/bin/safe-upgrade
sudo umount /mnt/usb
```

---

## 5. 일반 `apk upgrade` 실패 시 복구 체크리스트

실수로 일반 `apk upgrade`를 실행해 `No space left on device`가 발생했을 때는 **절대 강제 종료(`kill -9`)하거나 상태 확인 전에 재부팅하지 마세요.**

1. 진행 중이라면 `Ctrl + C`(SIGINT)로 정상 중단합니다.
2. 아래 명령으로 롤백 상태를 확인합니다.
   ```sh
   df -h / /boot
   apk fix -s
   ls -la /lib/modules
   ls -lh /boot/vmlinuz-lts /boot/initramfs-lts
   ```
3. `apk fix -s`가 `OK`이고 기존 커널 모듈 폴더와 `/boot` 파일이 온전하다면 바로 `sudo safe-upgrade`로 남은 커널 업그레이드를 완료한 뒤 재부팅합니다.

---

## 6. 제거 및 원복

```sh
sudo rm -f /usr/local/bin/safe-upgrade
```

`/usr/local/sbin/music-dashboard-apk`는 `/usr/local/bin/safe-upgrade`가 없으면 자동으로 `/sbin/apk`를 호출하므로 별도로 되돌리지 않아도 정상 동작합니다.
