#!/usr/bin/env python3
"""Minimal out-of-process plugin example for Jxh-Go.

The plugin owns its timer, state and HTTP callback server. It only talks to the
bot through the plugin gateway. It never connects to NapCat directly.
"""
from __future__ import annotations

import json
import os
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

GATEWAY = os.environ.get("JXH_GATEWAY_URL", "http://bot:8091").rstrip("/")
TOKEN = os.environ.get("JXH_PLUGIN_TOKEN", "")
PLUGIN_ID = os.environ.get("JXH_PLUGIN_ID", "codex-reset")
POLL_SECONDS = int(os.environ.get("JXH_POLL_SECONDS", "60"))
STATE_FILE = Path(os.environ.get("JXH_STATE_FILE", "/state/state.json"))
STATUS_URL = os.environ.get("JXH_CODEX_STATUS_URL", "").strip()
RESET_TIMES = [item.strip() for item in os.environ.get("JXH_RESET_TIMES", "10:00,18:00").split(",") if item.strip()]
COMMAND_PORT = int(os.environ.get("JXH_PLUGIN_COMMAND_PORT", "9000"))
TEMPLATE = os.environ.get(
    "JXH_RESET_MESSAGE",
    "Codex 额度已重置，可以继续干活了。",
)

state_lock = threading.Lock()
state: dict[str, Any] = {"last_reset_key": ""}


def load_state() -> None:
    if not STATE_FILE.exists():
        return
    try:
        state.update(json.loads(STATE_FILE.read_text(encoding="utf-8")))
    except (OSError, ValueError):
        pass


def save_state() -> None:
    try:
        STATE_FILE.parent.mkdir(parents=True, exist_ok=True)
        STATE_FILE.write_text(json.dumps(state, ensure_ascii=False, indent=2), encoding="utf-8")
    except OSError:
        pass


def gateway_request(method: str, path: str, payload: dict[str, Any] | None = None) -> tuple[int, Any]:
    body = None if payload is None else json.dumps(payload, ensure_ascii=False).encode("utf-8")
    request = urllib.request.Request(GATEWAY + path, data=body, method=method)
    request.add_header("Authorization", f"Bearer {TOKEN}")
    request.add_header("X-Plugin-ID", PLUGIN_ID)
    if body is not None:
        request.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
            raw = response.read()
            return response.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as error:
        raw = error.read()
        try:
            parsed = json.loads(raw) if raw else None
        except ValueError:
            parsed = None
        return error.code, parsed
    except (urllib.error.URLError, TimeoutError) as error:
        return 0, str(error)


def enabled_groups() -> list[int]:
    status, body = gateway_request("GET", "/v1/groups")
    if status != 200 or not isinstance(body, dict):
        return []
    groups = body.get("groups", [])
    return [int(item) for item in groups if isinstance(item, int)]


def heartbeat() -> None:
    gateway_request("POST", "/v1/heartbeat")


def status_text() -> str:
    with state_lock:
        last = state.get("last_reset_key") or "未知"
    return f"Codex 提醒插件在线。最近一次提醒：{last}"


def fetch_reset_at() -> datetime | None:
    if STATUS_URL:
        try:
            with urllib.request.urlopen(STATUS_URL, timeout=10) as response:
                body = json.loads(response.read() or b"{}")
            raw = body.get("reset_at") or body.get("resetAt")
            if raw:
                return datetime.fromisoformat(str(raw).replace("Z", "+00:00"))
        except (urllib.error.URLError, ValueError, TimeoutError):
            return None
    # Fallback: configured daily reset times, useful as an example and for
    # services that can only describe a fixed schedule.
    now = datetime.now().astimezone()
    candidates = []
    for item in RESET_TIMES:
        try:
            hour, minute = item.split(":", 1)
            candidate = now.replace(hour=int(hour), minute=int(minute), second=0, microsecond=0)
        except (ValueError, TypeError):
            continue
        if candidate <= now:
            candidates.append(candidate)
        else:
            candidates.append(candidate - timedelta(days=1))
    return max(candidates) if candidates else None


def poll_once() -> None:
    reset_at = fetch_reset_at()
    if reset_at is None:
        return
    key = reset_at.isoformat(timespec="minutes")
    with state_lock:
        if state.get("last_reset_key") == key:
            return
    groups = enabled_groups()
    if not groups:
        return
    sent = 0
    for group_id in groups:
        status, _ = gateway_request(
            "POST",
            "/v1/messages",
            {"group_id": group_id, "text": TEMPLATE},
        )
        if status == 204:
            sent += 1
        elif status == 403:
            continue  # 群未启用该插件
        else:
            print(f"send to group {group_id} failed: status={status}", flush=True)
    if sent:
        with state_lock:
            state["last_reset_key"] = key
        save_state()
        print(f"sent reset reminder to {sent} group(s) for {key}", flush=True)


class CommandHandler(BaseHTTPRequestHandler):
    def log_message(self, *_args: Any) -> None:
        return

    def do_POST(self) -> None:  # noqa: N802
        length = int(self.headers.get("Content-Length", "0"))
        raw = self.rfile.read(min(length, 64 * 1024))
        if self.path == "/command":
            try:
                event = json.loads(raw or b"{}")
            except ValueError:
                event = {}
            reply = status_text() if str(event.get("command", "")) == "/codex" else "未知命令"
            self.send_json({"handled": True, "reply": {"text": reply}})
            return
        self.send_response(204)
        self.end_headers()

    def send_json(self, payload: dict[str, Any]) -> None:
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def serve_commands() -> None:
    server = ThreadingHTTPServer(("0.0.0.0", COMMAND_PORT), CommandHandler)
    server.serve_forever()


def main() -> None:
    if not TOKEN:
        raise SystemExit("JXH_PLUGIN_TOKEN is required")
    load_state()
    threading.Thread(target=serve_commands, daemon=True).start()
    last_heartbeat = 0.0
    while True:
        now = time.monotonic()
        if now - last_heartbeat >= 15:
            heartbeat()
            last_heartbeat = now
        try:
            poll_once()
        except Exception as error:  # noqa: BLE001 - example plugin keeps running
            print(f"poll failed: {error}", flush=True)
        time.sleep(max(5, POLL_SECONDS))


if __name__ == "__main__":
    main()
