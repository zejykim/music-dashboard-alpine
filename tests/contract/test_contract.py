#!/usr/bin/env python3
"""Black-box live HTTP contract verification for music-dashboard (stdlib only)."""

import json
import os
import unittest
import urllib.error
import urllib.request


BASE_URL = os.environ.get("BASE_URL", "http://127.0.0.1:8000").rstrip("/")
ADMIN_PASSWORD = os.environ.get("ADMIN_PASSWORD", "0000")
EXPECTED_MODE = os.environ.get("EXPECTED_MODE", "").strip()
ALLOW_MUTATIONS = os.environ.get("ALLOW_MUTATIONS", "0") == "1"


def request_raw(method, path, body=None, headers=None):
    url = f"{BASE_URL}{path}"
    data = None
    req_headers = dict(headers or {})
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        req_headers.setdefault("Content-Type", "application/json")
    req = urllib.request.Request(url, data=data, headers=req_headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read()


def request_json(method, path, body=None, headers=None):
    status, resp_headers, raw = request_raw(method, path, body=body, headers=headers)
    payload = json.loads(raw.decode("utf-8")) if raw else None
    return status, resp_headers, payload


class MusicDashboardContractTest(unittest.TestCase):
    def test_frontend_assets(self):
        status, headers, raw = request_raw("GET", "/")
        self.assertEqual(status, 200)
        self.assertIn(b"Music Dashboard", raw)
        cache_control = next((v for k, v in headers.items() if k.lower() == "cache-control"), "")
        self.assertIn("no-cache", cache_control.lower())

        for path in ("/static/js/app.js", "/static/css/style.css", "/favicon.ico"):
            st, _, _ = request_raw("GET", path)
            self.assertEqual(st, 200, f"failed to fetch {path}")

    def test_read_only_domain_contracts(self):
        status, _, info = request_json("GET", "/api/system/info")
        self.assertEqual(status, 200)
        for key in (
            "hostname",
            "os_name",
            "app_version",
            "server_mode",
            "capabilities",
            "mcp_enabled",
            "mcp_port",
            "ssh_active",
        ):
            self.assertIn(key, info)

        if EXPECTED_MODE:
            self.assertEqual(info["server_mode"], EXPECTED_MODE)

        caps = info["capabilities"]
        for cap_key in (
            "power_control",
            "hostname_control",
            "ssh_control",
            "apk_updates",
            "usb_mount_control",
            "system_services_control",
        ):
            self.assertIn(cap_key, caps)

        endpoints = [
            "/api/system/licenses",
            "/api/system/admin/status",
            "/api/audio/status",
            "/api/audio/sources",
            "/api/audio/patchbay",
            "/api/radio/channels",
            "/api/radio/status",
            "/api/youtube/status",
            "/api/youtube/history",
            "/api/local/devices",
            "/api/local/status",
            "/api/bluetooth/status",
            "/api/services",
            "/api/updates/status",
            "/api/mcp/status",
        ]
        for ep in endpoints:
            st, _, _ = request_json("GET", ep)
            self.assertEqual(st, 200, f"GET {ep} returned {st}")

    def test_mutations_and_mode_guards(self):
        if not ALLOW_MUTATIONS:
            self.skipTest("ALLOW_MUTATIONS!=1; skipping mutating admin/MCP/mode-guard tests")

        st, _, info = request_json("GET", "/api/system/info")
        self.assertEqual(st, 200)
        mode = info["server_mode"]

        st, _, login_payload = request_json(
            "POST", "/api/system/admin/login", {"password": ADMIN_PASSWORD}
        )
        self.assertEqual(st, 200)
        token = login_payload["token"]
        admin_hdr = {"X-Admin-Token": token}

        if mode == "shared":
            for method, path, body in (
                ("POST", "/api/system/reboot", None),
                ("POST", "/api/system/hostname", {"hostname": "testbox"}),
                ("POST", "/api/updates/check", None),
                ("POST", "/api/local/mount", {"dev": "/dev/sda1"}),
                ("POST", "/api/services/bluetooth/restart", None),
            ):
                err_st, _, err_body = request_json(method, path, body=body, headers=admin_hdr)
                self.assertEqual(err_st, 403, f"{method} {path} returned {err_st}")
                self.assertIn("공용 서버 모드", err_body.get("detail", ""))

        st, _, _ = request_json("POST", "/api/mcp/toggle", {"enabled": True}, headers=admin_hdr)
        self.assertEqual(st, 200)

        st, mcp_hdrs, _ = request_json(
            "POST",
            "/mcp",
            {"jsonrpc": "2.0", "id": 1, "method": "initialize"},
        )
        self.assertEqual(st, 200)
        sid = next((v for k, v in mcp_hdrs.items() if k.lower() == "mcp-session-id"), "")
        self.assertTrue(bool(sid), "missing Mcp-Session-Id")

        st, _, tools_res = request_json(
            "POST",
            "/mcp",
            {"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
            headers={"Mcp-Session-Id": sid},
        )
        self.assertEqual(st, 200)
        self.assertEqual(len(tools_res["result"]["tools"]), 34)

        st, _, _ = request_raw("DELETE", "/mcp", headers={"Mcp-Session-Id": sid})
        self.assertEqual(st, 200)


if __name__ == "__main__":
    unittest.main(verbosity=2)
