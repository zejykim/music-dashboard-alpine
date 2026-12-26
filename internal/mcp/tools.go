package mcp

import (
	"context"
	"fmt"
	"math"
	"strings"

	"music-dashboard/internal/platform"
)

// ToolAnnotations describes MCP tool safety hints.
type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
}

// ToolDef defines one MCP tool entry and its execution handler.
type ToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
	Annotations ToolAnnotations
	Handler     func(ctx context.Context, args map[string]any) (any, error)
}

type paramError struct {
	code    string
	message string
	missing string
}

func (e *paramError) Error() string { return e.message }

func reqString(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", &paramError{code: "missing_parameter", message: fmt.Sprintf("필수 파라미터가 누락되었습니다: '%s'", key), missing: key}
	}
	s, ok := v.(string)
	if !ok {
		return "", &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 문자열이어야 합니다.", key)}
	}
	return s, nil
}

func optString(args map[string]any, key, def string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func reqInt(args map[string]any, key string) (int, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, &paramError{code: "missing_parameter", message: fmt.Sprintf("필수 파라미터가 누락되었습니다: '%s'", key), missing: key}
	}
	switch n := v.(type) {
	case float64:
		if math.Trunc(n) != n {
			return 0, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 정수여야 합니다.", key)}
		}
		return int(n), nil
	case int:
		return n, nil
	default:
		return 0, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 정수여야 합니다.", key)}
	}
}

func optInt(args map[string]any, key string, def int) (int, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	switch n := v.(type) {
	case float64:
		return int(n), nil
	case int:
		return n, nil
	default:
		return 0, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 정수여야 합니다.", key)}
	}
}

func reqFloat(args map[string]any, key string) (float64, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, &paramError{code: "missing_parameter", message: fmt.Sprintf("필수 파라미터가 누락되었습니다: '%s'", key), missing: key}
	}
	switch n := v.(type) {
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	default:
		return 0, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 숫자여야 합니다.", key)}
	}
}

func reqBool(args map[string]any, key string) (bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return false, &paramError{code: "missing_parameter", message: fmt.Sprintf("필수 파라미터가 누락되었습니다: '%s'", key), missing: key}
	}
	b, ok := v.(bool)
	if !ok {
		return false, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 불리언이어야 합니다.", key)}
	}
	return b, nil
}

func optBoolPtr(args map[string]any, key string) (*bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, nil
	}
	b, ok := v.(bool)
	if !ok {
		return nil, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 불리언이어야 합니다.", key)}
	}
	return &b, nil
}

func reqStringSlice(args map[string]any, key string) ([]string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, &paramError{code: "missing_parameter", message: fmt.Sprintf("필수 파라미터가 누락되었습니다: '%s'", key), missing: key}
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, &paramError{code: "invalid_parameter", message: fmt.Sprintf("잘못된 파라미터 형식입니다: %s는 문자열 배열이어야 합니다.", key)}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		out = append(out, fmt.Sprint(item))
	}
	return out, nil
}

func emptyObjSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
}

func (m *Manager) toolDefs() []ToolDef {
	return []ToolDef{
		// 1-10: Audio
		{
			Name:        "audio_get_status",
			Description: "마스터 볼륨, 음소거 상태, 출력 장치(Sink), 입력 소스(AirPlay, DLNA, Bluetooth) 음량 및 활성 오디오 스트림 정보를 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.Audio.GetAudioStatus(ctx), nil
			},
		},
		{
			Name:        "audio_set_master_volume",
			Description: "음악 서버의 마스터 출력 볼륨을 설정합니다 (0 ~ 150%).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"volume": map[string]any{"type": "integer", "minimum": 0, "maximum": 150, "description": "목표 볼륨 (0~150)"},
				},
				"required":             []string{"volume"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				vol, err := reqInt(args, "volume")
				if err != nil {
					return nil, err
				}
				clamped, err := m.deps.Audio.SetVolume(ctx, vol)
				if err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "volume": clamped}, nil
			},
		},
		{
			Name:        "audio_set_master_mute",
			Description: "마스터 출력 음소거를 켜거나 끕니다. muted를 생략하면 현재 상태를 토글합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"muted": map[string]any{"type": "boolean", "description": "true: 음소거, false: 해제, 생략 시 토글"},
				},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				muted, err := optBoolPtr(args, "muted")
				if err != nil {
					return nil, err
				}
				if err := m.deps.Audio.ToggleMute(ctx, muted); err != nil {
					return nil, err
				}
				if m.cfg.MockMode {
					return map[string]any{"status": "ok", "muted": muted}, nil
				}
				return map[string]any{"status": "ok"}, nil
			},
		},
		{
			Name:        "audio_set_default_sink",
			Description: "기본 오디오 출력 장치(Sink)를 변경합니다. audio_get_status에서 조회한 sink id를 사용하세요.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sink_id": map[string]any{"type": "integer", "description": "오디오 Sink ID"},
				},
				"required":             []string{"sink_id"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				id, err := reqInt(args, "sink_id")
				if err != nil {
					return nil, err
				}
				return m.deps.Audio.SetDefaultSink(ctx, id)
			},
		},
		{
			Name:        "audio_set_source_volume",
			Description: "입력 소스(airplay, dlna, bluetooth, mpv, linein 또는 stream_<id>)의 개별 볼륨을 조절합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source_id": map[string]any{"type": "string", "description": "소스 ID (예: airplay, dlna, bluetooth, mpv, linein)"},
					"volume":    map[string]any{"type": "integer", "minimum": 0, "maximum": 150, "description": "볼륨 (0~150)"},
				},
				"required":             []string{"source_id", "volume"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				src, err := reqString(args, "source_id")
				if err != nil {
					return nil, err
				}
				vol, err := reqInt(args, "volume")
				if err != nil {
					return nil, err
				}
				return m.deps.Audio.SetSourceVolume(ctx, src, vol), nil
			},
		},
		{
			Name:        "audio_set_source_mute",
			Description: "특정 입력 소스(airplay, dlna, bluetooth, mpv, linein)의 음소거를 설정하거나 토글합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source_id": map[string]any{"type": "string", "description": "소스 ID (예: airplay, dlna, bluetooth, mpv, linein)"},
					"muted":     map[string]any{"type": "boolean", "description": "true: 음소거, false: 해제, 생략 시 토글"},
				},
				"required":             []string{"source_id"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				src, err := reqString(args, "source_id")
				if err != nil {
					return nil, err
				}
				muted, err := optBoolPtr(args, "muted")
				if err != nil {
					return nil, err
				}
				return m.deps.Audio.SetSourceMute(ctx, src, muted), nil
			},
		},
		{
			Name:        "media_transport_control",
			Description: "현재 활성화된 오디오 소스(유튜브, 라디오, 블루투스, AirPlay, DLNA, Line-In)를 통합 제어(재생, 일시정지, 중지)합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{"type": "string", "enum": []string{"play", "pause", "stop"}, "description": "실행할 동작 (play, pause, stop)"},
				},
				"required":             []string{"action"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				action, err := reqString(args, "action")
				if err != nil {
					return nil, err
				}
				return m.deps.Audio.ControlTransport(ctx, action)
			},
		},
		{
			Name:        "audio_set_mono",
			Description: "모노 다운믹스 출력(mono-audio)을 켜거나 끕니다. enabled를 생략하면 현재 상태를 토글합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"enabled": map[string]any{"type": "boolean", "description": "true: 모노 출력, false: 스테레오 출력, 생략 시 토글"},
				},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				enabled, err := optBoolPtr(args, "enabled")
				if err != nil {
					return nil, err
				}
				return m.deps.Audio.SetMonoMode(ctx, enabled)
			},
		},
		{
			Name:        "audio_set_auto_switch",
			Description: "새 입력 재생 시 기존 출력을 2초 크로스페이드로 자동 전환(Auto-Switch)할지 끄고 기본 믹싱할지 설정합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"enabled": map[string]any{"type": "boolean", "description": "true: 2초 크로스페이드 자동 전환 켜기, false: 끄기(동시 믹싱), 생략 시 토글"},
				},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(_ context.Context, args map[string]any) (any, error) {
				enabled, err := optBoolPtr(args, "enabled")
				if err != nil {
					return nil, err
				}
				target, err := m.deps.Audio.SetAutoSwitchMode(enabled)
				if err != nil {
					return nil, err
				}
				msg := "기본 믹싱 모드로 전환되었습니다. (모든 입력 동시 출력)"
				if target {
					msg = "새 입력 재생 시 2초 크로스페이드 자동 전환이 활성화되었습니다."
				}
				return map[string]any{"status": "ok", "auto_switch_enabled": target, "message": msg}, nil
			},
		},

		// 11-18: YouTube
		{
			Name:        "youtube_get_status",
			Description: "현재 유튜브 음악 재생 상태, 곡 정보, 재생 시간, 볼륨을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.YouTube.GetStatus(ctx), nil
			},
		},
		{
			Name:        "youtube_search",
			Description: "유튜브에서 음악이나 영상을 검색하여 결과 목록을 반환합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "검색어 또는 유튜브 URL"},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 12, "default": 6, "description": "검색 결과 개수"},
				},
				"required":             []string{"query"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				q, err := reqString(args, "query")
				if err != nil {
					return nil, err
				}
				limit, err := optInt(args, "limit", 6)
				if err != nil {
					return nil, err
				}
				return m.deps.YouTube.Search(ctx, q, limit)
			},
		},
		{
			Name:        "youtube_play",
			Description: "유튜브 음악을 재생합니다. 유튜브 URL, 영상 ID, 또는 검색 키워드(첫 번째 검색 결과 자동 재생)를 모두 지원합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "유튜브 URL, 영상 ID 또는 검색어"},
				},
				"required":             []string{"query"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				q, err := reqString(args, "query")
				if err != nil {
					return nil, err
				}
				return m.deps.YouTube.Play(ctx, q, "")
			},
		},
		{
			Name:        "youtube_pause_resume",
			Description: "현재 재생 중인 유튜브 음악을 일시정지하거나 다시 재생(토글)합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				paused, err := m.deps.YouTube.PauseToggle(ctx)
				if err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "is_paused": paused}, nil
			},
		},
		{
			Name:        "youtube_stop",
			Description: "현재 재생 중인 유튜브 음악을 중지합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				m.deps.YouTube.Stop(ctx)
				return map[string]string{"status": "ok", "message": "유튜브 재생을 중지했습니다."}, nil
			},
		},
		{
			Name:        "youtube_seek",
			Description: "유튜브 음악의 재생 위치를 지정한 초(seconds)로 이동합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"position": map[string]any{"type": "number", "minimum": 0, "description": "이동할 재생 위치(초)"},
				},
				"required":             []string{"position"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				pos, err := reqFloat(args, "position")
				if err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "position": m.deps.YouTube.Seek(ctx, pos)}, nil
			},
		},
		{
			Name:        "youtube_set_volume",
			Description: "유튜브 플레이어 자체 볼륨을 설정합니다 (0 ~ 100%).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"volume": map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "description": "볼륨 (0~100)"},
				},
				"required":             []string{"volume"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				vol, err := reqInt(args, "volume")
				if err != nil {
					return nil, err
				}
				m.deps.YouTube.SetVolumeProperty(ctx, vol)
				return map[string]any{"status": "ok", "volume": m.deps.YouTube.Volume()}, nil
			},
		},
		{
			Name:        "youtube_get_history",
			Description: "최근 재생한 유튜브 음악 목록과 즐겨찾기 목록을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return m.deps.YouTube.GetHistory(), nil
			},
		},

		// 19-23: Radio
		{
			Name:        "radio_list_channels",
			Description: "재생 가능한 한국 인터넷 라디오 채널 전체 목록(KBS, MBC, SBS, CBS, EBS 등)을 반환합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return m.deps.Radio.GetChannels(), nil
			},
		},
		{
			Name:        "radio_get_status",
			Description: "현재 인터넷 라디오 재생 상태, 채널명 및 볼륨을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(_ context.Context, _ map[string]any) (any, error) {
				return m.deps.Radio.GetStatus(), nil
			},
		},
		{
			Name:        "radio_play",
			Description: "지정한 ID의 인터넷 라디오 채널을 재생합니다 (예: kbs_1fm, kbs_2fm, mbc_fm4u, sbs_powerfm, cbs_music, ebs_fm).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"channel_id": map[string]any{"type": "string", "description": "라디오 채널 ID (radio_list_channels로 조회 가능)"},
				},
				"required":             []string{"channel_id"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				cid, err := reqString(args, "channel_id")
				if err != nil {
					return nil, err
				}
				return m.deps.Radio.Play(ctx, cid)
			},
		},
		{
			Name:        "radio_stop",
			Description: "현재 재생 중인 인터넷 라디오를 중지합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				m.deps.Radio.Stop(ctx)
				return map[string]string{"status": "ok", "message": "라디오 재생을 중지했습니다."}, nil
			},
		},
		{
			Name:        "radio_set_volume",
			Description: "인터넷 라디오 플레이어 볼륨을 설정합니다 (0 ~ 100%).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"volume": map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "description": "볼륨 (0~100)"},
				},
				"required":             []string{"volume"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				vol, err := reqInt(args, "volume")
				if err != nil {
					return nil, err
				}
				m.deps.Radio.SetVolumeProperty(ctx, vol)
				return map[string]any{"status": "ok", "volume": m.deps.Radio.Volume()}, nil
			},
		},

		// 24-27: Bluetooth
		{
			Name:        "bluetooth_get_status",
			Description: "블루투스 전원/페어링 상태 및 등록·연결된 기기 목록을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.Bluetooth.GetStatus(ctx), nil
			},
		},
		{
			Name:        "bluetooth_set_discoverable",
			Description: "블루투스 페어링 검색 허용(Discoverable) 모드를 켜거나 끕니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"enabled": map[string]any{"type": "boolean", "description": "true: 검색 허용, false: 해제"},
				},
				"required":             []string{"enabled"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				enabled, err := reqBool(args, "enabled")
				if err != nil {
					return nil, err
				}
				return m.deps.Bluetooth.SetDiscoverable(ctx, enabled)
			},
		},
		{
			Name:        "bluetooth_connect",
			Description: "등록된 블루투스 기기에 연결합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mac": map[string]any{"type": "string", "description": "블루투스 MAC 주소 (예: AA:BB:CC:DD:EE:FF)"},
				},
				"required":             []string{"mac"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				mac, err := reqString(args, "mac")
				if err != nil {
					return nil, err
				}
				return m.deps.Bluetooth.Connect(ctx, mac)
			},
		},
		{
			Name:        "bluetooth_disconnect",
			Description: "연결된 블루투스 기기의 연결을 해제합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mac": map[string]any{"type": "string", "description": "블루투스 MAC 주소"},
				},
				"required":             []string{"mac"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				mac, err := reqString(args, "mac")
				if err != nil {
					return nil, err
				}
				return m.deps.Bluetooth.Disconnect(ctx, mac)
			},
		},

		// 28-29: Services
		{
			Name:        "services_list",
			Description: "시스템 & 오디오 백엔드 서비스(AirPlay, DLNA, PipeWire, Bluetooth 등) 목록과 작동 상태를 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.Services.List(ctx), nil
			},
		},
		{
			Name:        "services_control",
			Description: "시스템 또는 오디오 서비스의 상태를 제어(start, stop, restart, enable, disable)합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"service_id": map[string]any{"type": "string", "description": "OpenRC 서비스 이름 (예: shairport-sync, upmpdcli, mpd)"},
					"action":     map[string]any{"type": "string", "enum": []string{"start", "stop", "restart", "enable", "disable"}, "description": "실행할 동작"},
				},
				"required":             []string{"service_id", "action"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{DestructiveHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				svcID, err := reqString(args, "service_id")
				if err != nil {
					return nil, err
				}
				action, err := reqString(args, "action")
				if err != nil {
					return nil, err
				}
				return m.deps.Services.Control(ctx, svcID, action)
			},
		},

		// 30: System
		{
			Name:        "system_get_info",
			Description: "라즈베리 파이의 CPU 사용률, 온도, 메모리, 디스크, 가동시간(uptime) 및 IP 주소 정보를 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.System.GetSystemInfo(ctx), nil
			},
		},

		// 31-35: Local USB Music
		{
			Name:        "local_get_status",
			Description: "현재 USB 로컬 음악 재생 상태, 재생목록(Queue), 현재 곡, 셔플/반복 모드 및 볼륨을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return m.deps.Local.GetStatus(ctx), nil
			},
		},
		{
			Name:        "local_list_devices",
			Description: "서버에 연결된 USB 저장장치 및 마운트된 로컬 미디어 경로 목록을 조회합니다.",
			InputSchema: emptyObjSchema(),
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return map[string]any{"devices": m.deps.Local.ListDevices(ctx)}, nil
			},
		},
		{
			Name:        "local_browse",
			Description: "마운트된 USB 저장장치의 폴더와 음원 파일 목록을 탐색합니다. path 생략 시 첫 번째 마운트 장치를 엽니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "탐색할 절대 폴더 경로 (생략 가능)"},
				},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				p := optString(args, "path", "")
				return m.deps.Local.Browse(ctx, p)
			},
		},
		{
			Name:        "local_play",
			Description: "선택한 로컬 음원 파일 또는 폴더(하위 폴더 포함 재귀 탐색)를 재생하거나 현재 재생목록에 추가합니다.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "재생/추가할 파일 또는 폴더 절대 경로 목록",
					},
					"mode": map[string]any{
						"type":        "string",
						"enum":        []string{"replace", "append"},
						"default":     "replace",
						"description": "replace: 목록 교체 후 바로 재생, append: 현재 목록 끝에 추가",
					},
					"start_index": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"default":     0,
						"description": "replace 모드 시 시작 트랙 인덱스",
					},
				},
				"required":             []string{"paths"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				paths, err := reqStringSlice(args, "paths")
				if err != nil {
					return nil, err
				}
				mode := optString(args, "mode", "replace")
				startIdx, err := optInt(args, "start_index", 0)
				if err != nil {
					return nil, err
				}
				return m.deps.Local.Play(ctx, paths, mode, startIdx)
			},
		},
		{
			Name:        "local_control",
			Description: "로컬 음악 재생을 제어합니다 (pause, stop, next, prev).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"pause", "stop", "next", "prev"},
						"description": "실행할 동작",
					},
				},
				"required":             []string{"action"},
				"additionalProperties": false,
			},
			Annotations: ToolAnnotations{},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				act, err := reqString(args, "action")
				if err != nil {
					return nil, err
				}
				switch strings.ToLower(strings.TrimSpace(act)) {
				case "pause":
					paused, err := m.deps.Local.PauseToggle(ctx)
					if err != nil {
						return nil, err
					}
					return map[string]any{"status": "ok", "is_paused": paused}, nil
				case "stop":
					m.deps.Local.Stop(ctx)
					return map[string]string{"status": "ok", "message": "로컬 음악 재생을 중지했습니다."}, nil
				case "next":
					return m.deps.Local.NextTrack(ctx)
				case "prev":
					return m.deps.Local.PrevTrack(ctx)
				default:
					return nil, platform.ErrBadRequest(fmt.Sprintf("Unsupported local action: %s", act))
				}
			},
		},
	}
}
