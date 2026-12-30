const { createApp, ref, computed, onMounted, nextTick, watch } = Vue;

createApp({
  setup() {
    const activeTab = ref('audio');
    const navTabsRef = ref(null);
    const isNavDragging = ref(false);
    const isNavScrollable = ref(false);
    let navPointerDown = false;
    let navDidDrag = false;
    let navDragStartX = 0;
    let navDragStartScrollLeft = 0;
    const showPowerModal = ref(false);
    const termOutput = ref(null);

    const tabs = ref([
      { id: 'audio', name: '오디오 제어', icon: 'volume-2' },
      { id: 'youtube', name: '유튜브 음악', icon: 'play-square' },
      { id: 'radio', name: '라디오', icon: 'radio' },
      { id: 'bluetooth', name: '블루투스', icon: 'bluetooth' },
      { id: 'local', name: '로컬 음악', icon: 'hard-drive' },
      { id: 'services', name: '시스템 서비스', icon: 'cast' },
      { id: 'system', name: '시스템 정보', icon: 'cpu', badge: 0 },
    ]);

    // 테마 상태 ('system' | 'light' | 'dark', 원클릭 순환)
    const themeMode = ref(localStorage.getItem('musicbox_theme') || 'system');
    const applyTheme = (mode) => {
      const target = ['system', 'light', 'dark'].includes(mode) ? mode : 'system';
      themeMode.value = target;
      localStorage.setItem('musicbox_theme', target);
      const isLight = target === 'light' || (
        target === 'system' &&
        window.matchMedia &&
        window.matchMedia('(prefers-color-scheme: light)').matches
      );
      document.documentElement.classList.toggle('light-mode', !!isLight);
      if (typeof applyFavicon === 'function' && typeof system !== 'undefined' && system.value) {
        applyFavicon(system.value.app_icon || 'music', system.value.app_icon_version || '');
      }
    };
    const themeIcon = computed(() => {
      if (themeMode.value === 'light') return 'sun';
      if (themeMode.value === 'dark') return 'moon';
      return 'monitor';
    });
    const themeTitle = computed(() => {
      if (themeMode.value === 'light') return '테마: 라이트 모드 (클릭 시 다크 모드)';
      if (themeMode.value === 'dark') return '테마: 다크 모드 (클릭 시 시스템 설정)';
      return '테마: 시스템 설정 따름 (클릭 시 라이트 모드)';
    });
    const cycleTheme = () => {
      const order = ['system', 'light', 'dark'];
      const next = order[(order.indexOf(themeMode.value) + 1) % order.length];
      applyTheme(next);
      refreshIcons();
    };

    // 오디오 상태
    const audio = ref({
      volume: 50,
      muted: false,
      mono_enabled: false,
      mono_available: false,
      auto_switch_enabled: true,
      current_sample_rate: null,
      current_bit_depth: null,
      current_format: null,
      sinks: [],
      sources: [],
      default_sink_id: null,
      default_sink_name: null,
      streams: [],
      active_streams: [],
      bitperfect_rates: [44100, 48000, 88200, 96000, 192000],
      transport: {
        active_source: 'none',
        source_label: '대기 중',
        title: '재생 중인 미디어 없음',
        state: 'stopped',
        can_play: true,
        can_pause: false,
        can_stop: false
      }
    });
    const isTransportLoading = ref(false);
    const isMonoLoading = ref(false);
    const isAutoSwitchLoading = ref(false);

    // 서비스 목록
    const services = ref([]);

    // 블루투스 상태
    const bluetooth = ref({
      available: true,
      powered: false,
      discoverable: false,
      pairable: false,
      name: 'MusicBox',
      devices: []
    });

    const isScanning = ref(false);
    const scannedDevices = ref([]);
    const isPairingMac = ref(null);
    const hasScanned = ref(false);

    // 인터넷 라디오 상태
    const radioStatus = ref({
      is_playing: false,
      current_channel_id: null,
      current_channel_name: null,
      current_broadcaster: null,
      volume: 100,
      muted: false
    });
    const radioChannels = ref([]);
    const radioCategoryFilter = ref('ALL');
    const radioActionLoadingId = ref(null);
    let radioVolumeTimeout = null;
    let lastRadioVolumeChangeTime = 0;

    const filteredRadioChannels = computed(() => {
      if (!radioCategoryFilter.value || radioCategoryFilter.value === 'ALL') {
        return radioChannels.value;
      }
      if (radioCategoryFilter.value === '기타') {
        return radioChannels.value.filter(ch => ['EBS', 'TBS', 'TBN'].includes(ch.broadcaster));
      }
      return radioChannels.value.filter(ch => ch.broadcaster === radioCategoryFilter.value);
    });

    const currentPlayingChannel = computed(() => {
      if (!radioStatus.value.current_channel_id) return null;
      return radioChannels.value.find(ch => ch.id === radioStatus.value.current_channel_id);
    });

    // 유튜브 음악 상태
    const youtubeStatus = ref({
      is_playing: false,
      is_paused: false,
      track: null,
      position: 0.0,
      duration: 0.0,
      volume: 100,
      engine_version: ''
    });

    const youtubeSearchQuery = ref('');
    const youtubeSearchResults = ref([]);
    const isSearchingYoutube = ref(false);
    const isPlayLoading = ref(false);
    const youtubeLoadingId = ref(null);
    const youtubeHistory = ref({ recent: [], favorites: [] });
    const youtubeActiveSubtab = ref('recent'); // 'search', 'recent', 'favorites'
    const isUpdatingEngine = ref(false);
    let isUserSeeking = false;
    let lastYoutubeVolumeChangeTime = 0;
    let youtubeVolumeTimeout = null;

    const formatSeconds = (sec) => {
      if (!sec || isNaN(sec)) return '00:00';
      const totalSec = Math.floor(sec);
      const m = Math.floor(totalSec / 60);
      const s = totalSec % 60;
      const h = Math.floor(m / 60);
      const remM = m % 60;
      if (h > 0) {
        return `${h}:${remM.toString().padStart(2, '0')}:${s.toString().padStart(2, '0')}`;
      }
      return `${remM.toString().padStart(2, '0')}:${s.toString().padStart(2, '0')}`;
    };

    const isTrackFavorite = (trackId) => {
      if (!youtubeHistory.value.favorites) return false;
      return youtubeHistory.value.favorites.some(f => f.id === trackId);
    };

    // 프로그램 자체 업데이트 상태 (GitHub Releases)
    const appUpdateInfo = ref({
      current_version: '',
      latest_version: '',
      latest_tag: '',
      update_available: false,
      supported: true,
      arch: '',
      can_apply: false,
      cant_apply_reason: '',
      release_url: '',
      release_notes: '',
      published_at: '',
      checked_at: 0,
      repo: 'zejykim/music-dashboard-alpine',
      error: ''
    });
    const appUpdateJob = ref({
      state: 'idle',
      current_version: '',
      target_version: '',
      message: '',
      restarting: false,
      updated_at: '',
      logs: []
    });
    const appUpdateChecking = ref(false);
    const appUpdateApplying = ref(false);
    const appUpdateReconnecting = ref(false);
    let appUpdatePollTimer = null;

    // 업데이트 상태
    const updates = ref({
      upgradable_count: 0,
      packages: [],
      reboot_required: false,
      reboot_required_pkgs: []
    });

    // 시스템 상태
    const system = ref({
      hostname: 'MusicBox',
      display_name: 'MusicBox',
      os_name: 'Linux Audio Server',
      uptime: '',
      cpu_percent: 0,
      cpu_temp: null,
      memory_total_mb: 0,
      memory_used_mb: 0,
      memory_percent: 0,
      disk_total_gb: 0,
      disk_used_gb: 0,
      disk_percent: 0,
      ip_addresses: {},
      ssh_active: false,
      ssh_enabled: false,
      mcp_enabled: false,
      mcp_port: 8100,
      mcp_auth_enabled: false,
      admin_default_password: true,
      mdns_active: false,
      service_user: '',
      app_port: 8000,
      app_version: '',
      app_icon: 'music',
      app_icon_version: '',
      wifi_available: false,
      wifi_enabled: false,
      wifi_manageable: false,
      wifi_ssid: '',
      wifi_signal: 0,
      server_mode: 'dedicated',
      capabilities: {
        power_control: true,
        hostname_control: true,
        ssh_control: true,
        apk_updates: true,
        usb_mount_control: true,
        system_services_control: true
      }
    });

    const isSharedMode = computed(() => system.value?.server_mode === 'shared');
    const hasCapability = (key) => {
      const caps = system.value?.capabilities;
      if (!caps || typeof caps[key] !== 'boolean') return true;
      return caps[key];
    };

    // 토스트 알림 배너 상태
    const toast = ref({
      visible: false,
      message: '',
      type: 'info' // 'info' | 'success' | 'warning' | 'error'
    });
    let toastTimer = null;
    const dismissToast = () => {
      if (toastTimer) {
        clearTimeout(toastTimer);
        toastTimer = null;
      }
      toast.value.visible = false;
    };
    const showToast = (message, type = 'info', duration = 5000) => {
      if (toastTimer) {
        clearTimeout(toastTimer);
        toastTimer = null;
      }
      toast.value = { visible: true, message: String(message || ''), type };
      refreshIcons();
      if (duration > 0) {
        toastTimer = setTimeout(() => {
          toast.value.visible = false;
          toastTimer = null;
        }, duration);
      }
    };

    // 웹 대시보드 포트 변경 상태
    const webPortInput = ref(8000);
    const webPortEditing = ref(false);
    const webPortLoading = ref(false);

    // 관리자 메뉴 잠금/세션 상태 (기본 암호: 0000)
    const ADMIN_TABS = ['services', 'system'];
    const isAdminTab = (tabId) => ADMIN_TABS.includes(tabId);
    const adminToken = ref(sessionStorage.getItem('musicbox_admin_token') || '');
    const adminAuthenticated = ref(false);
    const adminDefaultPassword = ref(true);
    const showAdminLoginModal = ref(false);
    const adminLoginPassword = ref('');
    const adminLoginError = ref('');
    const adminLoginLoading = ref(false);
    let pendingAdminAction = null;

    const adminCurPassInput = ref('');
    const adminNewPassInput = ref('');
    const adminConfirmPassInput = ref('');
    const adminPassChangeLoading = ref(false);
    const adminPassChangeError = ref('');
    const adminPassChangeSuccess = ref('');
    const licenseTab = ref('summary'); // 'summary' | 'full'
    const licenses = ref({
      filename: 'THIRD_PARTY_LICENSES.md',
      groups: [],
      full_text: ''
    });
    const mcpToggleLoading = ref(false);
    const mcpPortInput = ref(8100);
    const mcpPortEditing = ref(false);
    const mcpPortLoading = ref(false);
    const mcpAuthLoading = ref(false);
    const copiedUrl = ref('');
    const mcpAuthToken = ref('');
    const copiedToken = ref(false);

    const showHostnameModal = ref(false);
    const hostnameInput = ref('');
    const hostnameIconInput = ref('music');
    const customIconPreviewUrl = ref('');
    let pendingCustomIconBlob = null;
    const hostnameLoading = ref(false);
    const hostnameError = ref('');
    const wifiLoading = ref(false);
    const wifiNetworks = ref([]);
    const wifiScanLoading = ref(false);
    const wifiConnectLoading = ref(false);
    const wifiError = ref('');
    const selectedWifiSsid = ref('');
    const wifiPasswordInput = ref('');
    const showHiddenWifiForm = ref(false);
    const hiddenWifiSsid = ref('');
    const hiddenWifiPassword = ref('');

    const customIconUrl = computed(() => {
      if (system.value.app_icon !== 'custom') return '';
      const ver = system.value.app_icon_version || '1';
      return `/api/system/icon/custom.png?v=${encodeURIComponent(ver)}`;
    });

    const modalIconPreviewUrl = computed(() => {
      if (hostnameIconInput.value !== 'custom') return '';
      return customIconPreviewUrl.value || customIconUrl.value;
    });

    const appIconPresets = [
      { id: 'music', label: '음표' },
      { id: 'headphones', label: '헤드폰' },
      { id: 'speaker', label: '스피커' },
      { id: 'radio', label: '라디오' },
      { id: 'disc', label: '레코드' },
      { id: 'mic', label: '마이크' },
      { id: 'volume-2', label: '사운드' },
      { id: 'home', label: '홈' },
      { id: 'tv', label: 'TV' },
      { id: 'coffee', label: '카페' },
      { id: 'star', label: '스타' },
      { id: 'heart', label: '하트' }
    ];

    const getAccentHexColor = () => {
      try {
        const raw = getComputedStyle(document.documentElement).getPropertyValue('--hb-accent').trim();
        if (/^#[0-9a-fA-F]{6}$/.test(raw)) return raw;
        const shortHex = raw.match(/^#([0-9a-fA-F])([0-9a-fA-F])([0-9a-fA-F])$/);
        if (shortHex) return `#${shortHex[1]}${shortHex[1]}${shortHex[2]}${shortHex[2]}${shortHex[3]}${shortHex[3]}`;
        const rgb = raw.match(/^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/);
        if (rgb) {
          const toHex = (n) => Math.max(0, Math.min(255, Number(n))).toString(16).padStart(2, '0');
          return `#${toHex(rgb[1])}${toHex(rgb[2])}${toHex(rgb[3])}`;
        }
      } catch (e) {}
      return '';
    };

    let lastAppliedFaviconKey = '';
    const applyFavicon = (iconId, iconVersion) => {
      const next = iconId || 'music';
      const ver = iconVersion || '';
      const bg = next === 'custom' ? '' : getAccentHexColor();
      const key = `${next}:${ver}:${bg}`;
      if (lastAppliedFaviconKey === key) return;
      lastAppliedFaviconKey = key;
      const params = new URLSearchParams();
      params.set('v', ver || `${next}_${Date.now()}`);
      if (bg) params.set('bg', bg);
      const href = `/api/system/favicon?${params.toString()}`;
      const mimeType = next === 'custom' ? 'image/png' : 'image/svg+xml';
      const iconEl = document.getElementById('app-favicon');
      const shortcutEl = document.getElementById('app-shortcut-favicon');
      if (iconEl) {
        iconEl.setAttribute('type', mimeType);
        iconEl.setAttribute('href', href);
      }
      if (shortcutEl) {
        shortcutEl.setAttribute('type', mimeType);
        shortcutEl.setAttribute('href', href);
      }
    };

    const resizeImageToSquarePNG = (file, size = 256) => {
      return new Promise((resolve, reject) => {
        const objUrl = URL.createObjectURL(file);
        const img = new Image();
        img.onload = () => {
          try {
            const side = Math.min(img.naturalWidth || img.width, img.naturalHeight || img.height);
            if (!side) {
              URL.revokeObjectURL(objUrl);
              reject(new Error('유효한 이미지 크기를 확인할 수 없습니다.'));
              return;
            }
            const sx = Math.floor(((img.naturalWidth || img.width) - side) / 2);
            const sy = Math.floor(((img.naturalHeight || img.height) - side) / 2);
            const canvas = document.createElement('canvas');
            canvas.width = size;
            canvas.height = size;
            const ctx = canvas.getContext('2d');
            ctx.imageSmoothingEnabled = true;
            ctx.imageSmoothingQuality = 'high';
            ctx.drawImage(img, sx, sy, side, side, 0, 0, size, size);
            canvas.toBlob((blob) => {
              URL.revokeObjectURL(objUrl);
              if (!blob) {
                reject(new Error('PNG 이미지 변환에 실패했습니다.'));
                return;
              }
              resolve(blob);
            }, 'image/png');
          } catch (err) {
            URL.revokeObjectURL(objUrl);
            reject(err);
          }
        };
        img.onerror = () => {
          URL.revokeObjectURL(objUrl);
          reject(new Error('이미지를 불러올 수 없습니다.'));
        };
        img.src = objUrl;
      });
    };

    const mcpEndpoints = computed(() => {
      const proto = window.location.protocol === 'https:' ? 'https:' : 'http:';
      const port = Number(system.value.mcp_port || 8100);
      const ipEntries = Object.entries(system.value.ip_addresses || {});
      const ipUrls = ipEntries.map(([iface, ip]) => ({
        iface,
        ip,
        mcp: `${proto}//${ip}:${port}/mcp`
      }));

      return { ipUrls };
    });

    const copyMcpUrl = async (url) => {
      try {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(url);
        } else {
          const ta = document.createElement('textarea');
          ta.value = url;
          document.body.appendChild(ta);
          ta.select();
          document.execCommand('copy');
          document.body.removeChild(ta);
        }
        copiedUrl.value = url;
        setTimeout(() => {
          if (copiedUrl.value === url) copiedUrl.value = '';
        }, 1800);
      } catch (err) {
        console.error('Failed to copy URL:', err);
      }
    };

    // SSH 원격 접속 관리 모달 상태
    const showSshModal = ref(false);
    const sshTargetState = ref(false);
    const sshPassword = ref('');
    const sshLoading = ref(false);
    const sshError = ref('');

    // 터미널 관련
    const terminalLogs = ref('');
    const taskRunning = ref(false);
    let ws = null;

    // 아이콘 렌더링 헬퍼 (lucide.createIcons()의 전역 DOM 교체 및 Vue VDOM 충돌 방지를 위해 createElement 사용)
    const iconSvgCache = {};
    let isRenderingIcons = false;
    const toLucidePascal = (name) =>
      String(name || '').replace(/(\w)(\w*)(_|-|\s*)/g, (_, a, b) => a.toUpperCase() + b.toLowerCase());

    const renderLucideSafely = () => {
      if (!window.lucide || isRenderingIcons) return;
      isRenderingIcons = true;
      try {
        const elements = document.querySelectorAll('i[data-lucide]');
        elements.forEach((el) => {
          const iconName = el.getAttribute('data-lucide');
          if (!iconName) return;
          if (el.getAttribute('data-rendered-icon') === iconName && el.querySelector('svg')) {
            return;
          }
          let svgHtml = iconSvgCache[iconName];
          if (!svgHtml) {
            const pascal = toLucidePascal(iconName);
            const iconDef = (window.lucide.icons && window.lucide.icons[pascal]) || window.lucide[pascal];
            if (iconDef && typeof window.lucide.createElement === 'function') {
              try {
                const svg = window.lucide.createElement(iconDef);
                if (svg) {
                  svg.setAttribute('width', '100%');
                  svg.setAttribute('height', '100%');
                  svg.setAttribute('class', `lucide lucide-${iconName}`);
                  svgHtml = svg.outerHTML;
                  iconSvgCache[iconName] = svgHtml;
                }
              } catch (e) {
                console.warn('Lucide render error:', iconName, e);
              }
            }
          }
          if (svgHtml) {
            el.innerHTML = svgHtml;
            el.setAttribute('data-rendered-icon', iconName);
          }
        });
      } finally {
        isRenderingIcons = false;
      }
    };

    const refreshIcons = () => {
      nextTick(() => {
        renderLucideSafely();
      });
    };

    // 1. Audio APIs
    let volumeTimeout = null;
    let lastVolumeChangeTime = 0;
    const lastSourceVolumeChangeTimes = {};
    const sourceVolumeTimeouts = {};

    const fetchAudioStatus = async () => {
      try {
        const res = await fetch('/api/audio/status');
        if (res.ok) {
          const data = await res.json();
          const prevSinkCount = audio.value.sinks ? audio.value.sinks.length : 0;
          const prevSourceCount = audio.value.sources ? audio.value.sources.length : 0;
          const prevMuted = audio.value.muted;

          // 사용자가 마스터 볼륨을 조작한 직후(1.5초 이내)에는 슬라이더 튕김 방지
          if (Date.now() - lastVolumeChangeTime < 1500) {
            data.volume = audio.value.volume;
          }

          // 사용자가 입력 소스 볼륨을 조작한 직후(1.5초 이내)에는 해당 소스 슬라이더 튕김 방지
          if (data.sources && audio.value.sources) {
            data.sources.forEach(newSrc => {
              const lastTime = lastSourceVolumeChangeTimes[newSrc.id] || 0;
              if (Date.now() - lastTime < 1500) {
                const existing = audio.value.sources.find(s => s.id === newSrc.id);
                if (existing) {
                  newSrc.volume = existing.volume;
                }
              }
            });
          }

          audio.value = data;
          if (
            (data.sinks && data.sinks.length !== prevSinkCount) ||
            (data.sources && data.sources.length !== prevSourceCount) ||
            data.muted !== prevMuted
          ) {
            refreshIcons();
          }
        }
      } catch (err) {
        console.error('Failed to fetch audio status:', err);
      }
    };

    const applyVolume = async () => {
      lastVolumeChangeTime = Date.now();
      if (volumeTimeout) {
        clearTimeout(volumeTimeout);
        volumeTimeout = null;
      }
      try {
        await fetch('/api/audio/volume', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ volume: parseInt(audio.value.volume) })
        });
      } catch (err) {
        console.error('Failed to set volume:', err);
      }
    };

    const onVolumeInput = () => {
      // 실시간 드래그 시 디바운스로 부드럽게 볼륨 반영
      lastVolumeChangeTime = Date.now();
      if (volumeTimeout) clearTimeout(volumeTimeout);
      volumeTimeout = setTimeout(() => {
        applyVolume();
      }, 120);
    };

    const setPresetVolume = async (val) => {
      audio.value.volume = val;
      await applyVolume();
    };

    const toggleMute = async () => {
      try {
        await fetch('/api/audio/mute', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ muted: !audio.value.muted })
        });
        audio.value.muted = !audio.value.muted;
        refreshIcons();
      } catch (err) {
        console.error('Failed to toggle mute:', err);
      }
    };

    const formatSampleRate = (rate) => {
      if (!rate) return '';
      const khz = Number(rate) / 1000;
      if (isNaN(khz) || khz <= 0) return '';
      return Number.isInteger(khz) ? `${khz} kHz` : `${parseFloat(khz.toFixed(1))} kHz`;
    };

    const toggleMono = async () => {
      if (isMonoLoading.value) return;
      isMonoLoading.value = true;
      try {
        const target = !audio.value.mono_enabled;
        const res = await fetch('/api/audio/mono', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ enabled: target })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || '모노/스테레오 전환에 실패했습니다.');
          return;
        }
        audio.value.mono_enabled = !!data.mono_enabled;
        await Promise.all([
          fetchAudioStatus(),
          fetchServices()
        ]);
        refreshIcons();
      } catch (err) {
        alert('모노/스테레오 전환 요청 실패: ' + err.message);
      } finally {
        isMonoLoading.value = false;
      }
    };

    const toggleAutoSwitch = async () => {
      if (isAutoSwitchLoading.value) return;
      isAutoSwitchLoading.value = true;
      try {
        const target = !audio.value.auto_switch_enabled;
        const res = await fetch('/api/audio/auto-switch', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ enabled: target })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || '자동 전환 설정 변경에 실패했습니다.');
          return;
        }
        audio.value.auto_switch_enabled = !!data.auto_switch_enabled;
        await fetchAudioStatus();
        refreshIcons();
      } catch (err) {
        alert('자동 전환 설정 요청 실패: ' + err.message);
      } finally {
        isAutoSwitchLoading.value = false;
      }
    };

    const controlTransport = async (action) => {
      if (isTransportLoading.value) return;
      isTransportLoading.value = true;
      try {
        const res = await fetch('/api/audio/transport', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action })
        });
        if (!res.ok) {
          const errData = await res.json().catch(() => ({}));
          console.warn('Transport control failed:', errData.detail || res.status);
        }
        await Promise.all([
          fetchAudioStatus(),
          fetchYouTubeStatus(),
          fetchRadioStatus()
        ]);
        refreshIcons();
      } catch (err) {
        console.error(`Failed to execute transport action ${action}:`, err);
      } finally {
        isTransportLoading.value = false;
      }
    };

    // 소스별 볼륨 제어 핸들러
    const onSourceVolumeInput = (src) => {
      lastSourceVolumeChangeTimes[src.id] = Date.now();
      if (sourceVolumeTimeouts[src.id]) {
        clearTimeout(sourceVolumeTimeouts[src.id]);
      }
      sourceVolumeTimeouts[src.id] = setTimeout(() => {
        applySourceVolume(src);
      }, 120);
    };

    const applySourceVolume = async (src) => {
      lastSourceVolumeChangeTimes[src.id] = Date.now();
      if (sourceVolumeTimeouts[src.id]) {
        clearTimeout(sourceVolumeTimeouts[src.id]);
        delete sourceVolumeTimeouts[src.id];
      }
      try {
        await fetch(`/api/audio/sources/${src.id}/volume`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ volume: parseInt(src.volume) })
        });
      } catch (err) {
        console.error(`Failed to set source volume for ${src.id}:`, err);
      }
    };

    const setSourcePresetVolume = async (src, val) => {
      src.volume = val;
      await applySourceVolume(src);
    };

    const toggleSourceMute = async (src) => {
      try {
        const targetMute = !src.muted;
        await fetch(`/api/audio/sources/${src.id}/mute`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ muted: targetMute })
        });
        src.muted = targetMute;
        refreshIcons();
      } catch (err) {
        console.error(`Failed to toggle source mute for ${src.id}:`, err);
      }
    };

    const setDefaultSink = async (id) => {
      try {
        await fetch('/api/audio/sink/default', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id })
        });
        await fetchAudioStatus();
      } catch (err) {
        console.error('Failed to set default sink:', err);
      }
    };

    // 2. Services APIs
    const fetchServices = async () => {
      try {
        const res = await fetch('/api/services');
        if (res.ok) {
          services.value = await res.json();
          refreshIcons();
        }
      } catch (err) {
        console.error('Failed to fetch services:', err);
      }
    };

    const clearAdminSession = () => {
      adminToken.value = '';
      adminAuthenticated.value = false;
      mcpAuthToken.value = '';
      sessionStorage.removeItem('musicbox_admin_token');
      if (isAdminTab(activeTab.value)) {
        activeTab.value = 'audio';
      }
      showPowerModal.value = false;
    };

    const getAdminHeaders = (extra = {}) => {
      const headers = { ...extra };
      if (adminToken.value) {
        headers['X-Admin-Token'] = adminToken.value;
      }
      return headers;
    };

    const fetchAdminAuthStatus = async () => {
      try {
        const res = await fetch('/api/system/admin/status', {
          headers: getAdminHeaders()
        });
        if (res.ok) {
          const data = await res.json();
          adminAuthenticated.value = !!data.authenticated;
          adminDefaultPassword.value = !!data.is_default_password;
          if (!data.authenticated && adminToken.value) {
            clearAdminSession();
          }
        }
      } catch (err) {
        console.error('Failed to fetch admin auth status:', err);
      }
    };

    const promptAdminUnlock = (action = null, msg = '') => {
      pendingAdminAction = action;
      adminLoginPassword.value = '';
      adminLoginError.value = msg;
      showAdminLoginModal.value = true;
      refreshIcons();
      nextTick(() => {
        const input = document.getElementById('admin-login-password-input');
        if (input) input.focus();
      });
    };

    const updateNavScrollable = () => {
      const el = navTabsRef.value;
      if (!el) return;
      isNavScrollable.value = el.scrollWidth > el.clientWidth + 2;
    };

    const onNavMouseMove = (e) => {
      if (!navPointerDown) return;
      const el = navTabsRef.value;
      if (!el) return;
      const dx = e.clientX - navDragStartX;
      if (!navDidDrag && Math.abs(dx) > 5) {
        navDidDrag = true;
        isNavDragging.value = true;
      }
      if (navDidDrag) {
        el.scrollLeft = navDragStartScrollLeft - dx;
        e.preventDefault();
      }
    };

    const onNavMouseUp = () => {
      if (!navPointerDown) return;
      navPointerDown = false;
      isNavDragging.value = false;
      window.removeEventListener('mousemove', onNavMouseMove);
      window.removeEventListener('mouseup', onNavMouseUp);
      if (navDidDrag) {
        setTimeout(() => {
          navDidDrag = false;
        }, 0);
      }
    };

    const onNavMouseDown = (e) => {
      if (e.button !== 0) return;
      const el = navTabsRef.value;
      if (!el || el.scrollWidth <= el.clientWidth + 1) return;
      navPointerDown = true;
      navDidDrag = false;
      navDragStartX = e.clientX;
      navDragStartScrollLeft = el.scrollLeft;
      window.addEventListener('mousemove', onNavMouseMove);
      window.addEventListener('mouseup', onNavMouseUp);
    };

    const onNavWheel = (e) => {
      const el = navTabsRef.value;
      if (!el || el.scrollWidth <= el.clientWidth + 1) return;
      if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
        e.preventDefault();
        el.scrollLeft += e.deltaY;
      }
    };

    const isTabDisabled = (tabId) => {
      return tabId === 'bluetooth' && bluetooth.value && bluetooth.value.available === false;
    };

    const selectTab = (tabId) => {
      if (navDidDrag || isTabDisabled(tabId)) return;
      if (isAdminTab(tabId) && !adminAuthenticated.value) {
        promptAdminUnlock({ type: 'tab', tabId });
        return;
      }
      activeTab.value = tabId;
    };

    const openPowerMenu = () => {
      if (!adminAuthenticated.value) {
        promptAdminUnlock({ type: 'power' });
        return;
      }
      showPowerModal.value = true;
    };

    const closeAdminLoginModal = () => {
      if (adminLoginLoading.value) return;
      showAdminLoginModal.value = false;
      adminLoginPassword.value = '';
      adminLoginError.value = '';
      pendingAdminAction = null;
    };

    const submitAdminLogin = async () => {
      if (adminLoginLoading.value) return;
      if (!adminLoginPassword.value) {
        adminLoginError.value = '관리자 암호를 입력해주세요.';
        return;
      }
      adminLoginLoading.value = true;
      adminLoginError.value = '';
      try {
        const res = await fetch('/api/system/admin/login', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ password: adminLoginPassword.value })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          adminLoginError.value = data.detail || '관리자 암호가 올바르지 않습니다.';
          return;
        }
        adminToken.value = data.token || '';
        sessionStorage.setItem('musicbox_admin_token', adminToken.value);
        adminAuthenticated.value = true;
        adminDefaultPassword.value = !!data.is_default_password;
        showAdminLoginModal.value = false;
        adminLoginPassword.value = '';

        const actionToRun = pendingAdminAction;
        pendingAdminAction = null;
        if (actionToRun) {
          if (actionToRun.type === 'tab') {
            activeTab.value = actionToRun.tabId;
            if (actionToRun.tabId === 'services') {
              if (system.value.mcp_auth_enabled) {
                fetchMcpToken();
              }
              if (system.value.wifi_enabled && system.value.wifi_manageable) {
                fetchWifiNetworks(false);
              }
            } else if (actionToRun.tabId === 'system') {
              fetchAppUpdateInfo(false);
            }
          } else if (actionToRun.type === 'power') {
            showPowerModal.value = true;
          } else if (actionToRun.type === 'hostname') {
            openHostnameModal();
          }
        }
        refreshIcons();
      } catch (err) {
        adminLoginError.value = '인증 요청 실패: ' + err.message;
      } finally {
        adminLoginLoading.value = false;
      }
    };

    const logoutAdmin = async () => {
      try {
        await fetch('/api/system/admin/logout', {
          method: 'POST',
          headers: getAdminHeaders()
        });
      } catch (err) {
        console.error('Admin logout error:', err);
      } finally {
        clearAdminSession();
        refreshIcons();
      }
    };

    const submitAdminPasswordChange = async () => {
      if (adminPassChangeLoading.value) return;
      adminPassChangeError.value = '';
      adminPassChangeSuccess.value = '';

      if (!adminCurPassInput.value || !adminNewPassInput.value) {
        adminPassChangeError.value = '현재 암호와 새 암호를 모두 입력해주세요.';
        return;
      }
      if (adminNewPassInput.value.length < 4 || adminNewPassInput.value.length > 128) {
        adminPassChangeError.value = '새 암호는 4~128자여야 합니다.';
        return;
      }
      if (adminNewPassInput.value !== adminConfirmPassInput.value) {
        adminPassChangeError.value = '새 암호와 확인 입력이 일치하지 않습니다.';
        return;
      }

      adminPassChangeLoading.value = true;
      try {
        const res = await fetch('/api/system/admin/password', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({
            current_password: adminCurPassInput.value,
            new_password: adminNewPassInput.value
          })
        });
        const data = await res.json().catch(() => ({}));
        if (res.status === 401 && data.detail === '관리자 인증이 필요합니다.') {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'system' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        if (!res.ok) {
          adminPassChangeError.value = data.detail || '관리자 암호 변경에 실패했습니다.';
          return;
        }
        if (data.token) {
          adminToken.value = data.token;
          sessionStorage.setItem('musicbox_admin_token', data.token);
        }
        adminDefaultPassword.value = false;
        system.value.admin_default_password = false;
        adminCurPassInput.value = '';
        adminNewPassInput.value = '';
        adminConfirmPassInput.value = '';
        adminPassChangeSuccess.value = '관리자 암호가 변경되었습니다.';
        refreshIcons();
      } catch (err) {
        adminPassChangeError.value = '요청 실패: ' + err.message;
      } finally {
        adminPassChangeLoading.value = false;
      }
    };

    const controlService = async (serviceId, action) => {
      if (!adminAuthenticated.value) {
        promptAdminUnlock({ type: 'tab', tabId: 'services' });
        return;
      }
      try {
        const res = await fetch(`/api/services/${serviceId}/${action}`, {
          method: 'POST',
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        if (res.ok) {
          await fetchServices();
        } else {
          const data = await res.json().catch(() => ({}));
          alert(data.detail || '서비스 제어에 실패했습니다.');
        }
      } catch (err) {
        alert('서비스 제어 실패: ' + err.message);
      }
    };

    // 3. Bluetooth APIs
    let isBluetoothFetching = false;
    const fetchBluetoothStatus = async () => {
      if (isBluetoothFetching) return;
      isBluetoothFetching = true;
      try {
        const res = await fetch('/api/bluetooth/status');
        if (res.ok) {
          const data = await res.json();
          bluetooth.value = data;
          if (data.available === false && activeTab.value === 'bluetooth') {
            activeTab.value = 'audio';
          }
          if (scannedDevices.value.length > 0 && Array.isArray(data.devices)) {
            const pairedSet = new Set(
              data.devices.filter(d => d.paired).map(d => (d.mac || '').toUpperCase())
            );
            if (pairedSet.size > 0) {
              scannedDevices.value = scannedDevices.value.filter(
                d => !pairedSet.has((d.mac || '').toUpperCase())
              );
            }
          }
          refreshIcons();
        }
      } catch (err) {
        console.error('Failed to fetch bluetooth:', err);
      } finally {
        isBluetoothFetching = false;
      }
    };

    const toggleBluetoothDiscoverable = async () => {
      try {
        const target = !bluetooth.value.discoverable;
        const res = await fetch('/api/bluetooth/discoverable', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ enabled: target })
        });
        if (res.ok) {
          bluetooth.value.discoverable = target;
          bluetooth.value.pairable = target;
          await fetchBluetoothStatus();
        }
      } catch (err) {
        console.error('Failed to toggle discoverable:', err);
      }
    };

    const connectBluetoothDevice = async (mac) => {
      try {
        const res = await fetch('/api/bluetooth/connect', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mac })
        });
        if (!res.ok) throw new Error(await res.text());
        await fetchBluetoothStatus();
      } catch (err) {
        alert('블루투스 연결 실패: ' + err.message);
      }
    };

    const disconnectBluetoothDevice = async (mac) => {
      try {
        await fetch('/api/bluetooth/disconnect', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mac })
        });
        await fetchBluetoothStatus();
      } catch (err) {
        alert('연결 해제 실패: ' + err.message);
      }
    };

    const removeBluetoothDevice = async (mac) => {
      if (!confirm('이 블루투스 기기를 목록에서 삭제하시겠습니까?')) return;
      try {
        await fetch('/api/bluetooth/remove', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mac })
        });
        await fetchBluetoothStatus();
      } catch (err) {
        alert('기기 삭제 실패: ' + err.message);
      }
    };

    const scanBluetoothDevices = async () => {
      isScanning.value = true;
      hasScanned.value = true;
      scannedDevices.value = [];
      try {
        const res = await fetch('/api/bluetooth/scan', {
          method: 'POST'
        });
        if (res.ok) {
          const data = await res.json();
          scannedDevices.value = data.devices || [];
          refreshIcons();
        } else {
          alert('주변 기기 검색 실패: ' + (await res.text()));
        }
      } catch (err) {
        alert('주변 기기 검색 중 오류 발생: ' + err.message);
      } finally {
        isScanning.value = false;
        refreshIcons();
      }
    };

    const pairAndConnectDevice = async (mac) => {
      isPairingMac.value = mac;
      try {
        const res = await fetch('/api/bluetooth/pair', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mac })
        });
        const data = await res.json();
        if (!res.ok) {
          throw new Error(data.detail || '페어링에 실패했습니다.');
        }

        if (data.status === 'connected') {
          scannedDevices.value = scannedDevices.value.filter(d => d.mac !== mac);
        } else if (data.message) {
          alert(data.message);
        }
        await fetchBluetoothStatus();
      } catch (err) {
        alert(err.message);
      } finally {
        isPairingMac.value = null;
        refreshIcons();
      }
    };

    // 4. App Self-Update (GitHub Releases) & APT Updates
    const stopAppUpdatePolling = () => {
      if (appUpdatePollTimer) {
        clearInterval(appUpdatePollTimer);
        appUpdatePollTimer = null;
      }
    };

    const pollAfterAppRestart = (targetVersion) => {
      stopAppUpdatePolling();
      appUpdateReconnecting.value = true;
      let attempts = 0;
      const checkRestart = async () => {
        attempts += 1;
        try {
          const res = await fetch('/api/system/info', { cache: 'no-store' });
          if (res.ok) {
            const data = await res.json().catch(() => ({}));
            if (!targetVersion || data.app_version === targetVersion || attempts >= 4) {
              stopAppUpdatePolling();
              appUpdateReconnecting.value = false;
              appUpdateApplying.value = false;
              showToast('업데이트가 완료되어 화면을 새로고침합니다.', 'success', 3000);
              setTimeout(() => window.location.reload(), 600);
              return;
            }
          }
        } catch (_) {
          // Server is restarting; keep polling
        }
        if (attempts >= 40) {
          stopAppUpdatePolling();
          appUpdateReconnecting.value = false;
          appUpdateApplying.value = false;
          showToast('서버 재시작 응답이 지연되고 있습니다. 잠시 후 새로고침하세요.', 'warning', 7000);
        }
      };
      appUpdatePollTimer = setInterval(checkRestart, 1500);
    };

    const startAppUpdatePolling = (targetVersion) => {
      stopAppUpdatePolling();
      appUpdatePollTimer = setInterval(async () => {
        try {
          const res = await fetch('/api/updates/app', { cache: 'no-store' });
          if (!res.ok) {
            if ([502, 503, 504].includes(res.status) && (appUpdateApplying.value || appUpdateJob.value.state === 'running' || appUpdateJob.value.state === 'restarting')) {
              pollAfterAppRestart(targetVersion);
            }
            return;
          }
          const data = await res.json();
          if (data && data.info) appUpdateInfo.value = data.info;
          if (data && data.job) appUpdateJob.value = data.job;
          refreshIcons();
          const st = appUpdateJob.value.state;
          const nextTarget = targetVersion || appUpdateJob.value.target_version || appUpdateInfo.value.latest_version || '';
          if (st === 'restarting') {
            pollAfterAppRestart(nextTarget);
          } else if (st === 'completed') {
            stopAppUpdatePolling();
            appUpdateApplying.value = false;
            showToast(appUpdateJob.value.message || '프로그램 업데이트가 완료되었습니다.', 'success', 6000);
          } else if (st === 'up_to_date') {
            stopAppUpdatePolling();
            appUpdateApplying.value = false;
            showToast(appUpdateJob.value.message || '이미 최신 버전입니다.', 'info', 4000);
          } else if (st === 'failed') {
            stopAppUpdatePolling();
            appUpdateApplying.value = false;
            showToast(appUpdateJob.value.message || '프로그램 업데이트에 실패했습니다.', 'error', 7000);
          }
        } catch (_) {
          if (appUpdateApplying.value || appUpdateJob.value.state === 'running' || appUpdateJob.value.state === 'restarting') {
            pollAfterAppRestart(targetVersion);
          }
        }
      }, 1500);
    };

    const fetchAppUpdateInfo = async (refresh = false) => {
      appUpdateChecking.value = true;
      try {
        const url = refresh ? '/api/updates/app?refresh=1' : '/api/updates/app';
        const res = await fetch(url, { cache: 'no-store' });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          showToast(data.detail || '프로그램 업데이트 확인에 실패했습니다.', 'error', 5000);
          return;
        }
        if (data && data.info) appUpdateInfo.value = data.info;
        if (data && data.job) appUpdateJob.value = data.job;
        const st = appUpdateJob.value.state;
        if (st === 'running' || st === 'restarting') {
          startAppUpdatePolling(appUpdateJob.value.target_version || appUpdateInfo.value.latest_version || '');
        }
        refreshIcons();
      } catch (err) {
        showToast('프로그램 업데이트 확인 중 오류가 발생했습니다: ' + err.message, 'error', 5000);
      } finally {
        appUpdateChecking.value = false;
      }
    };

    const applyAppUpdate = async () => {
      if (!adminAuthenticated.value) {
        promptAdminUnlock({ type: 'tab', tabId: 'system' });
        return;
      }
      const target = appUpdateInfo.value.latest_version || '';
      if (!confirm(`v${target} 버전으로 프로그램 업데이트를 진행할까요?\nSHA-256 검증 후 실행 파일이 교체되며 서비스가 재시작됩니다.`)) {
        return;
      }
      appUpdateApplying.value = true;
      try {
        const res = await fetch('/api/updates/app/apply', {
          method: 'POST',
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          appUpdateApplying.value = false;
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'system' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          appUpdateApplying.value = false;
          showToast(data.detail || '프로그램 업데이트 시작에 실패했습니다.', 'error', 6000);
          return;
        }
        appUpdateJob.value = data;
        refreshIcons();
        if (data.state === 'completed') {
          appUpdateApplying.value = false;
          showToast(data.message || '프로그램 업데이트가 완료되었습니다.', 'success', 5000);
          return;
        }
        showToast('프로그램 업데이트를 시작했습니다.', 'info', 4000);
        startAppUpdatePolling(target);
      } catch (err) {
        appUpdateApplying.value = false;
        showToast('프로그램 업데이트 요청 중 오류가 발생했습니다: ' + err.message, 'error', 6000);
      }
    };

    // Updates & WebSocket Runner
    const fetchUpdateStatus = async () => {
      try {
        const res = await fetch('/api/updates/status');
        if (res.ok) {
          const data = await res.json();
          updates.value = data;
          // 탭 뱃지 갱신 (시스템 정보 탭)
          const sysTab = tabs.value.find(t => t.id === 'system');
          if (sysTab) {
            sysTab.badge = data.upgradable_count;
          }
          refreshIcons();
        }
      } catch (err) {
        console.error('Failed to fetch update status:', err);
      }
    };

    const runTerminalTask = (action) => {
      if (taskRunning.value) return;

      taskRunning.value = true;
      terminalLogs.value = `>>> [작업 시작: ${action}]\n`;

      const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
      const wsUrl = `${protocol}//${window.location.host}/api/updates/ws/run`;

      ws = new WebSocket(wsUrl);

      ws.onopen = () => {
        ws.send(JSON.stringify({ action, token: adminToken.value }));
      };

      ws.onmessage = (event) => {
        const msg = JSON.parse(event.data);
        if (msg.type === 'start') {
          terminalLogs.value += `$ ${msg.command}\n----------------------------------------\n`;
        } else if (msg.type === 'log') {
          terminalLogs.value += msg.data;
          nextTick(() => {
            if (termOutput.value) {
              termOutput.value.scrollTop = termOutput.value.scrollHeight;
            }
          });
        } else if (msg.type === 'done') {
          terminalLogs.value += `\n----------------------------------------\n>>> 작업 완료 (코드: ${msg.returncode})\n`;
          if (msg.reboot_required) {
            const pkgText = (msg.reboot_required_pkgs && msg.reboot_required_pkgs.length > 0)
              ? ` (${msg.reboot_required_pkgs.join(', ')})`
              : '';
            terminalLogs.value += `⚠️ 변경 사항을 적용하려면 시스템 재부팅이 필요합니다.${pkgText}\n`;
          }
          taskRunning.value = false;
          fetchUpdateStatus();
          nextTick(() => {
            if (termOutput.value) {
              termOutput.value.scrollTop = termOutput.value.scrollHeight;
            }
          });
          if (action === 'apk_upgrade' && msg.reboot_required) {
            alert('업그레이드가 완료되었습니다.\n커널 또는 주요 시스템 패키지가 업데이트되어 재부팅이 필요합니다.\n상단 안내 배너의 [지금 재부팅] 버튼 또는 전원 메뉴를 이용해 주세요.');
          }
        } else if (msg.type === 'error') {
          terminalLogs.value += `\n[오류 발생]: ${msg.message}\n`;
          taskRunning.value = false;
          if (msg.code === 'auth_required') {
            clearAdminSession();
            promptAdminUnlock({ type: 'tab', tabId: 'system' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          }
        }
      };

      ws.onerror = (err) => {
        terminalLogs.value += `\n[WebSocket 오류 발생]\n`;
        taskRunning.value = false;
      };

      ws.onclose = () => {
        taskRunning.value = false;
      };
    };

    // 5. System APIs
    const fetchSystemInfo = async () => {
      try {
        const res = await fetch('/api/system/info');
        if (res.ok) {
          const prevTempNull = system.value.cpu_temp === null;
          const prevServerMode = system.value.server_mode;
          const prevAppIcon = system.value.app_icon;
          const prevAppIconVer = system.value.app_icon_version;
          const prevWifiAvail = system.value.wifi_available;
          const prevWifiEnabled = system.value.wifi_enabled;
          const data = await res.json();
          system.value = data;
          applyFavicon(data.app_icon || 'music', data.app_icon_version || '');
          if (typeof data.admin_default_password === 'boolean') {
            adminDefaultPassword.value = data.admin_default_password;
          }
          if (!webPortEditing.value && !webPortLoading.value && data.app_port) {
            webPortInput.value = data.app_port;
          }
          if (!mcpPortEditing.value && !mcpPortLoading.value && data.mcp_port) {
            mcpPortInput.value = data.mcp_port;
          }
          if (activeTab.value === 'services' && adminAuthenticated.value && data.mcp_auth_enabled && !mcpAuthToken.value) {
            fetchMcpToken();
          }
          if (
            (data.cpu_temp === null) !== prevTempNull ||
            data.server_mode !== prevServerMode ||
            data.app_icon !== prevAppIcon ||
            data.app_icon_version !== prevAppIconVer ||
            data.wifi_available !== prevWifiAvail ||
            data.wifi_enabled !== prevWifiEnabled
          ) {
            refreshIcons();
          }
        }
      } catch (err) {
        console.error('Failed to fetch system info:', err);
      }
    };

    const fetchLicenses = async () => {
      try {
        const res = await fetch('/api/system/licenses');
        if (res.ok) {
          licenses.value = await res.json();
        }
      } catch (err) {
        console.error('Failed to fetch licenses:', err);
      }
    };

    const triggerSystemAction = async (action) => {
      if (!adminAuthenticated.value) {
        promptAdminUnlock({ type: 'power' });
        return;
      }
      const confirmText = action === 'reboot' ? '시스템을 재부팅하시겠습니까?' : '시스템을 완전히 종료하시겠습니까?';
      if (!confirm(confirmText)) return;

      try {
        const res = await fetch(`/api/system/${action}`, {
          method: 'POST',
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'power' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || '작업 실패');
          return;
        }
        alert(action === 'reboot' ? '재부팅 명령이 전송되었습니다. 잠시 후 새로고침하세요.' : '시스템 종료 명령이 전송되었습니다.');
        showPowerModal.value = false;
      } catch (err) {
        alert('작업 실패: ' + err.message);
      }
    };

    // SSH 원격 접속 제어
    const openSshModal = (targetState) => {
      sshTargetState.value = targetState;
      sshPassword.value = '';
      sshError.value = '';
      showSshModal.value = true;
      nextTick(() => {
        const input = document.getElementById('ssh-password-input');
        if (input) input.focus();
      });
    };

    const closeSshModal = () => {
      if (sshLoading.value) return;
      showSshModal.value = false;
      sshPassword.value = '';
      sshError.value = '';
    };

    const submitSshToggle = async () => {
      if (!sshPassword.value) {
        sshError.value = '비밀번호를 입력해주세요.';
        return;
      }
      sshLoading.value = true;
      sshError.value = '';
      try {
        const res = await fetch('/api/system/ssh', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            enabled: sshTargetState.value,
            password: sshPassword.value
          })
        });
        const data = await res.json();
        if (!res.ok) {
          sshError.value = data.detail || 'SSH 설정 변경에 실패했습니다.';
          sshLoading.value = false;
          return;
        }
        system.value.ssh_active = data.ssh_active;
        system.value.ssh_enabled = data.ssh_enabled;
        showSshModal.value = false;
        sshPassword.value = '';
        await fetchSystemInfo();
        refreshIcons();
      } catch (err) {
        sshError.value = '요청 중 오류가 발생했습니다: ' + err.message;
      } finally {
        sshLoading.value = false;
      }
    };

    const clearPendingCustomIcon = () => {
      if (customIconPreviewUrl.value && customIconPreviewUrl.value.startsWith('blob:')) {
        URL.revokeObjectURL(customIconPreviewUrl.value);
      }
      customIconPreviewUrl.value = '';
      pendingCustomIconBlob = null;
    };

    const selectPresetIcon = (iconId) => {
      clearPendingCustomIcon();
      hostnameIconInput.value = iconId;
      refreshIcons();
    };

    const triggerCustomIconPicker = () => {
      const el = document.getElementById('custom-icon-file-input');
      if (el) {
        el.value = '';
        el.click();
      }
    };

    const onCustomIconFileChange = async (event) => {
      const file = event?.target?.files?.[0];
      if (!file) return;
      hostnameError.value = '';
      try {
        const pngBlob = await resizeImageToSquarePNG(file, 256);
        clearPendingCustomIcon();
        pendingCustomIconBlob = pngBlob;
        customIconPreviewUrl.value = URL.createObjectURL(pngBlob);
        hostnameIconInput.value = 'custom';
      } catch (err) {
        hostnameError.value = err.message || '이미지 처리에 실패했습니다.';
      }
    };

    // 호스트 이름 및 아이콘 변경 모달 제어 (대시보드 관리자 세션 기반)
    const openHostnameModal = () => {
      if (!adminAuthenticated.value) {
        promptAdminUnlock({ type: 'hostname' });
        return;
      }
      clearPendingCustomIcon();
      hostnameInput.value = hasCapability('hostname_control')
        ? (system.value.hostname || '')
        : (system.value.display_name || system.value.hostname || '');
      hostnameIconInput.value = system.value.app_icon || 'music';
      hostnameError.value = '';
      showHostnameModal.value = true;
      refreshIcons();
      nextTick(() => {
        const input = document.getElementById('hostname-edit-input');
        if (input) {
          input.focus();
          input.select();
        }
      });
    };

    const closeHostnameModal = () => {
      if (hostnameLoading.value) return;
      clearPendingCustomIcon();
      showHostnameModal.value = false;
      hostnameError.value = '';
    };

    const submitHostnameChange = async () => {
      const canRenameHost = hasCapability('hostname_control');
      const nextName = canRenameHost
        ? (hostnameInput.value || '').trim().toLowerCase()
        : (hostnameInput.value || '').trim();
      const currentName = canRenameHost
        ? (system.value.hostname || '').trim().toLowerCase()
        : (system.value.display_name || system.value.hostname || '').trim();
      const nextIcon = hostnameIconInput.value || 'music';
      const currentIcon = system.value.app_icon || 'music';

      const nameChanged = nextName !== currentName;
      const customUploadPending = !!pendingCustomIconBlob;
      const iconChanged = customUploadPending || (nextIcon !== 'custom' && nextIcon !== currentIcon);

      if (!nextName) {
        hostnameError.value = canRenameHost ? '새 호스트 이름을 입력해주세요.' : '새 기기 이름을 입력해주세요.';
        return;
      }
      if (!nameChanged && !iconChanged) {
        clearPendingCustomIcon();
        showHostnameModal.value = false;
        return;
      }

      hostnameLoading.value = true;
      hostnameError.value = '';
      try {
        if (customUploadPending) {
          const form = new FormData();
          form.append('file', pendingCustomIconBlob, 'custom_icon.png');
          const uploadRes = await fetch('/api/system/icon/upload', {
            method: 'POST',
            headers: getAdminHeaders(),
            body: form
          });
          if (uploadRes.status === 401) {
            showHostnameModal.value = false;
            clearAdminSession();
            promptAdminUnlock({ type: 'hostname' }, '세션이 만료되었습니다. 다시 인증해주세요.');
            return;
          }
          const uploadData = await uploadRes.json().catch(() => ({}));
          if (!uploadRes.ok) {
            hostnameError.value = uploadData.detail || '커스텀 아이콘 업로드에 실패했습니다.';
            return;
          }
          system.value.app_icon = uploadData.app_icon || 'custom';
          system.value.app_icon_version = uploadData.app_icon_version || `${Date.now()}`;
          applyFavicon(system.value.app_icon, system.value.app_icon_version);
          clearPendingCustomIcon();
        } else if (iconChanged) {
          const iconRes = await fetch('/api/system/icon', {
            method: 'POST',
            headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
            body: JSON.stringify({ icon: nextIcon })
          });
          if (iconRes.status === 401) {
            showHostnameModal.value = false;
            clearAdminSession();
            promptAdminUnlock({ type: 'hostname' }, '세션이 만료되었습니다. 다시 인증해주세요.');
            return;
          }
          const iconData = await iconRes.json().catch(() => ({}));
          if (!iconRes.ok) {
            hostnameError.value = iconData.detail || '아이콘 변경에 실패했습니다.';
            return;
          }
          system.value.app_icon = iconData.app_icon || nextIcon;
          system.value.app_icon_version = iconData.app_icon_version || `${Date.now()}`;
          applyFavicon(system.value.app_icon, system.value.app_icon_version);
          refreshIcons();
        }

        if (nameChanged) {
          const endpoint = canRenameHost ? '/api/system/hostname' : '/api/system/device-name';
          const payload = canRenameHost ? { hostname: nextName } : { name: nextName };
          const res = await fetch(endpoint, {
            method: 'POST',
            headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
            body: JSON.stringify(payload)
          });
          if (res.status === 401) {
            showHostnameModal.value = false;
            clearAdminSession();
            promptAdminUnlock({ type: 'hostname' }, '세션이 만료되었습니다. 다시 인증해주세요.');
            return;
          }
          const data = await res.json().catch(() => ({}));
          if (!res.ok) {
            hostnameError.value = data.detail || (canRenameHost ? '호스트 이름 변경에 실패했습니다.' : '기기 이름 변경에 실패했습니다.');
            return;
          }
          if (canRenameHost) {
            system.value.hostname = data.hostname || nextName;
            system.value.display_name = data.hostname || nextName;
          } else {
            system.value.display_name = data.display_name || nextName;
          }
        }

        showHostnameModal.value = false;
        await fetchSystemInfo();
        refreshIcons();
      } catch (err) {
        hostnameError.value = '요청 중 오류가 발생했습니다: ' + err.message;
      } finally {
        hostnameLoading.value = false;
      }
    };

    const fetchWifiNetworks = async (rescan = false) => {
      if (!adminAuthenticated.value || !system.value.wifi_enabled || !system.value.wifi_manageable) return;
      wifiScanLoading.value = true;
      if (rescan) wifiError.value = '';
      try {
        const res = await fetch(`/api/system/wifi/networks?rescan=${rescan ? '1' : '0'}`, {
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          clearAdminSession();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          wifiError.value = data.detail || 'Wi-Fi 목록 조회에 실패했습니다.';
          return;
        }
        wifiNetworks.value = Array.isArray(data.networks) ? data.networks : [];
        if (typeof data.active_ssid === 'string') {
          system.value.wifi_ssid = data.active_ssid;
          system.value.wifi_signal = data.active_signal || 0;
        }
        refreshIcons();
      } catch (err) {
        wifiError.value = 'Wi-Fi 목록 조회 오류: ' + err.message;
      } finally {
        wifiScanLoading.value = false;
      }
    };

    const scanWifiNetworks = (rescan = true) => fetchWifiNetworks(rescan);

    const openWifiConnectPrompt = (ssid) => {
      selectedWifiSsid.value = ssid;
      wifiPasswordInput.value = '';
      wifiError.value = '';
      nextTick(() => {
        const el = document.getElementById('wifi-connect-password-input');
        if (el) el.focus();
      });
    };

    const cancelWifiConnectPrompt = () => {
      selectedWifiSsid.value = '';
      wifiPasswordInput.value = '';
    };

    const connectWifi = async (ssid, password, hidden = false) => {
      const targetSsid = (ssid || '').trim();
      if (!targetSsid || wifiConnectLoading.value) return;
      wifiConnectLoading.value = true;
      wifiError.value = '';
      try {
        const res = await fetch('/api/system/wifi/connect', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({
            ssid: targetSsid,
            password: password || '',
            hidden: !!hidden
          })
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          wifiError.value = data.detail || 'Wi-Fi 연결에 실패했습니다.';
          return;
        }
        selectedWifiSsid.value = '';
        wifiPasswordInput.value = '';
        showHiddenWifiForm.value = false;
        hiddenWifiSsid.value = '';
        hiddenWifiPassword.value = '';
        await fetchSystemInfo();
        await fetchWifiNetworks(false);
        refreshIcons();
      } catch (err) {
        wifiError.value = 'Wi-Fi 연결 요청 실패: ' + err.message;
      } finally {
        wifiConnectLoading.value = false;
      }
    };

    const disconnectWifi = async () => {
      if (wifiConnectLoading.value) return;
      const ifaces = Object.keys(system.value.ip_addresses || {});
      const hasWired = ifaces.some((name) => !/^(wl|docker|br-|veth|tailscale|wg|lo)/i.test(name));
      if (!hasWired && !confirm('⚠️ 유선 랜 IP가 감지되지 않았습니다.\nWi-Fi 연결을 해제하면 대시보드 접속이 끊어질 수 있습니다. 계속하시겠습니까?')) {
        return;
      }
      wifiConnectLoading.value = true;
      wifiError.value = '';
      try {
        const res = await fetch('/api/system/wifi/disconnect', {
          method: 'POST',
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          wifiError.value = data.detail || 'Wi-Fi 연결 해제에 실패했습니다.';
          return;
        }
        await fetchSystemInfo();
        await fetchWifiNetworks(false);
        refreshIcons();
      } catch (err) {
        wifiError.value = 'Wi-Fi 연결 해제 실패: ' + err.message;
      } finally {
        wifiConnectLoading.value = false;
      }
    };

    const forgetWifi = async (ssid) => {
      if (!ssid || wifiConnectLoading.value) return;
      if (!confirm(`저장된 Wi-Fi 네트워크 '${ssid}'을(를) 삭제하시겠습니까?`)) return;
      wifiConnectLoading.value = true;
      wifiError.value = '';
      try {
        const res = await fetch('/api/system/wifi/forget', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ ssid })
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          wifiError.value = data.detail || '저장된 Wi-Fi 삭제에 실패했습니다.';
          return;
        }
        await fetchSystemInfo();
        await fetchWifiNetworks(false);
        refreshIcons();
      } catch (err) {
        wifiError.value = '저장된 Wi-Fi 삭제 실패: ' + err.message;
      } finally {
        wifiConnectLoading.value = false;
      }
    };

    const toggleWifi = async (target) => {
      if (wifiLoading.value) return;
      if (!target) {
        const ifaces = Object.keys(system.value.ip_addresses || {});
        const hasWired = ifaces.some((name) => !/^(wl|docker|br-|veth|tailscale|wg|lo)/i.test(name));
        const confirmMsg = hasWired
          ? 'Wi-Fi를 끄시겠습니까? 유선 네트워크 연결은 유지됩니다.'
          : '⚠️ 유선 랜 IP가 감지되지 않았습니다.\nWi-Fi로만 접속 중인 경우 Wi-Fi를 끄면 대시보드 연결이 즉시 끊어집니다.\n정말 Wi-Fi를 끄시겠습니까?';
        if (!confirm(confirmMsg)) return;
      }
      wifiLoading.value = true;
      wifiError.value = '';
      try {
        const res = await fetch('/api/system/wifi', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ enabled: !!target })
        });
        if (res.status === 401) {
          clearAdminSession();
          promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'Wi-Fi 상태 변경에 실패했습니다.');
          return;
        }
        system.value.wifi_enabled = !!data.wifi_enabled;
        await fetchSystemInfo();
        if (system.value.wifi_enabled && system.value.wifi_manageable) {
          await fetchWifiNetworks(false);
        } else {
          wifiNetworks.value = [];
        }
        refreshIcons();
      } catch (err) {
        alert('Wi-Fi 상태 변경 요청 실패: ' + err.message);
      } finally {
        wifiLoading.value = false;
      }
    };

    // MCP 서버 On/Off, 포트 및 Bearer 토큰 제어 (대시보드 관리자 세션 기반)
    const fetchMcpToken = async () => {
      if (!adminAuthenticated.value) return;
      try {
        const res = await fetch('/api/mcp/token', {
          headers: getAdminHeaders()
        });
        if (res.ok) {
          const data = await res.json();
          system.value.mcp_auth_enabled = !!data.auth_enabled;
          mcpAuthToken.value = data.auth_token || '';
        }
      } catch (err) {
        console.error('Failed to fetch MCP token:', err);
      }
    };

    const copyMcpToken = async () => {
      if (!mcpAuthToken.value) return;
      try {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(mcpAuthToken.value);
        } else {
          const ta = document.createElement('textarea');
          ta.value = mcpAuthToken.value;
          ta.style.position = 'fixed';
          ta.style.opacity = '0';
          document.body.appendChild(ta);
          ta.select();
          document.execCommand('copy');
          document.body.removeChild(ta);
        }
        copiedToken.value = true;
        refreshIcons();
        setTimeout(() => {
          copiedToken.value = false;
          refreshIcons();
        }, 1800);
      } catch (err) {
        alert('복사 실패: ' + err.message);
      }
    };

    const _applyMcpResponse = async (data) => {
      if (typeof data.enabled === 'boolean') {
        system.value.mcp_enabled = data.enabled;
      }
      if (data.port) {
        system.value.mcp_port = data.port;
        mcpPortInput.value = data.port;
        mcpPortEditing.value = false;
      }
      if (typeof data.auth_enabled === 'boolean') {
        system.value.mcp_auth_enabled = data.auth_enabled;
      }
      if (typeof data.auth_token === 'string') {
        mcpAuthToken.value = data.auth_token;
      }
      await fetchSystemInfo();
      refreshIcons();
    };

    const _handleMcpAdmin401 = () => {
      clearAdminSession();
      promptAdminUnlock({ type: 'tab', tabId: 'services' }, '세션이 만료되었습니다. 다시 인증해주세요.');
    };

    const toggleMcpServer = async (targetState) => {
      if (mcpToggleLoading.value) return;
      mcpToggleLoading.value = true;
      try {
        const res = await fetch('/api/mcp/toggle', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ enabled: !!targetState })
        });
        if (res.status === 401) {
          _handleMcpAdmin401();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'MCP 서버 상태 변경에 실패했습니다.');
          return;
        }
        await _applyMcpResponse(data);
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        mcpToggleLoading.value = false;
      }
    };

    const applyWebPort = async () => {
      if (webPortLoading.value) return;
      const parsed = parseInt(webPortInput.value, 10);
      if (Number.isNaN(parsed) || parsed < 1024 || parsed > 65535) {
        showToast('웹 대시보드 포트 번호는 1024 ~ 65535 사이의 숫자를 입력해주세요.', 'error', 5000);
        webPortInput.value = system.value.app_port || 8000;
        return;
      }
      const prevAppPort = Number(system.value.app_port || 8000);
      if (parsed === prevAppPort) {
        showToast('현재 사용 중인 포트와 동일합니다.', 'info', 4000);
        return;
      }
      webPortLoading.value = true;
      try {
        const res = await fetch('/api/system/port', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ port: parsed })
        });
        if (res.status === 401) {
          adminAuthenticated.value = false;
          adminToken.value = '';
          sessionStorage.removeItem('musicbox_admin_token');
          openAdminLoginModal(() => applyWebPort());
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          showToast(data.detail || '웹 대시보드 포트 변경에 실패했습니다.', 'error', 6000);
          webPortInput.value = prevAppPort;
          return;
        }
        const serverPrevPort = Number(data.previous_port || prevAppPort);
        const curBrowserPort = window.location.port
          ? parseInt(window.location.port, 10)
          : (window.location.protocol === 'https:' ? 443 : 80);
        system.value.app_port = parsed;
        webPortInput.value = parsed;

        if (curBrowserPort === serverPrevPort) {
          showToast(`웹 포트가 ${parsed}번으로 변경되었습니다. 약 2초 후 새 주소로 자동 이동합니다...`, 'success', 4000);
          const rawHost = window.location.hostname || 'localhost';
          const host = rawHost.includes(':') && !rawHost.startsWith('[') ? `[${rawHost}]` : rawHost;
          const nextUrl = `${window.location.protocol}//${host}:${parsed}${window.location.pathname}${window.location.search}${window.location.hash}`;
          setTimeout(() => {
            window.location.href = nextUrl;
          }, 2000);
        } else {
          showToast(`백엔드 포트가 ${parsed}번으로 변경되었습니다. 새 주소(포트 ${parsed})로 접속하세요.`, 'warning', 10000);
        }
      } catch (err) {
        showToast('요청 중 오류가 발생했습니다: ' + err.message, 'error', 6000);
        webPortInput.value = prevAppPort;
      } finally {
        webPortLoading.value = false;
      }
    };

    const applyMcpPort = async () => {
      if (mcpPortLoading.value) return;
      const parsed = parseInt(mcpPortInput.value, 10);
      if (Number.isNaN(parsed) || parsed < 1024 || parsed > 65535) {
        alert('MCP 포트 번호는 1024 ~ 65535 사이의 숫자를 입력해주세요.');
        mcpPortInput.value = system.value.mcp_port || 8100;
        return;
      }
      if (parsed === Number(system.value.mcp_port || 8100)) {
        mcpPortEditing.value = false;
        return;
      }
      mcpPortLoading.value = true;
      try {
        const res = await fetch('/api/mcp/port', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ port: parsed })
        });
        if (res.status === 401) {
          _handleMcpAdmin401();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'MCP 포트 변경에 실패했습니다.');
          mcpPortInput.value = system.value.mcp_port || 8100;
          return;
        }
        await _applyMcpResponse(data);
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
        mcpPortInput.value = system.value.mcp_port || 8100;
      } finally {
        mcpPortLoading.value = false;
      }
    };

    const toggleMcpAuth = async (targetState) => {
      if (mcpAuthLoading.value) return;
      mcpAuthLoading.value = true;
      try {
        const res = await fetch('/api/mcp/auth', {
          method: 'POST',
          headers: getAdminHeaders({ 'Content-Type': 'application/json' }),
          body: JSON.stringify({ enabled: !!targetState })
        });
        if (res.status === 401) {
          _handleMcpAdmin401();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'MCP 토큰 인증 설정 변경에 실패했습니다.');
          return;
        }
        await _applyMcpResponse(data);
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        mcpAuthLoading.value = false;
      }
    };

    const regenerateMcpToken = async () => {
      if (mcpAuthLoading.value) return;
      if (!confirm('기존 MCP Bearer 토큰은 즉시 무효화됩니다. 새 토큰을 발급하시겠습니까?')) return;
      mcpAuthLoading.value = true;
      try {
        const res = await fetch('/api/mcp/token/regenerate', {
          method: 'POST',
          headers: getAdminHeaders()
        });
        if (res.status === 401) {
          _handleMcpAdmin401();
          return;
        }
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'MCP 토큰 재발급에 실패했습니다.');
          return;
        }
        await _applyMcpResponse(data);
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        mcpAuthLoading.value = false;
      }
    };

    // 6. 인터넷 라디오 APIs
    const fetchRadioChannels = async () => {
      try {
        const res = await fetch('/api/radio/channels');
        if (res.ok) {
          radioChannels.value = await res.json();
          refreshIcons();
        }
      } catch (err) {
        console.error('라디오 채널 목록 조회 실패:', err);
      }
    };

    const fetchRadioStatus = async () => {
      try {
        const res = await fetch('/api/radio/status');
        if (res.ok) {
          const data = await res.json();
          if (Date.now() - lastRadioVolumeChangeTime > 3000) {
            radioStatus.value.volume = data.volume;
          }
          radioStatus.value.is_playing = data.is_playing;
          radioStatus.value.current_channel_id = data.current_channel_id;
          radioStatus.value.current_channel_name = data.current_channel_name;
          radioStatus.value.current_broadcaster = data.current_broadcaster;
          radioStatus.value.muted = data.muted;
        }
      } catch (err) {
        console.error('라디오 상태 조회 실패:', err);
      }
    };

    const playRadioChannel = async (channelId) => {
      if (radioActionLoadingId.value) return;
      radioActionLoadingId.value = channelId;
      try {
        const res = await fetch('/api/radio/play', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ channel_id: channelId })
        });
        const data = await res.json();
        if (!res.ok) {
          alert(data.detail || '라디오 재생 시작에 실패했습니다.');
        } else {
          await fetchRadioStatus();
          await fetchAudioStatus();
        }
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        radioActionLoadingId.value = null;
        refreshIcons();
      }
    };

    const stopRadioChannel = async () => {
      radioActionLoadingId.value = 'stop';
      try {
        const res = await fetch('/api/radio/stop', { method: 'POST' });
        if (res.ok) {
          await fetchRadioStatus();
          await fetchAudioStatus();
        }
      } catch (err) {
        console.error('라디오 중지 실패:', err);
      } finally {
        radioActionLoadingId.value = null;
        refreshIcons();
      }
    };

    const toggleRadioChannel = async (channel) => {
      if (radioStatus.value.is_playing && radioStatus.value.current_channel_id === channel.id) {
        await stopRadioChannel();
      } else {
        await playRadioChannel(channel.id);
      }
    };

    const onRadioVolumeInput = () => {
      lastRadioVolumeChangeTime = Date.now();
      if (radioVolumeTimeout) clearTimeout(radioVolumeTimeout);
      radioVolumeTimeout = setTimeout(() => {
        applyRadioVolume();
      }, 150);
    };

    const applyRadioVolume = async () => {
      lastRadioVolumeChangeTime = Date.now();
      try {
        await fetch('/api/radio/volume', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ volume: parseInt(radioStatus.value.volume, 10) })
        });
      } catch (err) {
        console.error('라디오 볼륨 변경 실패:', err);
      }
    };

    // 7. 유튜브 음악 APIs
    const fetchYouTubeStatus = async () => {
      try {
        const res = await fetch('/api/youtube/status');
        if (res.ok) {
          const data = await res.json();
          youtubeStatus.value.is_playing = data.is_playing;
          youtubeStatus.value.is_paused = data.is_paused;
          youtubeStatus.value.track = data.track;
          youtubeStatus.value.duration = data.duration;
          youtubeStatus.value.engine_version = data.engine_version;
          if (!isUserSeeking) {
            youtubeStatus.value.position = data.position;
          }
          if (Date.now() - lastYoutubeVolumeChangeTime > 3000) {
            youtubeStatus.value.volume = data.volume;
          }
        }
      } catch (err) {
        console.error('유튜브 상태 조회 실패:', err);
      }
    };

    const fetchYouTubeHistory = async () => {
      try {
        const res = await fetch('/api/youtube/history');
        if (res.ok) {
          youtubeHistory.value = await res.json();
          refreshIcons();
        }
      } catch (err) {
        console.error('유튜브 히스토리 조회 실패:', err);
      }
    };

    const searchYouTube = async (customQuery = null) => {
      const q = (customQuery || youtubeSearchQuery.value || '').trim();
      if (!q) return;
      isSearchingYoutube.value = true;
      try {
        const res = await fetch('/api/youtube/search', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ query: q, limit: 9 })
        });
        if (res.ok) {
          youtubeSearchResults.value = await res.json();
          youtubeActiveSubtab.value = 'search';
          refreshIcons();
        } else {
          const data = await res.json().catch(() => ({}));
          alert(data.detail || '유튜브 검색에 실패했습니다.');
        }
      } catch (err) {
        console.error('유튜브 검색 실패:', err);
        alert('유튜브 검색 중 오류가 발생했습니다: ' + err.message);
      } finally {
        isSearchingYoutube.value = false;
        refreshIcons();
      }
    };

    const playYouTubeTrack = async (item) => {
      // 다중 클릭 및 동시 요청 방지 (음악 중복 재생 및 고아 프로세스 원천 차단)
      if (isPlayLoading.value) {
        console.warn('YouTube playback already in progress. Ignoring duplicate click.');
        return;
      }

      let query = '';
      let title = '';
      let targetId = 'play';
      if (typeof item === 'string') {
        query = item.trim();
        title = query;
        targetId = query;
      } else if (item && item.url) {
        query = item.url;
        title = item.title || query;
        targetId = item.id;
      } else if (item && item.id) {
        query = `https://www.youtube.com/watch?v=${item.id}`;
        title = item.title || query;
        targetId = item.id;
      }
      if (!query) return;

      isPlayLoading.value = true;
      youtubeLoadingId.value = targetId;
      setTimeout(() => {
        if (isPlayLoading.value) fetchAudioStatus();
      }, 250);
      try {
        const res = await fetch('/api/youtube/play', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ query, title })
        });
        const data = await res.json();
        if (!res.ok) {
          alert(data.detail || '유튜브 재생 시작에 실패했습니다.');
        } else {
          await fetchYouTubeStatus();
          await fetchYouTubeHistory();
          await fetchAudioStatus();
          await fetchRadioStatus();
        }
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        isPlayLoading.value = false;
        youtubeLoadingId.value = null;
        refreshIcons();
      }
    };

    const toggleYouTubePause = async () => {
      try {
        const res = await fetch('/api/youtube/pause', { method: 'POST' });
        if (res.ok) {
          const data = await res.json();
          youtubeStatus.value.is_paused = data.is_paused;
          refreshIcons();
        }
      } catch (err) {
        console.error('일시정지 토글 실패:', err);
      }
    };

    const stopYouTube = async () => {
      try {
        const res = await fetch('/api/youtube/stop', { method: 'POST' });
        if (res.ok) {
          youtubeStatus.value.is_playing = false;
          youtubeStatus.value.is_paused = false;
          youtubeStatus.value.track = null;
          youtubeStatus.value.position = 0;
          await fetchAudioStatus();
          refreshIcons();
        }
      } catch (err) {
        console.error('유튜브 정지 실패:', err);
      }
    };

    const onYouTubeSeekInput = () => {
      isUserSeeking = true;
    };

    const applyYouTubeSeek = async () => {
      try {
        await fetch('/api/youtube/seek', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ position: parseFloat(youtubeStatus.value.position) })
        });
      } catch (err) {
        console.error('탐색 실패:', err);
      } finally {
        setTimeout(() => {
          isUserSeeking = false;
        }, 500);
      }
    };

    const onYouTubeVolumeInput = () => {
      lastYoutubeVolumeChangeTime = Date.now();
      if (youtubeVolumeTimeout) clearTimeout(youtubeVolumeTimeout);
      youtubeVolumeTimeout = setTimeout(() => {
        applyYouTubeVolume();
      }, 150);
    };

    const applyYouTubeVolume = async () => {
      lastYoutubeVolumeChangeTime = Date.now();
      try {
        await fetch('/api/youtube/volume', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ volume: parseInt(youtubeStatus.value.volume, 10) })
        });
      } catch (err) {
        console.error('볼륨 조절 실패:', err);
      }
    };

    const toggleYouTubeFavorite = async (track) => {
      if (!track) return;
      try {
        const res = await fetch('/api/youtube/favorites', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ track })
        });
        if (res.ok) {
          await fetchYouTubeHistory();
          refreshIcons();
        }
      } catch (err) {
        console.error('즐겨찾기 토글 실패:', err);
      }
    };

    const clearYouTubeHistory = async () => {
      if (!confirm('최근 재생 목록을 모두 삭제하시겠습니까?')) return;
      try {
        const res = await fetch('/api/youtube/history', { method: 'DELETE' });
        if (res.ok) {
          await fetchYouTubeHistory();
          refreshIcons();
        }
      } catch (err) {
        console.error('히스토리 삭제 실패:', err);
      }
    };

    const updateYouTubeEngine = async () => {
      if (!confirm('yt-dlp 스트리밍 엔진을 최신 버전으로 업데이트하시겠습니까?\n(약 10~15초 소요될 수 있습니다.)')) return;
      isUpdatingEngine.value = true;
      try {
        const res = await fetch('/api/youtube/engine/update', { method: 'POST' });
        const data = await res.json();
        alert(data.message || '업데이트가 완료되었습니다.');
        youtubeStatus.value.engine_version = data.version || '';
      } catch (err) {
        alert('엔진 업데이트 중 오류가 발생했습니다: ' + err.message);
      } finally {
        isUpdatingEngine.value = false;
        refreshIcons();
      }
    };

    // 8. 로컬 USB 음원 APIs
    const localDevices = ref([]);
    const localStatus = ref({
      is_playing: false,
      is_paused: false,
      current_index: -1,
      current_track: null,
      position: 0,
      duration: 0,
      volume: 100,
      shuffle: false,
      repeat: 'off',
      queue: []
    });
    const localBrowse = ref({
      path: '',
      root: '',
      parent: null,
      breadcrumbs: [],
      folders: [],
      files: []
    });
    const selectedLocalPaths = ref([]);
    const localLoading = ref(false);
    let isLocalSeeking = false;
    let lastLocalVolumeChangeTime = 0;
    let localVolumeTimeout = null;

    let isLocalDevicesFetching = false;
    let lastLocalDevicesSig = '';

    const fetchLocalDevices = async () => {
      if (isLocalDevicesFetching) return;
      isLocalDevicesFetching = true;
      try {
        const res = await fetch('/api/local/devices');
        if (res.ok) {
          const data = await res.json();
          const devices = data.devices || [];
          const sig = devices
            .map(d => `${d.dev}:${d.mounted ? 1 : 0}:${d.mountpoint || ''}`)
            .join('|');
          const changed = sig !== lastLocalDevicesSig;
          lastLocalDevicesSig = sig;
          localDevices.value = devices;

          const mountedList = devices.filter(d => d.mounted && d.mountpoint);
          const firstMounted = mountedList[0];
          const currentRootValid = localBrowse.value.root && mountedList.some(
            d => d.mountpoint === localBrowse.value.root
          );

          if (!localBrowse.value.path && firstMounted) {
            await browseLocalPath(firstMounted.mountpoint);
          } else if (localBrowse.value.path && !currentRootValid) {
            selectedLocalPaths.value = [];
            if (firstMounted) {
              await browseLocalPath(firstMounted.mountpoint);
            } else {
              localBrowse.value = { path: '', root: '', parent: null, breadcrumbs: [], folders: [], files: [] };
            }
            await fetchLocalStatus();
          } else if (changed) {
            refreshIcons();
          }
        }
      } catch (err) {
        console.error('로컬 장치 조회 실패:', err);
      } finally {
        isLocalDevicesFetching = false;
      }
    };

    const mountUsbDevice = async (dev) => {
      try {
        const res = await fetch('/api/local/mount', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ dev })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || 'USB 마운트에 실패했습니다.');
          return;
        }
        await fetchLocalDevices();
        if (data.mountpoint) {
          await browseLocalPath(data.mountpoint);
        }
      } catch (err) {
        alert('USB 마운트 요청 실패: ' + err.message);
      }
    };

    const unmountUsbDevice = async (dev) => {
      if (!confirm('선택한 USB 저장장치를 안전하게 제거하시겠습니까?')) return;
      try {
        const res = await fetch('/api/local/unmount', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ dev })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || '안전 제거에 실패했습니다.');
          return;
        }
        localBrowse.value = { path: '', root: '', parent: null, breadcrumbs: [], folders: [], files: [] };
        selectedLocalPaths.value = [];
        await fetchLocalDevices();
        await fetchLocalStatus();
        await fetchAudioStatus();
      } catch (err) {
        alert('안전 제거 요청 실패: ' + err.message);
      }
    };

    const browseLocalPath = async (targetPath = '') => {
      try {
        const url = targetPath ? `/api/local/browse?path=${encodeURIComponent(targetPath)}` : '/api/local/browse';
        const res = await fetch(url);
        if (res.ok) {
          localBrowse.value = await res.json();
          selectedLocalPaths.value = [];
          refreshIcons();
        }
      } catch (err) {
        console.error('로컬 폴더 조회 실패:', err);
      }
    };

    const fetchLocalStatus = async () => {
      try {
        const res = await fetch('/api/local/status');
        if (res.ok) {
          const data = await res.json();
          localStatus.value.is_playing = data.is_playing;
          localStatus.value.is_paused = data.is_paused;
          localStatus.value.current_index = data.current_index;
          localStatus.value.current_track = data.current_track;
          localStatus.value.duration = data.duration;
          localStatus.value.shuffle = !!data.shuffle;
          localStatus.value.repeat = data.repeat || 'off';
          localStatus.value.queue = data.queue || [];
          if (!isLocalSeeking) {
            localStatus.value.position = data.position;
          }
          if (Date.now() - lastLocalVolumeChangeTime > 3000) {
            localStatus.value.volume = data.volume;
          }
        }
      } catch (err) {
        console.error('로컬 상태 조회 실패:', err);
      }
    };

    const toggleSelectLocalFile = (filePath) => {
      const idx = selectedLocalPaths.value.indexOf(filePath);
      if (idx >= 0) {
        selectedLocalPaths.value.splice(idx, 1);
      } else {
        selectedLocalPaths.value.push(filePath);
      }
    };

    const toggleSelectAllLocalFiles = () => {
      const files = localBrowse.value.files || [];
      const allSelected = files.length > 0 && files.every(f => selectedLocalPaths.value.includes(f.path));
      selectedLocalPaths.value = allSelected ? [] : files.map(f => f.path);
    };

    const playLocalPaths = async (paths, mode = 'replace', startIndex = 0) => {
      if (!paths || !paths.length || localLoading.value) return;
      localLoading.value = true;
      try {
        const res = await fetch('/api/local/play', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ paths, mode, start_index: startIndex })
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          alert(data.detail || '로컬 음악 재생에 실패했습니다.');
          return;
        }
        await fetchLocalStatus();
        await fetchAudioStatus();
        await fetchYouTubeStatus();
        await fetchRadioStatus();
        refreshIcons();
      } catch (err) {
        alert('요청 중 오류가 발생했습니다: ' + err.message);
      } finally {
        localLoading.value = false;
      }
    };

    const playSelectedLocalFiles = async (mode = 'replace') => {
      if (!selectedLocalPaths.value.length) return;
      await playLocalPaths([...selectedLocalPaths.value], mode);
      selectedLocalPaths.value = [];
    };

    const playCurrentLocalFolder = async (mode = 'replace') => {
      if (!localBrowse.value.path) return;
      await playLocalPaths([localBrowse.value.path], mode);
    };

    const toggleLocalPause = async () => {
      try {
        await fetch('/api/local/pause', { method: 'POST' });
        await fetchLocalStatus();
        await fetchAudioStatus();
        refreshIcons();
      } catch (err) {
        console.error('로컬 일시정지 토글 실패:', err);
      }
    };

    const stopLocalPlayback = async () => {
      try {
        await fetch('/api/local/stop', { method: 'POST' });
        await fetchLocalStatus();
        await fetchAudioStatus();
        refreshIcons();
      } catch (err) {
        console.error('로컬 재생 중지 실패:', err);
      }
    };

    const nextLocalTrack = async () => {
      try {
        await fetch('/api/local/next', { method: 'POST' });
        await fetchLocalStatus();
        await fetchAudioStatus();
      } catch (err) {
        console.error('다음 곡 실패:', err);
      }
    };

    const prevLocalTrack = async () => {
      try {
        await fetch('/api/local/prev', { method: 'POST' });
        await fetchLocalStatus();
        await fetchAudioStatus();
      } catch (err) {
        console.error('이전 곡 실패:', err);
      }
    };

    const jumpLocalQueue = async (index) => {
      try {
        await fetch('/api/local/queue/jump', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ index })
        });
        await fetchLocalStatus();
        await fetchAudioStatus();
        refreshIcons();
      } catch (err) {
        console.error('트랙 이동 실패:', err);
      }
    };

    const removeLocalQueueItem = async (index) => {
      try {
        await fetch('/api/local/queue/remove', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ index })
        });
        await fetchLocalStatus();
        await fetchAudioStatus();
      } catch (err) {
        console.error('목록 항목 삭제 실패:', err);
      }
    };

    const clearLocalQueue = async () => {
      try {
        await fetch('/api/local/queue/clear', { method: 'POST' });
        await fetchLocalStatus();
        await fetchAudioStatus();
      } catch (err) {
        console.error('목록 비우기 실패:', err);
      }
    };

    const toggleLocalShuffle = async () => {
      try {
        const res = await fetch('/api/local/mode', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ shuffle: !localStatus.value.shuffle })
        });
        if (res.ok) {
          const data = await res.json();
          localStatus.value.shuffle = !!data.shuffle;
        }
      } catch (err) {
        console.error('셔플 전환 실패:', err);
      }
    };

    const cycleLocalRepeat = async () => {
      const order = ['off', 'all', 'one'];
      const next = order[(order.indexOf(localStatus.value.repeat) + 1) % order.length];
      try {
        const res = await fetch('/api/local/mode', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ repeat: next })
        });
        if (res.ok) {
          const data = await res.json();
          localStatus.value.repeat = data.repeat || next;
          refreshIcons();
        }
      } catch (err) {
        console.error('반복 모드 전환 실패:', err);
      }
    };

    const onLocalSeekInput = () => {
      isLocalSeeking = true;
    };

    const applyLocalSeek = async () => {
      try {
        await fetch('/api/local/seek', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ position: parseFloat(localStatus.value.position) || 0 })
        });
      } catch (err) {
        console.error('로컬 탐색 실패:', err);
      } finally {
        isLocalSeeking = false;
      }
    };

    const onLocalVolumeInput = () => {
      lastLocalVolumeChangeTime = Date.now();
      if (localVolumeTimeout) clearTimeout(localVolumeTimeout);
      localVolumeTimeout = setTimeout(() => {
        applyLocalVolume();
      }, 150);
    };

    const applyLocalVolume = async () => {
      lastLocalVolumeChangeTime = Date.now();
      try {
        await fetch('/api/local/volume', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ volume: parseInt(localStatus.value.volume, 10) })
        });
      } catch (err) {
        console.error('로컬 볼륨 변경 실패:', err);
      }
    };

    // Tab 및 모달 변경 감지
    watch([activeTab, adminAuthenticated, showPowerModal, showSshModal, showHostnameModal, showAdminLoginModal, radioCategoryFilter, youtubeActiveSubtab, licenseTab], () => {
      if (activeTab.value === 'audio') {
        fetchAudioStatus();
      } else if (activeTab.value === 'bluetooth') {
        fetchBluetoothStatus();
      } else if (activeTab.value === 'local') {
        fetchLocalDevices();
        fetchLocalStatus();
      } else if (activeTab.value === 'services') {
        fetchServices();
        if (adminAuthenticated.value && system.value.mcp_auth_enabled) {
          fetchMcpToken();
        }
        if (adminAuthenticated.value && system.value.wifi_enabled && system.value.wifi_manageable) {
          fetchWifiNetworks(false);
        }
      } else if (activeTab.value === 'system') {
        fetchAppUpdateInfo(false);
      }
      refreshIcons();
      nextTick(updateNavScrollable);
    });

    onMounted(async () => {
      applyTheme(themeMode.value);
      if (window.matchMedia) {
        const mq = window.matchMedia('(prefers-color-scheme: light)');
        const onSchemeChange = () => {
          if (themeMode.value === 'system') {
            applyTheme('system');
          }
        };
        if (mq.addEventListener) mq.addEventListener('change', onSchemeChange);
      }

      renderLucideSafely();
      nextTick(updateNavScrollable);
      window.addEventListener('resize', updateNavScrollable);

      const appEl = document.getElementById('app');
      if (appEl && window.MutationObserver) {
        const iconObserver = new MutationObserver(() => {
          renderLucideSafely();
        });
        iconObserver.observe(appEl, {
          childList: true,
          subtree: true,
          attributes: true,
          attributeFilter: ['data-lucide']
        });
      }

      await fetchAdminAuthStatus();
      await fetchAudioStatus();
      await fetchServices();
      await fetchBluetoothStatus();
      await fetchRadioChannels();
      await fetchRadioStatus();
      await fetchYouTubeStatus();
      await fetchYouTubeHistory();
      await fetchLocalDevices();
      await fetchLocalStatus();
      await fetchUpdateStatus();
      await fetchSystemInfo();
      await fetchLicenses();

      refreshIcons();

      // 1초 주기 실시간 타임바 업데이트 (유튜브 및 로컬 음악 재생 중일 때)
      setInterval(() => {
        if (youtubeStatus.value.is_playing && !youtubeStatus.value.is_paused && !isUserSeeking) {
          if (youtubeStatus.value.duration > 0 && youtubeStatus.value.position < youtubeStatus.value.duration) {
            youtubeStatus.value.position += 1;
          }
        }
        if (localStatus.value.is_playing && !localStatus.value.is_paused && !isLocalSeeking) {
          if (localStatus.value.duration > 0 && localStatus.value.position < localStatus.value.duration) {
            localStatus.value.position += 1;
          }
        }
      }, 1000);

      // 5초 주기 백그라운드 폴링 (브라우저 비활성 탭 시 일시 중단)
      setInterval(() => {
        if (document.visibilityState === 'hidden') return;
        fetchAudioStatus();
        fetchRadioStatus();
        fetchYouTubeStatus();
        fetchLocalStatus();
        fetchSystemInfo();
      }, 5000);

      // 블루투스/로컬 탭 활성 중 3초 주기 장치 목록 자동 동기화
      setInterval(() => {
        if (document.visibilityState === 'hidden') return;
        if (activeTab.value === 'bluetooth' && bluetooth.value.available !== false && !isScanning.value && !isPairingMac.value) {
          fetchBluetoothStatus();
        } else if (activeTab.value === 'local') {
          fetchLocalDevices();
        }
      }, 3000);

      // 백그라운드에서 다시 포커스 복귀 시 즉시 상태 갱신
      document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible') {
          fetchAudioStatus();
          fetchRadioStatus();
          fetchYouTubeStatus();
          fetchLocalStatus();
          if (activeTab.value === 'bluetooth') {
            fetchBluetoothStatus();
          } else if (activeTab.value === 'local') {
            fetchLocalDevices();
          } else if (activeTab.value === 'system') {
            fetchSystemInfo();
          }
        }
      });
    });

    return {
      activeTab,
      navTabsRef,
      isNavDragging,
      isNavScrollable,
      onNavMouseDown,
      onNavWheel,
      tabs,
      isAdminTab,
      adminAuthenticated,
      adminDefaultPassword,
      showAdminLoginModal,
      adminLoginPassword,
      adminLoginError,
      adminLoginLoading,
      adminCurPassInput,
      adminNewPassInput,
      adminConfirmPassInput,
      adminPassChangeLoading,
      adminPassChangeError,
      adminPassChangeSuccess,
      selectTab,
      isTabDisabled,
      openPowerMenu,
      closeAdminLoginModal,
      submitAdminLogin,
      logoutAdmin,
      submitAdminPasswordChange,
      showPowerModal,
      showSshModal,
      sshTargetState,
      sshPassword,
      sshLoading,
      sshError,
      mcpToggleLoading,
      mcpPortInput,
      mcpPortEditing,
      mcpPortLoading,
      mcpAuthLoading,
      mcpEndpoints,
      copiedUrl,
      copyMcpUrl,
      mcpAuthToken,
      copiedToken,
      copyMcpToken,
      toggleMcpServer,
      applyMcpPort,
      toggleMcpAuth,
      regenerateMcpToken,
      openSshModal,
      closeSshModal,
      submitSshToggle,
      showHostnameModal,
      hostnameInput,
      hostnameIconInput,
      appIconPresets,
      customIconUrl,
      modalIconPreviewUrl,
      selectPresetIcon,
      triggerCustomIconPicker,
      onCustomIconFileChange,
      hostnameLoading,
      hostnameError,
      wifiLoading,
      wifiNetworks,
      wifiScanLoading,
      wifiConnectLoading,
      wifiError,
      selectedWifiSsid,
      wifiPasswordInput,
      showHiddenWifiForm,
      hiddenWifiSsid,
      hiddenWifiPassword,
      scanWifiNetworks,
      openWifiConnectPrompt,
      cancelWifiConnectPrompt,
      connectWifi,
      disconnectWifi,
      forgetWifi,
      toggleWifi,
      openHostnameModal,
      closeHostnameModal,
      submitHostnameChange,
      termOutput,
      audio,
      services,
      bluetooth,
      radioStatus,
      radioChannels,
      radioCategoryFilter,
      filteredRadioChannels,
      currentPlayingChannel,
      radioActionLoadingId,
      fetchRadioChannels,
      fetchRadioStatus,
      playRadioChannel,
      stopRadioChannel,
      toggleRadioChannel,
      onRadioVolumeInput,
      applyRadioVolume,
      youtubeStatus,
      youtubeSearchQuery,
      youtubeSearchResults,
      isSearchingYoutube,
      isPlayLoading,
      youtubeLoadingId,
      youtubeHistory,
      youtubeActiveSubtab,
      isUpdatingEngine,
      formatSeconds,
      isTrackFavorite,
      fetchYouTubeStatus,
      fetchYouTubeHistory,
      searchYouTube,
      playYouTubeTrack,
      toggleYouTubePause,
      stopYouTube,
      onYouTubeSeekInput,
      applyYouTubeSeek,
      onYouTubeVolumeInput,
      applyYouTubeVolume,
      toggleYouTubeFavorite,
      clearYouTubeHistory,
      updateYouTubeEngine,
      appUpdateInfo,
      appUpdateJob,
      appUpdateChecking,
      appUpdateApplying,
      appUpdateReconnecting,
      fetchAppUpdateInfo,
      applyAppUpdate,
      updates,
      system,
      licenseTab,
      licenses,
      fetchLicenses,
      terminalLogs,
      taskRunning,
      onVolumeInput,
      applyVolume,
      setPresetVolume,
      toggleMute,
      isMonoLoading,
      formatSampleRate,
      toggleMono,
      isAutoSwitchLoading,
      toggleAutoSwitch,
      isTransportLoading,
      controlTransport,
      onSourceVolumeInput,
      applySourceVolume,
      setSourcePresetVolume,
      toggleSourceMute,
      setDefaultSink,
      fetchAudioStatus,
      fetchServices,
      controlService,
      bluetooth,
      isScanning,
      scannedDevices,
      isPairingMac,
      hasScanned,
      fetchBluetoothStatus,
      toggleBluetoothDiscoverable,
      connectBluetoothDevice,
      disconnectBluetoothDevice,
      removeBluetoothDevice,
      scanBluetoothDevices,
      pairAndConnectDevice,
      fetchUpdateStatus,
      runTerminalTask,
      fetchSystemInfo,
      triggerSystemAction,
      themeMode,
      themeIcon,
      themeTitle,
      cycleTheme,
      localDevices,
      localStatus,
      localBrowse,
      selectedLocalPaths,
      localLoading,
      fetchLocalDevices,
      mountUsbDevice,
      unmountUsbDevice,
      browseLocalPath,
      toggleSelectLocalFile,
      toggleSelectAllLocalFiles,
      playLocalPaths,
      playSelectedLocalFiles,
      playCurrentLocalFolder,
      toggleLocalPause,
      stopLocalPlayback,
      nextLocalTrack,
      prevLocalTrack,
      jumpLocalQueue,
      removeLocalQueueItem,
      clearLocalQueue,
      toggleLocalShuffle,
      cycleLocalRepeat,
      onLocalSeekInput,
      applyLocalSeek,
      onLocalVolumeInput,
      applyLocalVolume,
      isSharedMode,
      hasCapability,
      toast,
      showToast,
      dismissToast,
      webPortInput,
      webPortEditing,
      webPortLoading,
      applyWebPort
    };
  }
}).mount('#app');

