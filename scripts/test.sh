#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_DIR"

echo "[1/4] Shell syntax checks"
bash -n \
  bin/builder-up \
  install.sh \
  scripts/agy-osc7501.sh \
  scripts/blinkt-watch.sh \
  scripts/pr-board.sh \
  scripts/remote-agent.sh \
  scripts/test-board.sh \
  scripts/test.sh

echo "[2/4] Hook JSON validation"
jq empty config/hooks.rex-osc7501.json

echo "[3/4] Remote agent wrapper checks"
python3 - "$REPO_DIR" <<'PY'
import os
import subprocess
import tempfile

repo = os.sys.argv[1]
with tempfile.TemporaryDirectory() as td:
    shim = os.path.join(td, "agy")
    with open(shim, "w") as f:
        f.write('#!/usr/bin/env bash\nprintf "%s\\n" "$@"\n')
    os.chmod(shim, 0o755)
    env = {
        **os.environ,
        "PATH": f"{td}:{os.environ['PATH']}",
        "FLIGHTDECK_WORKER_BG": "",
    }
    env.pop("FLIGHTDECK_REMOTE_MODEL", None)
    env.pop("FLIGHTDECK_REMOTE_PROJECT", None)

    out = subprocess.check_output([f"{repo}/scripts/remote-agent.sh"], env=env).decode().splitlines()
    assert out == ["--remote-agent", "--model", "gemini-4-hydrogen-medium"], out

    out2 = subprocess.check_output(
        [f"{repo}/scripts/remote-agent.sh", "--model", "gemini-4-hydrogen-high"],
        env={**env, "FLIGHTDECK_REMOTE_PROJECT": "proj-1"},
    ).decode().splitlines()
    assert out2 == ["--remote-agent", "--project", "proj-1", "--model", "gemini-4-hydrogen-high"], out2
PY

echo "[4/4] Blinkt hook & watcher integration checks"
python3 - "$REPO_DIR" <<'PY'
import json
import os
import subprocess
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

repo = os.sys.argv[1]
events = []

class MockBlinkt(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass
    def do_GET(self):
        events.append(("GET", self.path, None))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"active_source":"blocky","leases":[]}')
    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode()) if length else None
        events.append(("POST", self.path, body))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"ok":true}')
    def do_DELETE(self):
        events.append(("DELETE", self.path, None))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"cleared":true}')

srv = HTTPServer(("127.0.0.1", 0), MockBlinkt)
port = srv.server_address[1]
threading.Thread(target=srv.serve_forever, daemon=True).start()
addr = f"127.0.0.1:{port}"

try:
    # Standalone agy outside FlightDeck must not call Blinkt
    clean_env = {k: v for k, v in os.environ.items() if not k.startswith("FLIGHTDECK_")}
    clean_env["BLINKT_ADDR"] = addr
    out = subprocess.check_output([f"{repo}/scripts/agy-osc7501.sh", "working"], input=b"{}", env=clean_env)
    assert out.strip() == b"{}", out
    assert len(events) == 0, events

    # Orchestrator lifecycle hooks
    orch_env = {**clean_env, "FLIGHTDECK_ROLE": "orchestrator", "FLIGHTDECK_SESSION": "FD-FlightDeck"}
    for arg, payload in [
        ("working", b"{}"),
        ("stop", b'{"terminationReason":"model_stop"}'),
        ("stop", b'{"error":"limit"}'),
        ("stop", b'{"terminationReason":"USER_CANCELED"}'),
    ]:
        out = subprocess.check_output([f"{repo}/scripts/agy-osc7501.sh", arg], input=payload, env=orch_env)
        assert out.strip() == b"{}", out

    assert events[0][2]["mode"] == "pulse" and events[0][2]["color"] == "blue"
    assert events[1][2]["mode"] == "flash" and events[1][2]["color"] == "red" and events[1][2]["priority"] == 50
    assert events[2][2]["mode"] == "flash" and events[2][2]["priority"] == 60
    assert events[3][0:2] == ("DELETE", "/v1/lease/flightdeck-FD-FlightDeck-orchestrator")

    events.clear()

    # Watcher: 0 -> 1 -> 2 -> 1 -> session ended
    with tempfile.TemporaryDirectory() as td:
        step_file = os.path.join(td, "step")
        with open(step_file, "w") as f:
            f.write("0")
        rex_shim = os.path.join(td, "rex")
        with open(rex_shim, "w") as f:
            f.write(f"""#!/usr/bin/env bash
step=$(cat "{step_file}")
echo $((step + 1)) > "{step_file}"
case "$step" in
  0) echo '{{"blocks":[{{"label":"orchestrator"}},{{"label":"prs"}},{{"label":"tests"}}]}}' ;;
  1) echo '{{"blocks":[{{"label":"orchestrator"}},{{"label":"agent-1"}},{{"label":"prs"}},{{"label":"tests"}}]}}' ;;
  2) echo '{{"blocks":[{{"label":"orchestrator"}},{{"label":"agent-1"}},{{"label":"agent-2"}},{{"label":"prs"}},{{"label":"tests"}}]}}' ;;
  3) echo '{{"blocks":[{{"label":"orchestrator"}},{{"label":"agent-1"}},{{"label":"prs"}},{{"label":"tests"}}]}}' ;;
  *) exit 1 ;;
esac
""")
        os.chmod(rex_shim, 0o755)
        rc = subprocess.call(
            [f"{repo}/scripts/blinkt-watch.sh", "session:test", "FD-FlightDeck"],
            env={
                **clean_env,
                "PATH": f"{td}:{os.environ['PATH']}",
                "BLINKT_POLL_SECONDS": "0.1",
                "BLINKT_LEASE_TTL": "5",
            },
        )
        assert rc == 0, rc

    effects = [(b["mode"], b["color"], b["label"]) for m, p, b in events if m == "POST" and p == "/v1/effect"]
    deletes = [p for m, p, _ in events if m == "DELETE"]
    assert effects == [
        ("wipe-right", "green", "agent-created"),
        ("wipe-right", "green", "agent-created"),
        ("wipe-left", "red", "agent-destroyed"),
    ], effects
    assert "/v1/lease/flightdeck-FD-FlightDeck-orchestrator" in deletes
    assert "/v1/lease/flightdeck-FD-FlightDeck" in deletes
finally:
    srv.shutdown()
PY

echo "All FlightDeck checks passed."
