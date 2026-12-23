#!/usr/bin/env python3
"""End-to-end tests for scripts/xiaomi13-mcp-bridge (stdlib only).

Run:
    python scripts/test_xiaomi13_mcp_bridge.py -v

The bridge is started as a real subprocess and talks to a local mock MCP server
built on http.server.ThreadingHTTPServer.  Tests cover:
  * concurrent dispatch of two 300 ms tools/call lines in < 550 ms
  * concurrent stdout line integrity (large Unicode payloads)
  * JSON-RPC batch array forwarding and single-line array response
  * thread-safe Mcp-Session-Id propagation (including from a batch response)
  * HTTP 404 -> clear session -> retry exactly once
  * offline initialize/tools/list disk-cache fallback, per-item batch fallback,
    tools/call isError shape, and notifications producing no stdout
  * live discovery caching (single + batch responses) used after the server stops
  * default 60 s timeout / PHONE_MCP_TIMEOUT override and worker-count config
  * EOF drains in-flight requests before the process exits
"""

import json
import os
import queue
import runpy
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

BRIDGE_PATH = Path(__file__).resolve().with_name("xiaomi13-mcp-bridge")


# ---------------------------------------------------------------------------
# Mock MCP HTTP server
# ---------------------------------------------------------------------------


class MockMcpServer:
    """Threaded mock MCP endpoint.  ``behavior(payload, headers)`` returns
    ``(status, extra_headers, body_or_None)``, or ``None`` to drop the connection
    without replying (simulates an unreachable tunnel).  ``headers`` keys are
    lowercase.
    """

    def __init__(self, behavior):
        self.behavior = behavior
        self.lock = threading.Lock()
        self.requests = []
        self.active = 0
        self.max_active = 0
        self._stopped = False
        server = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):  # noqa: A002 - stdlib signature
                pass

            def do_POST(self):
                try:
                    length = int(self.headers.get("Content-Length") or 0)
                except ValueError:
                    length = 0
                raw = self.rfile.read(length) if length > 0 else b""
                try:
                    payload = json.loads(raw.decode("utf-8"))
                except Exception:
                    payload = None
                record = {
                    "payload": payload,
                    "raw": raw,
                    "headers": {k.lower(): v for k, v in self.headers.items()},
                    "path": self.path,
                }
                server._enter(record)
                try:
                    result = server.behavior(payload, record["headers"])
                except Exception as exc:  # pragma: no cover - test diagnostic
                    result = (500, {}, {"error": f"mock failure: {exc!r}"})
                finally:
                    server._leave()

                if result is None:
                    # Simulate a dead tunnel: close without writing any HTTP reply.
                    self.close_connection = True
                    try:
                        self.connection.close()
                    except OSError:
                        pass
                    return
                status, extra_headers, body = result

                data = b""
                if body is not None:
                    data = body if isinstance(body, bytes) else json.dumps(body).encode("utf-8")
                try:
                    self.send_response(status)
                    for key, value in (extra_headers or {}).items():
                        self.send_header(key, value)
                    if body is not None:
                        self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    if data:
                        self.wfile.write(data)
                        self.wfile.flush()
                except OSError:
                    # Bridge timed out / disconnected before our reply was written.
                    pass

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.httpd.daemon_threads = True
        self.port = self.httpd.server_address[1]
        self._thread = threading.Thread(
            target=self.httpd.serve_forever,
            kwargs={"poll_interval": 0.02},
            daemon=True,
        )

    @property
    def url(self):
        return f"http://127.0.0.1:{self.port}/mcp"

    def start(self):
        self._thread.start()
        return self

    def _enter(self, record):
        with self.lock:
            self.requests.append(record)
            self.active += 1
            if self.active > self.max_active:
                self.max_active = self.active

    def _leave(self):
        with self.lock:
            self.active -= 1

    def stop(self):
        if self._stopped:
            return
        self._stopped = True
        try:
            self.httpd.shutdown()
        finally:
            self.httpd.server_close()
        self._thread.join(timeout=3)

    def requests_for_id(self, msg_id):
        with self.lock:
            return [
                r
                for r in self.requests
                if isinstance(r["payload"], dict) and r["payload"].get("id") == msg_id
            ]

    def has_request(self, predicate):
        with self.lock:
            return any(predicate(r) for r in self.requests)


# ---------------------------------------------------------------------------
# Bridge subprocess harness
# ---------------------------------------------------------------------------


class BridgeProcess:
    def __init__(self, *, url, home, env=None):
        child_env = os.environ.copy()
        for key in list(child_env):
            if key.upper() in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"):
                child_env.pop(key, None)
        child_env.update(
            {
                "PHONE_MCP_URL": url,
                "PHONE_MCP_TOKEN": "test-token",
                "PHONE_MCP_TIMEOUT": "5",
                "PHONE_MCP_MAX_WORKERS": "8",
                "HOME": str(home),
                "USERPROFILE": str(home),
                "PYTHONIOENCODING": "utf-8",
                "PYTHONUNBUFFERED": "1",
                "NO_PROXY": "127.0.0.1,localhost",
                "no_proxy": "127.0.0.1,localhost",
            }
        )
        if env:
            child_env.update(env)
        self.proc = subprocess.Popen(
            [sys.executable, str(BRIDGE_PATH)],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            bufsize=1,
            env=child_env,
            cwd=str(BRIDGE_PATH.parent),
        )
        self._lines = queue.Queue()
        self._stderr_lines = []
        self._stdout_thread = threading.Thread(target=self._read_stdout, daemon=True)
        self._stderr_thread = threading.Thread(target=self._read_stderr, daemon=True)
        self._stdout_thread.start()
        self._stderr_thread.start()

    def _read_stdout(self):
        try:
            for line in self.proc.stdout:
                self._lines.put(line)
        finally:
            self._lines.put(None)

    def _read_stderr(self):
        try:
            for line in self.proc.stderr:
                self._stderr_lines.append(line)
        except Exception:
            pass

    @property
    def stderr_text(self):
        return "".join(self._stderr_lines)

    def send(self, payload):
        """Write one JSONL line (a request object, a batch list, or raw text)."""
        if isinstance(payload, str):
            line = payload
        else:
            line = json.dumps(payload, ensure_ascii=False)
        self.proc.stdin.write(line + "\n")
        self.proc.stdin.flush()

    def read_line(self, timeout=5.0):
        try:
            item = self._lines.get(timeout=timeout)
        except queue.Empty:
            raise AssertionError(
                f"timed out after {timeout}s waiting for a bridge stdout line; "
                f"stderr={self.stderr_text!r}"
            )
        if item is None:
            raise EOFError(
                f"bridge stdout closed unexpectedly; stderr={self.stderr_text!r}"
            )
        return item

    def read_json(self, timeout=5.0):
        line = self.read_line(timeout=timeout)
        try:
            return json.loads(line)
        except json.JSONDecodeError as exc:
            raise AssertionError(
                f"stdout line was not valid standalone JSON ({exc}): {line[:400]!r}"
            )

    def expect_no_output(self, timeout=0.3):
        try:
            item = self._lines.get(timeout=timeout)
        except queue.Empty:
            return
        if item is None:
            raise AssertionError(
                f"bridge stdout closed while expecting no output; stderr={self.stderr_text!r}"
            )
        raise AssertionError(f"unexpected bridge stdout line: {item[:400]!r}")

    def assert_eof(self, timeout=3.0):
        try:
            item = self._lines.get(timeout=timeout)
        except queue.Empty:
            raise AssertionError(f"bridge stdout did not reach EOF within {timeout}s")
        if item is not None:
            raise AssertionError(f"unexpected bridge stdout line before EOF: {item[:400]!r}")

    def close_stdin(self):
        try:
            self.proc.stdin.close()
        except Exception:
            pass

    def wait(self, timeout=5.0):
        code = self.proc.wait(timeout=timeout)
        self._stdout_thread.join(timeout=1.0)
        self._stderr_thread.join(timeout=1.0)
        return code

    def stop(self):
        if self.proc.poll() is None:
            try:
                self.proc.kill()
            except Exception:
                pass
            try:
                self.proc.wait(timeout=3)
            except Exception:
                pass
        for stream in (self.proc.stdin, self.proc.stdout, self.proc.stderr):
            try:
                stream.close()
            except Exception:
                pass


# ---------------------------------------------------------------------------
# Small helpers
# ---------------------------------------------------------------------------


def make_home(test_case):
    tmp = tempfile.TemporaryDirectory(prefix="xiaomi13-mcp-bridge-test-")
    test_case.addCleanup(tmp.cleanup)
    return Path(tmp.name)


def cache_path(home):
    return home / ".config" / "android-scaffold" / "discovery_cache.json"


def write_cache(home, data):
    path = cache_path(home)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")
    return path


def read_cache(home):
    return json.loads(cache_path(home).read_text(encoding="utf-8"))


def start_bridge(test_case, *, url, home, env=None):
    bridge = BridgeProcess(url=url, home=home, env=env)
    test_case.addCleanup(bridge.stop)
    return bridge


def start_server(test_case, behavior):
    server = MockMcpServer(behavior)
    server.start()
    test_case.addCleanup(server.stop)
    return server


def load_bridge_namespace(**env_overrides):
    """Execute the extension-less bridge script for its top-level config values."""
    keys = ("PHONE_MCP_TIMEOUT", "PHONE_MCP_MAX_WORKERS", "PHONE_MCP_URL")
    saved = {key: os.environ.get(key) for key in keys}
    try:
        for key in keys:
            os.environ.pop(key, None)
        os.environ.update(env_overrides)
        return runpy.run_path(str(BRIDGE_PATH), run_name="xiaomi13_mcp_bridge_test_ns")
    finally:
        for key, value in saved.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value


# ---------------------------------------------------------------------------
# Behaviors
# ---------------------------------------------------------------------------


def offline_behavior(payload, headers):
    """Drop the connection without a reply, like an unreachable phone/tunnel."""
    return None


def live_behavior(payload, headers):
    """Concurrency / batch / session-propagation scenario."""
    if not headers.get("authorization", "").startswith("Bearer "):
        return 401, {}, {"error": "missing bearer token"}

    if isinstance(payload, list):
        responses = []
        for req in reversed(payload):
            if not isinstance(req, dict) or req.get("id") is None:
                continue
            method = req.get("method")
            if method == "tools/call":
                name = (req.get("params") or {}).get("name") or "?"
                responses.append(
                    {
                        "jsonrpc": "2.0",
                        "id": req["id"],
                        "result": {
                            "content": [{"type": "text", "text": f"batch:{name}"}],
                            "isError": False,
                        },
                    }
                )
            elif method == "ping":
                responses.append({"jsonrpc": "2.0", "id": req["id"], "result": {}})
            else:
                responses.append(
                    {
                        "jsonrpc": "2.0",
                        "id": req["id"],
                        "error": {"code": -32601, "message": "Method not found"},
                    }
                )
        # A batch response can (re)establish the session id.
        return 200, {"Mcp-Session-Id": "sess-batch-1"}, responses

    method = payload.get("method")
    msg_id = payload.get("id")
    if method == "initialize":
        return 200, {"Mcp-Session-Id": "sess-1"}, {
            "jsonrpc": "2.0",
            "id": msg_id,
            "result": {
                "protocolVersion": (payload.get("params") or {}).get(
                    "protocolVersion", "2025-03-26"
                ),
                "capabilities": {"tools": {"listChanged": False}},
                "serverInfo": {"name": "mock-live-server", "version": "4.1.0"},
                "instructions": "mock live instructions",
            },
        }
    if method == "notifications/initialized":
        return 202, {}, None
    if method == "ping":
        return 200, {}, {"jsonrpc": "2.0", "id": msg_id, "result": {}}
    if method == "tools/call":
        params = payload.get("params") or {}
        name = params.get("name", "")
        arguments = params.get("arguments") or {}
        if name.startswith("slow"):
            time.sleep(0.30)
            text = "slow:" + name
        elif name.startswith("big"):
            time.sleep(0.05)
            text = name + "|" + ("大数据" * 12000)
        else:
            time.sleep(0.01)
            text = "echo:" + str(arguments.get("q", name))
        return 200, {}, {
            "jsonrpc": "2.0",
            "id": msg_id,
            "result": {
                "content": [{"type": "text", "text": text}],
                "isError": False,
            },
        }
    return 200, {}, {
        "jsonrpc": "2.0",
        "id": msg_id,
        "error": {"code": -32601, "message": "Method not found"},
    }


def ok_item(req):
    method = req.get("method")
    msg_id = req.get("id")
    if method == "initialize":
        return {
            "jsonrpc": "2.0",
            "id": msg_id,
            "result": {
                "protocolVersion": "2025-03-26",
                "capabilities": {"tools": {"listChanged": False}},
                "serverInfo": {"name": "mock-session-server", "version": "1.0.0"},
                "instructions": "session test",
            },
        }
    if method == "tools/call":
        return {
            "jsonrpc": "2.0",
            "id": msg_id,
            "result": {
                "content": [{"type": "text", "text": "ok"}],
                "isError": False,
            },
        }
    return {"jsonrpc": "2.0", "id": msg_id, "result": {}}


def ok_body(payload):
    if isinstance(payload, list):
        return [ok_item(req) for req in payload if isinstance(req, dict) and req.get("id") is not None]
    return ok_item(payload)


def make_session_behavior():
    state = {"valid": {"sess-1"}, "issued": "sess-1", "always_404": False}
    lock = threading.Lock()

    def behavior(payload, headers):
        hdr = headers.get("mcp-session-id")
        with lock:
            valid = set(state["valid"])
            issued = state["issued"]
            always_404 = state["always_404"]
        if always_404:
            return 404, {}, {"error": "session expired"}
        if hdr is None:
            # Either the first initialize or a retry after clearing a stale session.
            return 200, {"Mcp-Session-Id": issued}, ok_body(payload)
        if hdr not in valid:
            return 404, {}, {"error": "unknown session"}
        return 200, {}, ok_body(payload)

    return behavior, state, lock


def make_discovery_behavior():
    state = {"tools_version": 1}
    lock = threading.Lock()

    def item(req):
        method = req.get("method")
        msg_id = req.get("id")
        if method == "initialize":
            return {
                "jsonrpc": "2.0",
                "id": msg_id,
                "result": {
                    "protocolVersion": "2025-03-26",
                    "capabilities": {"tools": {"listChanged": False}},
                    "serverInfo": {"name": "live-discovery-server", "version": "9.9.9"},
                    "instructions": "live discovery instructions",
                },
            }
        if method == "tools/list":
            with lock:
                version = state["tools_version"]
            if version == 1:
                tools = [{"name": "phone_status", "description": "v1 status"}]
            else:
                tools = [
                    {"name": "phone_status", "description": "v2 状态"},
                    {"name": "cdp_list_targets", "description": "v2 targets"},
                ]
            return {"jsonrpc": "2.0", "id": msg_id, "result": {"tools": tools}}
        if method == "ping":
            return {"jsonrpc": "2.0", "id": msg_id, "result": {}}
        return {
            "jsonrpc": "2.0",
            "id": msg_id,
            "error": {"code": -32601, "message": "Method not found"},
        }

    def behavior(payload, headers):
        if isinstance(payload, list):
            return 200, {}, [
                item(req)
                for req in payload
                if isinstance(req, dict) and req.get("id") is not None
            ]
        return 200, {"Mcp-Session-Id": "disc-sess"}, item(payload)

    return behavior, state


# ---------------------------------------------------------------------------
# Tests
# ---------------------------------------------------------------------------


class BridgeTests(unittest.TestCase):
    maxDiff = None

    # -- live server: concurrency, batches, stdout integrity, sessions ---------

    def test_concurrent_dispatch_batch_sessions_and_line_integrity(self):
        server = start_server(self, live_behavior)
        home = make_home(self)
        bridge = start_bridge(self, url=server.url, home=home)

        # initialize establishes session sess-1
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-03-26",
                    "capabilities": {},
                    "clientInfo": {"name": "bridge-test", "version": "1.0"},
                },
            }
        )
        init = bridge.read_json(timeout=10)
        self.assertEqual(init["id"], 1)
        self.assertEqual(init["result"]["serverInfo"]["name"], "mock-live-server")
        with server.lock:
            first_headers = server.requests[0]["headers"]
        self.assertEqual(first_headers.get("authorization"), "Bearer test-token")
        self.assertNotIn("mcp-session-id", first_headers)

        # --- concurrency: two 300 ms calls must overlap ---
        t0 = time.monotonic()
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 2,
                "method": "tools/call",
                "params": {"name": "slow-A", "arguments": {}},
            }
        )
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 3,
                "method": "tools/call",
                "params": {"name": "slow-B", "arguments": {}},
            }
        )
        slow_responses = [bridge.read_json(timeout=5) for _ in range(2)]
        elapsed = time.monotonic() - t0
        self.assertLess(
            elapsed,
            0.55,
            f"two 300ms tools/call lines took {elapsed:.3f}s; expected concurrent dispatch",
        )
        self.assertEqual({r["id"] for r in slow_responses}, {2, 3})
        self.assertEqual(
            {r["result"]["content"][0]["text"] for r in slow_responses},
            {"slow:slow-A", "slow:slow-B"},
        )
        with server.lock:
            max_active = server.max_active
            slow_reqs = [
                r
                for r in server.requests
                if isinstance(r["payload"], dict)
                and r["payload"].get("id") in (2, 3)
            ]
        self.assertGreaterEqual(max_active, 2, "mock server never saw two overlapping requests")
        self.assertEqual(len(slow_reqs), 2)
        for req in slow_reqs:
            self.assertEqual(req["headers"].get("mcp-session-id"), "sess-1")

        # --- several large Unicode replies in flight: every stdout line must stand alone ---
        big_count = 6
        expected_big_ids = set(range(10, 10 + big_count))
        for i in range(big_count):
            bridge.send(
                {
                    "jsonrpc": "2.0",
                    "id": 10 + i,
                    "method": "tools/call",
                    "params": {"name": f"big-{i}", "arguments": {}},
                }
            )
        big_responses = [bridge.read_json(timeout=10) for _ in range(big_count)]
        self.assertEqual({r["id"] for r in big_responses}, expected_big_ids)
        expected_len = len("big-0|") + len("大数据" * 12000)
        for response in big_responses:
            text = response["result"]["content"][0]["text"]
            self.assertEqual(len(text), expected_len)
            self.assertTrue(text.startswith(f"big-{response['id'] - 10}|"))
            self.assertTrue(text.endswith("大数据"))

        # --- UTF-8 tool arguments survive stdin and the JSON-escaped stdout ---
        query = "搜索 中文 🚀"
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 16,
                "method": "tools/call",
                "params": {"name": "echo-unicode", "arguments": {"q": query}},
            }
        )
        echo = bridge.read_json(timeout=5)
        self.assertEqual(echo["result"]["content"][0]["text"], "echo:" + query)

        # --- batch array is forwarded as one array and answered as one JSON line ---
        batch = [
            {
                "jsonrpc": "2.0",
                "id": 101,
                "method": "tools/call",
                "params": {"name": "batch-A", "arguments": {}},
            },
            {
                "jsonrpc": "2.0",
                "id": 102,
                "method": "tools/call",
                "params": {"name": "batch-B", "arguments": {}},
            },
            {
                "jsonrpc": "2.0",
                "id": 103,
                "method": "tools/call",
                "params": {"name": "batch-C", "arguments": {}},
            },
        ]
        bridge.send(batch)
        batch_response = bridge.read_json(timeout=5)
        self.assertIsInstance(batch_response, list)
        # Mock replies in reverse order: the bridge must preserve the server's array.
        self.assertEqual([r["id"] for r in batch_response], [103, 102, 101])
        self.assertEqual(
            {r["result"]["content"][0]["text"] for r in batch_response},
            {"batch:batch-A", "batch:batch-B", "batch:batch-C"},
        )
        with server.lock:
            last = server.requests[-1]
        self.assertIsInstance(last["payload"], list)
        self.assertEqual([req["id"] for req in last["payload"]], [101, 102, 103])
        self.assertEqual(last["headers"].get("mcp-session-id"), "sess-1")

        # --- session id returned by the batch response is used afterwards ---
        bridge.send({"jsonrpc": "2.0", "id": 17, "method": "ping"})
        ping = bridge.read_json(timeout=5)
        self.assertEqual(ping, {"jsonrpc": "2.0", "id": 17, "result": {}})
        with server.lock:
            ping_req = server.requests[-1]
        self.assertEqual(ping_req["payload"]["id"], 17)
        self.assertEqual(ping_req["headers"].get("mcp-session-id"), "sess-batch-1")

        # --- notifications (202, empty body) produce no stdout line ---
        bridge.send(
            {"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
        )
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline:
            if server.has_request(
                lambda r: isinstance(r["payload"], dict)
                and r["payload"].get("method") == "notifications/initialized"
            ):
                break
            time.sleep(0.02)
        else:
            self.fail("mock server never received the notification")
        bridge.expect_no_output(0.3)
        # The next line must be the ping reply, i.e. the notification emitted nothing.
        bridge.send({"jsonrpc": "2.0", "id": 18, "method": "ping"})
        ping2 = bridge.read_json(timeout=5)
        self.assertEqual(ping2, {"jsonrpc": "2.0", "id": 18, "result": {}})

        # A notification-only batch must not emit stdout either, even when the
        # mock replies 200 with an empty JSON array (live_behavior does that).
        bridge.send(
            [{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}]
        )
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline:
            if server.has_request(
                lambda r: isinstance(r["payload"], list)
                and len(r["payload"]) == 1
                and isinstance(r["payload"][0], dict)
                and r["payload"][0].get("method") == "notifications/initialized"
            ):
                break
            time.sleep(0.02)
        else:
            self.fail("mock server never received the notification-only batch")
        bridge.expect_no_output(0.3)

        # --- EOF: clean exit, no stray output ---
        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")
        self.assertEqual(bridge.stderr_text, "")

    # -- session expiry: 404 -> clear -> retry exactly once --------------------

    def test_http_404_clears_session_and_retries_once(self):
        behavior, state, state_lock = make_session_behavior()
        server = start_server(self, behavior)
        home = make_home(self)
        bridge = start_bridge(self, url=server.url, home=home)

        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26", "capabilities": {}},
            }
        )
        self.assertEqual(bridge.read_json(timeout=10)["id"], 1)

        # Normal request carries sess-1.
        bridge.send({"jsonrpc": "2.0", "id": 2, "method": "ping"})
        self.assertEqual(bridge.read_json(timeout=5)["id"], 2)
        attempt2 = server.requests_for_id(2)
        self.assertEqual(len(attempt2), 1)
        self.assertEqual(attempt2[0]["headers"].get("mcp-session-id"), "sess-1")

        # Simulate daemon restart: sess-1 is gone, next session is sess-2.
        with state_lock:
            state["valid"] = {"sess-2"}
            state["issued"] = "sess-2"

        bridge.send({"jsonrpc": "2.0", "id": 3, "method": "ping"})
        resp3 = bridge.read_json(timeout=5)
        self.assertEqual(resp3, {"jsonrpc": "2.0", "id": 3, "result": {}})
        attempts = server.requests_for_id(3)
        self.assertEqual(len(attempts), 2, "404 should trigger exactly one retry")
        self.assertEqual(attempts[0]["headers"].get("mcp-session-id"), "sess-1")
        self.assertNotIn(
            "mcp-session-id",
            attempts[1]["headers"],
            "retry after clearing the session must not send the stale header",
        )
        self.assertEqual(attempts[0]["payload"], attempts[1]["payload"])

        # The id returned by the retry response is used for subsequent requests.
        bridge.send({"jsonrpc": "2.0", "id": 4, "method": "ping"})
        self.assertEqual(bridge.read_json(timeout=5)["id"], 4)
        attempt4 = server.requests_for_id(4)
        self.assertEqual(len(attempt4), 1)
        self.assertEqual(attempt4[0]["headers"].get("mcp-session-id"), "sess-2")

        # A batch request that hits an expired session is retried as one batch.
        with state_lock:
            state["valid"] = {"sess-3"}
            state["issued"] = "sess-3"
        bridge.send(
            [
                {"jsonrpc": "2.0", "id": 5, "method": "ping"},
                {
                    "jsonrpc": "2.0",
                    "id": 6,
                    "method": "tools/call",
                    "params": {"name": "x", "arguments": {}},
                },
            ]
        )
        batch_resp = bridge.read_json(timeout=5)
        self.assertIsInstance(batch_resp, list)
        self.assertEqual([r["id"] for r in batch_resp], [5, 6])
        with server.lock:
            batch_attempts = [
                r for r in server.requests if isinstance(r["payload"], list)
            ]
        self.assertEqual(len(batch_attempts), 2, "batch 404 should be retried exactly once")
        self.assertEqual(batch_attempts[0]["headers"].get("mcp-session-id"), "sess-2")
        self.assertNotIn("mcp-session-id", batch_attempts[1]["headers"])
        self.assertEqual(batch_attempts[0]["payload"], batch_attempts[1]["payload"])

        # A retry that also fails is reported as a fallback and is not retried again.
        with state_lock:
            state["always_404"] = True
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 8,
                "method": "tools/call",
                "params": {"name": "will-fail", "arguments": {}},
            }
        )
        resp8 = bridge.read_json(timeout=5)
        self.assertTrue(resp8["result"]["isError"])
        self.assertIn("after retry", resp8["result"]["content"][0]["text"])
        attempts8 = server.requests_for_id(8)
        self.assertEqual(len(attempts8), 2)
        self.assertEqual(attempts8[0]["headers"].get("mcp-session-id"), "sess-3")
        self.assertNotIn("mcp-session-id", attempts8[1]["headers"])

        # Session was cleared by the failed retry: a request without a session
        # that gets 404 is not retried (there is no session to clear).
        bridge.send({"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": {"name": "y"}})
        resp9 = bridge.read_json(timeout=5)
        self.assertTrue(resp9["result"]["isError"])
        attempts9 = server.requests_for_id(9)
        self.assertEqual(len(attempts9), 1)
        self.assertNotIn("mcp-session-id", attempts9[0]["headers"])

        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")

    # -- offline cache fallback -------------------------------------------------

    def test_offline_cache_fallback_including_per_item_batch(self):
        home = make_home(self)
        cached = {
            "initialize": {
                "protocolVersion": "2025-03-26",
                "capabilities": {"tools": {"listChanged": False}},
                "serverInfo": {"name": "cached-server", "version": "0.0.1"},
                "instructions": "cached instructions 中文",
            },
            "tools_list": {
                "tools": [
                    {"name": "phone_status", "description": "状态"},
                    {"name": "phone_ui_tree", "description": "tree"},
                ]
            },
        }
        write_cache(home, cached)
        server = start_server(self, offline_behavior)
        bridge = start_bridge(
            self,
            url=server.url,
            home=home,
            env={"PHONE_MCP_TIMEOUT": "2", "PHONE_MCP_MAX_WORKERS": "8"},
        )

        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26", "capabilities": {}},
            }
        )
        init = bridge.read_json(timeout=10)
        self.assertEqual(init["id"], 1)
        self.assertEqual(init["result"], cached["initialize"])

        bridge.send({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
        tools = bridge.read_json(timeout=5)
        self.assertEqual(tools["result"], cached["tools_list"])

        bridge.send({"jsonrpc": "2.0", "id": 3, "method": "ping"})
        self.assertEqual(bridge.read_json(timeout=5), {"jsonrpc": "2.0", "id": 3, "result": {}})

        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 4,
                "method": "tools/call",
                "params": {"name": "phone_status", "arguments": {}},
            }
        )
        call = bridge.read_json(timeout=5)
        result = call["result"]
        self.assertEqual(set(result), {"content", "isError"})
        self.assertIs(result["isError"], True)
        self.assertEqual(len(result["content"]), 1)
        self.assertEqual(result["content"][0]["type"], "text")
        self.assertIn("phone scaffold", result["content"][0]["text"])

        bridge.send({"jsonrpc": "2.0", "id": 5, "method": "no/such/method"})
        unknown = bridge.read_json(timeout=5)
        self.assertEqual(unknown["error"]["code"], -32000)
        self.assertIn("phone scaffold", unknown["error"]["message"])

        # Notification offline: no stdout line.
        bridge.send({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}})
        bridge.expect_no_output(0.3)

        # Mixed batch: each request gets its own fallback, notification is omitted.
        batch = [
            {
                "jsonrpc": "2.0",
                "id": 10,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26"},
            },
            {"jsonrpc": "2.0", "id": 11, "method": "tools/list"},
            {"jsonrpc": "2.0", "id": 12, "method": "ping"},
            {
                "jsonrpc": "2.0",
                "id": 13,
                "method": "tools/call",
                "params": {"name": "phone_status", "arguments": {}},
            },
            {"jsonrpc": "2.0", "id": 14, "method": "no/such/method"},
            {"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}},
        ]
        bridge.send(batch)
        batch_resp = bridge.read_json(timeout=10)
        self.assertIsInstance(batch_resp, list)
        self.assertEqual(len(batch_resp), 5)
        self.assertEqual([r["id"] for r in batch_resp], [10, 11, 12, 13, 14])
        by_id = {r["id"]: r for r in batch_resp}
        self.assertEqual(by_id[10]["result"], cached["initialize"])
        self.assertEqual(by_id[11]["result"], cached["tools_list"])
        self.assertEqual(by_id[12], {"jsonrpc": "2.0", "id": 12, "result": {}})
        self.assertIs(by_id[13]["result"]["isError"], True)
        self.assertEqual(by_id[13]["result"]["content"][0]["type"], "text")
        self.assertIn("phone scaffold", by_id[13]["result"]["content"][0]["text"])
        self.assertEqual(by_id[14]["error"]["code"], -32000)
        self.assertIn("phone scaffold", by_id[14]["error"]["message"])
        bridge.expect_no_output(0.2)

        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")

    def test_offline_default_initialize_without_cache(self):
        home = make_home(self)
        server = start_server(self, offline_behavior)
        bridge = start_bridge(
            self, url=server.url, home=home, env={"PHONE_MCP_TIMEOUT": "2"}
        )

        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {"protocolVersion": "2025-06-18", "capabilities": {}},
            }
        )
        init = bridge.read_json(timeout=10)
        result = init["result"]
        self.assertEqual(result["protocolVersion"], "2025-06-18")
        self.assertEqual(result["capabilities"], {"tools": {"listChanged": False}})
        self.assertEqual(
            result["serverInfo"], {"name": "android-scaffold", "version": "1.2.1"}
        )
        self.assertIn("Headless Android remote-control scaffold", result["instructions"])

        # No tools_list cache: tools/list is a -32000 error, as in the old bridge.
        bridge.send({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
        resp2 = bridge.read_json(timeout=5)
        self.assertEqual(resp2["error"]["code"], -32000)
        self.assertIn("phone scaffold", resp2["error"]["message"])

        bridge.send({"jsonrpc": "2.0", "id": 3, "method": "ping"})
        self.assertEqual(bridge.read_json(timeout=5)["result"], {})

        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")

    # -- live discovery cache persists for later offline fallback ---------------

    def test_live_discovery_cache_refresh_single_and_batch_then_offline(self):
        behavior, state = make_discovery_behavior()
        server = start_server(self, behavior)
        home = make_home(self)
        bridge = start_bridge(self, url=server.url, home=home)

        # Single initialize response is cached.
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26", "capabilities": {}},
            }
        )
        live_init = bridge.read_json(timeout=10)["result"]
        self.assertEqual(live_init["serverInfo"]["name"], "live-discovery-server")
        self.assertEqual(read_cache(home)["initialize"], live_init)

        # Single tools/list response is cached (version 1).
        bridge.send({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
        live_tools_v1 = bridge.read_json(timeout=5)["result"]
        self.assertEqual([t["name"] for t in live_tools_v1["tools"]], ["phone_status"])
        self.assertEqual(read_cache(home)["tools_list"], live_tools_v1)

        # A batch response refreshes tools_list too (version 2).
        state["tools_version"] = 2
        bridge.send(
            [
                {"jsonrpc": "2.0", "id": 3, "method": "tools/list"},
                {"jsonrpc": "2.0", "id": 4, "method": "ping"},
            ]
        )
        batch_resp = bridge.read_json(timeout=5)
        self.assertIsInstance(batch_resp, list)
        live_tools_v2 = next(r["result"] for r in batch_resp if r["id"] == 3)
        self.assertEqual(
            [t["name"] for t in live_tools_v2["tools"]],
            ["phone_status", "cdp_list_targets"],
        )
        self.assertEqual(read_cache(home)["tools_list"], live_tools_v2)

        # Tunnel goes away; cached discovery must now answer initialize/tools/list.
        server.behavior = offline_behavior
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 5,
                "method": "initialize",
                "params": {"protocolVersion": "2025-03-26", "capabilities": {}},
            }
        )
        offline_init = bridge.read_json(timeout=5)
        self.assertEqual(offline_init["result"], live_init)

        bridge.send({"jsonrpc": "2.0", "id": 6, "method": "tools/list"})
        offline_tools = bridge.read_json(timeout=5)
        self.assertEqual(offline_tools["result"], live_tools_v2)

        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")

    # -- timeout / worker configuration ----------------------------------------

    def test_timeout_and_worker_defaults_from_environment(self):
        ns = load_bridge_namespace()
        self.assertEqual(ns["DEFAULT_TIMEOUT"], 60.0)
        self.assertEqual(ns["TIMEOUT"], 60.0)
        self.assertEqual(ns["DEFAULT_MAX_WORKERS"], 8)
        self.assertEqual(ns["MAX_WORKERS"], 8)

        ns = load_bridge_namespace(PHONE_MCP_TIMEOUT="2.5", PHONE_MCP_MAX_WORKERS="3")
        self.assertEqual(ns["TIMEOUT"], 2.5)
        self.assertEqual(ns["MAX_WORKERS"], 3)

        for bad_timeout in ("not-a-number", "0", "-1", ""):
            ns = load_bridge_namespace(PHONE_MCP_TIMEOUT=bad_timeout)
            self.assertEqual(ns["TIMEOUT"], 60.0, f"bad timeout {bad_timeout!r}")
        for bad_workers in ("nope", "0", "-2", ""):
            ns = load_bridge_namespace(PHONE_MCP_MAX_WORKERS=bad_workers)
            self.assertEqual(ns["MAX_WORKERS"], 8, f"bad workers {bad_workers!r}")

        source = BRIDGE_PATH.read_text(encoding="utf-8")
        self.assertNotIn("timeout=25", source, "old hard-coded 25s HTTP timeout still present")

    def test_configured_timeout_times_out_slow_http_request(self):
        def behavior(payload, headers):
            if isinstance(payload, dict) and payload.get("method") == "tools/call":
                time.sleep(1.0)
                return 200, {}, {
                    "jsonrpc": "2.0",
                    "id": payload.get("id"),
                    "result": {
                        "content": [{"type": "text", "text": "too-late"}],
                        "isError": False,
                    },
                }
            return 200, {}, {"jsonrpc": "2.0", "id": payload.get("id"), "result": {}}

        server = start_server(self, behavior)
        home = make_home(self)
        bridge = start_bridge(
            self,
            url=server.url,
            home=home,
            env={"PHONE_MCP_TIMEOUT": "0.25", "PHONE_MCP_MAX_WORKERS": "2"},
        )

        t0 = time.monotonic()
        bridge.send(
            {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "tools/call",
                "params": {"name": "sleepy", "arguments": {}},
            }
        )
        response = bridge.read_json(timeout=4)
        elapsed = time.monotonic() - t0
        self.assertLess(elapsed, 0.8, f"PHONE_MCP_TIMEOUT=0.25 was not applied ({elapsed:.3f}s)")
        self.assertGreaterEqual(elapsed, 0.15)
        self.assertIs(response["result"]["isError"], True)
        text = response["result"]["content"][0]["text"].lower()
        self.assertIn("timed out", text)
        bridge.expect_no_output(0.1)

        bridge.close_stdin()
        bridge.assert_eof(3)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")

    # -- EOF shutdown -----------------------------------------------------------

    def test_eof_waits_for_inflight_requests_and_exits_cleanly(self):
        def behavior(payload, headers):
            if isinstance(payload, dict) and payload.get("method") == "tools/call":
                time.sleep(0.25)
                name = (payload.get("params") or {}).get("name", "?")
                return 200, {}, {
                    "jsonrpc": "2.0",
                    "id": payload.get("id"),
                    "result": {
                        "content": [{"type": "text", "text": f"done:{name}"}],
                        "isError": False,
                    },
                }
            return 200, {}, {"jsonrpc": "2.0", "id": payload.get("id"), "result": {}}

        server = start_server(self, behavior)
        home = make_home(self)
        bridge = start_bridge(self, url=server.url, home=home)

        for msg_id, name in ((1, "eof-A"), (2, "eof-B")):
            bridge.send(
                {
                    "jsonrpc": "2.0",
                    "id": msg_id,
                    "method": "tools/call",
                    "params": {"name": name, "arguments": {}},
                }
            )
        # Close stdin immediately while both requests are still in flight.
        bridge.close_stdin()
        t0 = time.monotonic()
        responses = [bridge.read_json(timeout=5) for _ in range(2)]
        elapsed = time.monotonic() - t0
        self.assertEqual({r["id"] for r in responses}, {1, 2})
        self.assertEqual(
            {r["result"]["content"][0]["text"] for r in responses},
            {"done:eof-A", "done:eof-B"},
        )
        self.assertGreaterEqual(elapsed, 0.15, "requests should have been drained, not dropped")
        self.assertLess(elapsed, 2.0)
        self.assertEqual(bridge.wait(5), 0, f"stderr={bridge.stderr_text!r}")
        bridge.assert_eof(1.0)
        self.assertEqual(bridge.stderr_text, "")


if __name__ == "__main__":
    unittest.main(verbosity=2)
