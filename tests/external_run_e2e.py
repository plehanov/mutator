#!/usr/bin/env python3
"""Один вызов, живой фоновый монитор и реальные callback без опроса моделью."""
import argparse
import http.server
import json
import os
from pathlib import Path
import queue
import subprocess
import sys
import threading


ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--workspace", required=True, help="новый workspace для синтетических проверок")
    parser.add_argument("--binary", default=str(ROOT / "bin/mutator"))
    parser.add_argument("--affinity", choices=["cpuset", "process"], default="cpuset")
    args = parser.parse_args()
    workspace = Path(args.workspace).resolve()
    workspace.mkdir(parents=True, exist_ok=False)
    binary = str(Path(args.binary).resolve())

    def call(arguments, expected=0):
        result = subprocess.run([binary] + arguments, capture_output=True, text=True, timeout=25)
        if result.returncode != expected:
            raise AssertionError((result.returncode, result.stdout, result.stderr))
        return json.loads(result.stdout)

    subprocess.run([binary, "init", "--workspace", str(workspace)],
                   check=True, capture_output=True, text=True)
    host_path = workspace / "configs/host.json"
    host = json.loads(host_path.read_text())
    host.update(memory_mib=256, system_reserve_mib=512, max_parallel=1,
                initial_parallel=1, affinity_mode=args.affinity)
    host["tools"] = {"executables": {"python": sys.executable}}
    host_path.write_text(json.dumps(host, indent=2) + "\n")
    config = ROOT / "examples/external-engine/config.json"
    selection = "arithmetic-change,equivalent-change"
    base = ["mutation", "run-external", "--workspace", str(workspace),
            "--config", str(config), "--mutants", selection]
    checks = []

    sync = call(base)
    assert sync["complete"] and sync["success"], sync
    assert sync["notification"]["status"] == "not_configured"
    assert Path(sync["completion"]).is_file()
    checks.append("one_call_complete_report")

    receiver = workspace / "receive.py"
    received = workspace / "received.json"
    receiver.write_text(
        "import json, sys\nfrom pathlib import Path\n"
        f"Path({str(received)!r}).write_text(json.dumps(json.load(sys.stdin)))\n"
    )
    command_config = workspace / "notify-command.json"
    command_config.write_text(json.dumps({"version": 1, "command": [sys.executable, str(receiver)]}))
    command = call(base + ["--notify", str(command_config)])
    event = json.loads(received.read_text())
    assert command["notification"]["status"] == "delivered"
    assert event["complete"] and event["success"] and event["report"] == command["report"]
    checks.append("command_json_stdin_delivery")

    events = queue.Queue()
    fail = threading.Event()

    class Receiver(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            events.put((body, self.headers.get("X-Mutator-Event-ID")))
            self.send_response(503 if fail.is_set() else 204)
            self.end_headers()

        def log_message(self, *_):
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Receiver)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    gate = workspace / "release-engine"
    detached = None
    try:
        webhook = workspace / "notify-webhook.json"
        webhook.write_text(json.dumps({"version": 1, "webhook": f"http://127.0.0.1:{server.server_port}/event",
                                       "timeout_sec": 3}))
        gated_script = workspace / "gated-engine.py"
        original_engine = ROOT / "examples/external-engine/engine.py"
        gated_script.write_text(
            "import runpy, time\nfrom pathlib import Path\n"
            "deadline = time.monotonic() + 15\n"
            f"while not Path({str(gate)!r}).exists():\n"
            "    if time.monotonic() > deadline: raise SystemExit(2)\n"
            "    time.sleep(0.05)\n"
            f"runpy.run_path({str(original_engine)!r}, run_name='__main__')\n"
        )
        gated_config = workspace / "gated.json"
        config_data = json.loads(config.read_text())
        config_data["command"] = ["@python", str(gated_script)]
        config_data["dir"] = str(config.parent)
        gated_config.write_text(json.dumps(config_data))
        requests = [
            {"jsonrpc": "2.0", "id": 1, "method": "initialize",
             "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                        "clientInfo": {"name": "detached-test", "version": "1"}}},
            {"jsonrpc": "2.0", "id": 2, "method": "tools/call",
             "params": {"name": "mutator_mutation_external_run",
                        "arguments": {"workspace": str(workspace), "config": str(gated_config),
                                      "mutants": selection, "detach": True, "notify": str(webhook)}}},
        ]
        rpc = subprocess.run([binary, "mcp"], input="".join(json.dumps(r) + "\n" for r in requests),
                             capture_output=True, text=True, check=True, timeout=10)
        response = json.loads(rpc.stdout.splitlines()[-1])["result"]
        assert not response["isError"], response
        detached = json.loads(response["content"][0]["text"])
        assert not detached["complete"] and detached["monitor_pid"] > 0
        pending = call(["mutation", "report-external", "--workspace", str(workspace),
                        "--run", detached["run"]])
        assert not pending["complete"], pending
        gate.touch()
        completed_event, event_id = events.get(timeout=20)
        assert completed_event["complete"] and completed_event["success"], completed_event
        assert event_id == completed_event["id"]
        assert completed_event["report_uri"].startswith("file://")
        final = call(["mutation", "wait-external", "--workspace", str(workspace),
                      "--run", detached["run"], "--wait-timeout-sec", "20"])
        assert final["success"] and final["notification"]["status"] == "delivered", final
        checks.append("detached_mcp_survives_disconnect_and_delivers_webhook")
        checks.append("pending_report_is_normal_status")

        fail.set()
        failed_delivery = call(base + ["--notify", str(webhook)])
        failed_event, _ = events.get(timeout=5)
        assert failed_delivery["success"] and failed_delivery["notification"]["status"] == "failed"
        raw_path = Path(failed_delivery["run"]) / "engine-result.json"
        raw_before = raw_path.read_bytes()
        fail.clear()
        retried = call(["mutation", "notify-external", "--workspace", str(workspace),
                        "--run", failed_delivery["run"], "--notify", str(webhook)])
        retry_event, retry_id = events.get(timeout=5)
        assert retried["status"] == "delivered" and retried["attempt"] == 2, retried
        assert retry_event["id"] == failed_event["id"] == retry_id
        assert raw_path.read_bytes() == raw_before
        checks.append("delivery_failure_does_not_change_tests")
        checks.append("explicit_delivery_retry_preserves_event_and_does_not_rerun_checks")
    finally:
        gate.touch(exist_ok=True)
        if detached is not None:
            subprocess.run([binary, "mutation", "wait-external", "--workspace", str(workspace),
                            "--run", detached["run"], "--wait-timeout-sec", "20"],
                           capture_output=True, timeout=23)
        server.shutdown()
        server.server_close()
        thread.join()
    (workspace / "checks-run.json").write_text(json.dumps(checks, indent=2) + "\n")
    print(json.dumps({"success": True, "checks": checks}))


if __name__ == "__main__":
    main()
