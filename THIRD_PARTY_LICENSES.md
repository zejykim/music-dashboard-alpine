# Third-Party Licenses

본 프로젝트에 사용된 외부 오픈소스 패키지, 프론트엔드 라이브러리 및 설치 스크립트를 통해 연계 설치·실행되는 시스템 도구의 라이선스 고지 목록입니다.

> [!NOTE]
> - 이 목록은 저장소의 [go.mod](go.mod), [static/index.html](static/index.html), [install.sh](install.sh)를 기준으로 작성되었습니다.
> - Go 모듈은 정적 빌드 시 컴파일에 포함되며, 프론트엔드 라이브러리는 외부 CDN을 통해 로드됩니다. 시스템 도구(`yt-dlp`, `mpv`)는 OS 패키지(`apk`) 또는 `python3` 기반 실행 파일로 설치되어 별도 프로세스로 실행됩니다.

---

## 1. Go 백엔드 의존성 (`go.mod`)

### 직접 의존성 (`require`)

| 패키지명 | 버전 | SPDX 라이선스 | 출처 URL | 저작권 고지 |
| :--- | :--- | :--- | :--- | :--- |
| `github.com/google/uuid` | `v1.6.0` | `BSD-3-Clause` | https://github.com/google/uuid | Copyright (c) 2009, 2014 Google Inc. All rights reserved. |
| `github.com/gorilla/websocket` | `v1.5.3` | `BSD-2-Clause` | https://github.com/gorilla/websocket | Copyright (c) 2013 The Gorilla WebSocket Authors. All rights reserved. |
| `github.com/shirou/gopsutil/v4` | `v4.25.1` | `BSD-3-Clause` | https://github.com/shirou/gopsutil | Copyright (c) 2014, WAKAYAMA Shirou. All rights reserved. |

### 간접 의존성 (`// indirect`)

| 패키지명 | 버전 | SPDX 라이선스 | 출처 URL | 저작권 고지 |
| :--- | :--- | :--- | :--- | :--- |
| `github.com/ebitengine/purego` | `v0.8.2` | `Apache-2.0` | https://github.com/ebitengine/purego | Copyright 2022 The Ebitengine Authors |
| `github.com/go-ole/go-ole` | `v1.2.6` | `MIT` | https://github.com/go-ole/go-ole | Copyright (c) 2013-2017 Yasuhiro Matsumoto |
| `github.com/lufia/plan9stats` | `v0.0.0-20211012122336-39d0f177ccd0` | `BSD-3-Clause` | https://github.com/lufia/plan9stats | Copyright (c) 2019, KADOTA, Kyohei |
| `github.com/power-devops/perfstat` | `v0.0.0-20210106213030-5aafc221ea8c` | `MIT` | https://github.com/power-devops/perfstat | Copyright (c) 2020 Power DevOps |
| `github.com/tklauser/go-sysconf` | `v0.3.12` | `BSD-3-Clause` | https://github.com/tklauser/go-sysconf | Copyright (c) 2018-2022, Tobias Klauser |
| `github.com/tklauser/numcpus` | `v0.6.1` | `Apache-2.0` | https://github.com/tklauser/numcpus | Copyright (c) 2018-2022, Tobias Klauser |
| `github.com/yusufpapurcu/wmi` | `v1.2.4` | `MIT` | https://github.com/yusufpapurcu/wmi | Copyright (c) 2013 Stack Exchange |
| `golang.org/x/sys` | `v0.28.0` | `BSD-3-Clause` | https://cs.opensource.google/go/x/sys | Copyright 2009 The Go Authors. All rights reserved. |

---

## 2. 프론트엔드 라이브러리 (`static/index.html` CDN)

| 라이브러리명 | 사용 범위 | SPDX 라이선스 | 출처 URL | 저작권 고지 |
| :--- | :--- | :--- | :--- | :--- |
| Vue.js | `vue@3.5.13` (`vue.global.prod.js`) | `MIT` | https://github.com/vuejs/core | Copyright (c) 2018-present, Yuxi (Evan) You and Vue contributors |
| Tailwind CSS | `cdn.tailwindcss.com` | `MIT` | https://github.com/tailwindlabs/tailwindcss | Copyright (c) Tailwind Labs, Inc. |
| Lucide Icons | `lucide@0.469.0` | `ISC` | https://github.com/lucide-icons/lucide | Copyright (c) for portions of Lucide are held by Cole Bemis 2013-2023 as part of Feather (MIT). All other copyright (c) for Lucide are held by Lucide Contributors 2023. |

---

## 3. 연계 시스템 도구 (`install.sh`)

아래 소프트웨어는 본 저장소에 바이너리나 소스가 포함되지 않으며, Alpine Linux 설치 스크립트가 OS 패키지(`apk`) 또는 `python3` zipapp 래퍼(`~/.local/bin/yt-dlp`)로 설치한 뒤 별도 프로세스(CLI/Unix IPC 소켓)로 호출합니다.

| 패키지명 | 용도 | SPDX 라이선스 | 출처 URL | 저작권 고지 |
| :--- | :--- | :--- | :--- | :--- |
| `yt-dlp` | YouTube 오디오 스트림 추출 (`apk` 또는 공식 `zipapp`) | `Unlicense` | https://github.com/yt-dlp/yt-dlp | Public Domain dedication (The Unlicense) |
| `mpv` | 유튜브·인터넷 라디오·로컬 오디오 재생 엔진 | `GPL-2.0-or-later AND LGPL-2.1-or-later` | https://github.com/mpv-player/mpv | Copyright (c) mpv developers and contributors |

> [!WARNING]
> **Copyleft 라이선스 안내 (`mpv`)**: `mpv`에는 `GPL-2.0-or-later`(일부 컴포넌트 `LGPL-2.1`) 라이선스가 적용됩니다. 현재 구조에서는 Go 정적 바이너리에 정적·동적 링크하거나 바이너리를 함께 재배포하지 않고 OS 패키지로 분리 설치해 독립 프로세스(`mpv` IPC 소켓)로만 실행합니다. 향후 직접 링크하거나 바이너리를 번들 배포할 경우 GPL 의무 사항을 별도로 검토해야 합니다.
