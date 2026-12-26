package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"music-dashboard/internal/platform"
)

var mcpResources = []map[string]any{
	{
		"uri":         "musicbox://status/overview",
		"name":        "MusicBox 통합 상태",
		"description": "시스템, 오디오, 유튜브 및 라디오 재생 상태 요약",
		"mimeType":    "application/json",
	},
	{
		"uri":         "musicbox://radio/channels",
		"name":        "라디오 채널 목록",
		"description": "재생 가능한 인터넷 라디오 채널 전체 목록",
		"mimeType":    "application/json",
	},
}

var mcpPrompts = []map[string]any{
	{
		"name":        "dj_assistant",
		"description": "기분이나 상황에 맞는 라디오 또는 유튜브 음악을 추천하고 재생합니다.",
		"arguments": []map[string]any{
			{"name": "mood", "description": "원하는 분위기나 장르 (예: 잔잔한 클래식, 신나는 팝)", "required": false},
		},
	},
	{
		"name":        "system_health_check",
		"description": "음악 서버의 시스템 리소스, 오디오 상태 및 백엔드 서비스 상태를 종합 점검합니다.",
		"arguments":   []map[string]any{},
	},
}

func jsonRPCError(reqID any, code int, message string, data any) map[string]any {
	errObj := map[string]any{
		"code":    code,
		"message": message,
	}
	if data != nil {
		errObj["data"] = data
	}
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"error":   errObj,
	}
}

func jsonRPCResult(reqID any, result any) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"result":  result,
	}
}

func toolErrorResult(reqID any, errType, message, hint string, details map[string]any) map[string]any {
	payload := map[string]any{
		"status":  "error",
		"error":   errType,
		"message": message,
	}
	if hint != "" {
		payload["hint"] = hint
	}
	if len(details) > 0 {
		payload["details"] = details
	}
	raw, _ := json.MarshalIndent(payload, "", "  ")
	return jsonRPCResult(reqID, map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": string(raw)},
		},
		"isError": true,
	})
}

func (m *Manager) handleJSONRPCMessage(ctx context.Context, msg map[string]any) map[string]any {
	if msg == nil || msg["jsonrpc"] != "2.0" {
		var id any
		if msg != nil {
			id = msg["id"]
		}
		return jsonRPCError(id, -32600, "Invalid Request", nil)
	}

	reqID := msg["id"]
	method, ok := msg["method"].(string)
	if !ok {
		return jsonRPCError(reqID, -32600, "Invalid Request: method must be a string", nil)
	}

	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	isNotification := reqID == nil || strings.HasPrefix(method, "notifications/")
	if method == "notifications/initialized" || method == "notifications/cancelled" {
		return nil
	}

	switch method {
	case "initialize":
		clientVer, _ := params["protocolVersion"].(string)
		negotiated := ProtocolVersion
		for _, v := range SupportedVersions {
			if v == clientVer {
				negotiated = clientVer
				break
			}
		}
		return jsonRPCResult(reqID, map[string]any{
			"protocolVersion": negotiated,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
				"prompts":   map[string]any{"listChanged": false},
			},
			"serverInfo":   ServerInfo,
			"instructions": "MusicBox 음악 서버 MCP입니다. 볼륨/오디오 제어, 유튜브 음악, 인터넷 라디오, 블루투스, 시스템 서비스 및 상태 조회 도구를 제공합니다.",
		})

	case "ping":
		return jsonRPCResult(reqID, map[string]any{})

	case "tools/list":
		defs := m.toolDefs()
		pub := make([]map[string]any, 0, len(defs))
		for _, t := range defs {
			pub = append(pub, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
				"annotations": t.Annotations,
			})
		}
		return jsonRPCResult(reqID, map[string]any{"tools": pub})

	case "tools/call":
		toolName, _ := params["name"].(string)
		rawArgs, hasArgs := params["arguments"]
		var toolArgs map[string]any
		if !hasArgs || rawArgs == nil {
			toolArgs = map[string]any{}
		} else {
			castArgs, ok := rawArgs.(map[string]any)
			if !ok {
				return jsonRPCError(reqID, -32602, "Invalid params: arguments must be an object", nil)
			}
			toolArgs = castArgs
		}

		var matched *ToolDef
		for _, t := range m.toolDefs() {
			if t.Name == toolName {
				cp := t
				matched = &cp
				break
			}
		}
		if matched == nil {
			return jsonRPCError(reqID, -32602, fmt.Sprintf("Unknown tool: %s", toolName), nil)
		}

		res, err := matched.Handler(ctx, toolArgs)
		if err != nil {
			var pErr *paramError
			if errors.As(err, &pErr) {
				hint := "tools/list의 inputSchema 타입과 허용 범위를 확인하세요."
				details := map[string]any{"tool": toolName}
				if pErr.code == "missing_parameter" {
					if reqList, ok := matched.InputSchema["required"].([]string); ok && len(reqList) > 0 {
						hint = "필수 파라미터 목록: " + strings.Join(reqList, ", ")
					} else {
						hint = ""
					}
					details["missing"] = pErr.missing
				}
				return toolErrorResult(reqID, pErr.code, pErr.message, hint, details)
			}

			var appErr *platform.AppError
			if errors.As(err, &appErr) {
				if appErr.Code == "feature_disabled" {
					return toolErrorResult(
						reqID,
						"feature_disabled",
						appErr.Detail,
						"공용 서버 모드(shared)에서는 호스트 전역 제어 도구가 차단됩니다.",
						map[string]any{"tool": toolName, "status_code": appErr.Status},
					)
				}
				hint := appErr.Hint
				if hint == "" {
					switch appErr.Status {
					case http.StatusBadRequest:
						hint = "요청 파라미터 값이나 허용 범위를 확인하세요."
					case http.StatusNotFound:
						hint = "조회 도구(radio_list_channels, services_list 등)로 유효한 ID를 먼저 확인하세요."
					case http.StatusTooManyRequests:
						hint = "이전 재생 요청이 진행 중입니다. 잠시 후 다시 시도하세요."
					}
				}
				return toolErrorResult(
					reqID,
					"http_error",
					fmt.Sprintf("오류 (%d): %s", appErr.Status, appErr.Detail),
					hint,
					map[string]any{"tool": toolName, "status_code": appErr.Status},
				)
			}

			return toolErrorResult(
				reqID,
				"execution_error",
				fmt.Sprintf("도구 실행 중 오류 발생: %v", err),
				"",
				map[string]any{"tool": toolName},
			)
		}

		encoded, _ := json.MarshalIndent(res, "", "  ")
		return jsonRPCResult(reqID, map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(encoded)},
			},
			"isError": false,
		})

	case "resources/list":
		return jsonRPCResult(reqID, map[string]any{"resources": mcpResources})

	case "resources/read":
		uri, _ := params["uri"].(string)
		switch uri {
		case "musicbox://status/overview":
			var sysInfo, audInfo, ytInfo, radInfo any
			var wg sync.WaitGroup
			wg.Add(4)
			go func() { defer wg.Done(); sysInfo = m.deps.System.GetSystemInfo(ctx) }()
			go func() { defer wg.Done(); audInfo = m.deps.Audio.GetAudioStatus(ctx) }()
			go func() { defer wg.Done(); ytInfo = m.deps.YouTube.GetStatus(ctx) }()
			go func() { defer wg.Done(); radInfo = m.deps.Radio.GetStatus() }()
			wg.Wait()

			payload := map[string]any{
				"system":  sysInfo,
				"audio":   audInfo,
				"youtube": ytInfo,
				"radio":   radInfo,
			}
			encoded, _ := json.MarshalIndent(payload, "", "  ")
			return jsonRPCResult(reqID, map[string]any{
				"contents": []map[string]any{
					{"uri": uri, "mimeType": "application/json", "text": string(encoded)},
				},
			})

		case "musicbox://radio/channels":
			encoded, _ := json.MarshalIndent(m.deps.Radio.GetChannels(), "", "  ")
			return jsonRPCResult(reqID, map[string]any{
				"contents": []map[string]any{
					{"uri": uri, "mimeType": "application/json", "text": string(encoded)},
				},
			})

		default:
			return jsonRPCError(reqID, -32602, fmt.Sprintf("Unknown resource URI: %s", uri), nil)
		}

	case "prompts/list":
		return jsonRPCResult(reqID, map[string]any{"prompts": mcpPrompts})

	case "prompts/get":
		name, _ := params["name"].(string)
		promptArgs, _ := params["arguments"].(map[string]any)
		switch name {
		case "dj_assistant":
			mood := "편안한 음악"
			if promptArgs != nil {
				if mv, ok := promptArgs["mood"].(string); ok && strings.TrimSpace(mv) != "" {
					mood = mv
				}
			}
			return jsonRPCResult(reqID, map[string]any{
				"description": "MusicBox DJ 어시스턴트",
				"messages": []map[string]any{
					{
						"role": "user",
						"content": map[string]any{
							"type": "text",
							"text": fmt.Sprintf("현재 MusicBox의 상태를 확인하고 '%s' 분위기에 맞는 라디오 채널이나 유튜브 음악을 추천한 뒤 재생해 주세요.", mood),
						},
					},
				},
			})

		case "system_health_check":
			return jsonRPCResult(reqID, map[string]any{
				"description": "MusicBox 시스템 및 오디오 상태 점검",
				"messages": []map[string]any{
					{
						"role": "user",
						"content": map[string]any{
							"type": "text",
							"text": "system_get_info, audio_get_status, services_list 도구를 순서대로 호출하여 MusicBox 서버의 상태를 한국어로 요약 보고해 주세요.",
						},
					},
				},
			})

		default:
			return jsonRPCError(reqID, -32602, fmt.Sprintf("Unknown prompt: %s", name), nil)
		}
	}

	if isNotification {
		return nil
	}
	return jsonRPCError(reqID, -32601, fmt.Sprintf("Method not found: %s", method), nil)
}
