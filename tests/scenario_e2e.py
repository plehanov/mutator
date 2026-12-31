#!/usr/bin/env python3
"""Проверка синхронного CLI/Python, повторного ожидания и MCP-сценария."""
import argparse
import json
from pathlib import Path
import subprocess
import time


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", default="bin/mutator")
    parser.add_argument("--fixture", default="bin/fixture")
    parser.add_argument("--workspace", required=True)
    args = parser.parse_args()
    binary = str(Path(args.binary).resolve())
    fixture = str(Path(args.fixture).resolve())
    ws = Path(args.workspace).resolve()
    subprocess.run([binary, "init", "--workspace", str(ws)], check=True)
    host_path = ws / "configs/host.json"
    host = json.loads(host_path.read_text())
    host.update(affinity_mode="process", memory_mib=192, system_reserve_mib=64,
                initial_parallel=2, max_parallel=2, poll_ms=100,
                max_core_busy_percent=100, max_cpu_busy_percent=100)
    host_path.write_text(json.dumps(host))

    def job(name, duration="100ms", code=0):
        return dict(version=1, id=name, profile="scenario-fixture-v1",
                    command=[fixture, "-duration", duration, "-exit", str(code)],
                    dir=str(ws), workspace_mode="shared", cores=1,
                    memory_mib=64, pids=64, timeout_sec=10)

    jobs = [job("one"), job("two"), job("three"), job("bad", code=7), job("slow", "3s")]
    (ws / "configs/catalog.json").write_text(json.dumps(dict(version=1, tests=jobs)))

    def run(batch, tests, timeout=30, detach=False):
        path = ws / f"{batch}.json"
        path.write_text(json.dumps(dict(version=1, batch=batch,
                                       selection={"tests": tests}, wait_timeout_sec=timeout)))
        command = [binary, "scenario", "--workspace", str(ws), "--scenario", str(path), "--json"]
        if detach:
            command.append("--detach")
        result = subprocess.run(command, capture_output=True, text=True, timeout=50)
        assert result.stdout.strip(), result.stderr
        summary = json.loads(result.stdout)
        return result, summary, path

    ok, summary, good_path = run("sync", ["one", "two", "three"])
    assert ok.returncode == 0 and summary["finished"] and summary["success"], (summary, ok.stderr)
    state_before = json.loads((ws / "out/run.json").read_text())
    repeat = subprocess.run([binary, "scenario", "--workspace", str(ws), "--scenario", str(good_path), "--json"],
                            capture_output=True, text=True, timeout=10)
    assert repeat.returncode == 0, repeat.stderr
    state_after = json.loads((ws / "out/run.json").read_text())
    assert all(state_after["entries"][k]["attempt"] == e["attempt"] for k, e in state_before["entries"].items())
    failure, summary, _ = run("fail", ["bad"])
    assert failure.returncode == 1 and not summary["success"] and summary["finished"], (summary, failure.stderr)
    timed, summary, timeout_path = run("wait-limit", ["slow"], timeout=1)
    assert timed.returncode == 4 and not summary["finished"], (summary, timed.stderr)
    subprocess.run([binary, "watch", "--workspace", str(ws), "--batch", "wait-limit", "--json"],
                   check=True, stdout=subprocess.DEVNULL, timeout=15)
    resumed = subprocess.run([binary, "scenario", "--workspace", str(ws), "--scenario", str(timeout_path), "--json"],
                             capture_output=True, text=True, timeout=10)
    assert resumed.returncode == 0 and json.loads(resumed.stdout)["success"], resumed.stderr
    detached, info, _ = run("detached", ["one"], detach=True)
    assert detached.returncode == 0 and info["state"] == "starting", (info, detached.stderr)
    deadline = time.monotonic() + 20
    while not Path(info["summary"]).exists() and time.monotonic() < deadline:
        time.sleep(0.1)
    assert json.loads(Path(info["summary"]).read_text())["success"]
    mcp_path = ws / "mcp.json"
    mcp_path.write_text(json.dumps(dict(version=1, batch="mcp", selection={"tests": ["one", "two"]},
                                      wait_timeout_sec=30)))
    messages = [
        {"jsonrpc": "2.0", "id": 1, "method": "initialize",
         "params": {"protocolVersion": "2025-03-26"}},
        {"jsonrpc": "2.0", "id": 2, "method": "tools/call",
         "params": {"name": "mutator_scenario", "arguments": {
             "workspace": str(ws), "scenario": str(mcp_path)}}},
    ]
    mcp = subprocess.run([binary, "mcp"], input="\n".join(map(json.dumps, messages)) + "\n",
                         capture_output=True, text=True, timeout=50)
    replies = [json.loads(line) for line in mcp.stdout.splitlines()]
    assert mcp.returncode == 0 and len(replies) == 2, (mcp.stderr, mcp.stdout)
    result = replies[-1]["result"]
    assert not result["isError"], result
    assert json.loads(result["content"][0]["text"])["success"]
    checks = ["sync-summary", "idempotent-wait", "failure-exit-1", "wait-timeout-exit-4",
              "resume-after-wait-timeout", "detached-finalizer", "stdio-mcp-scenario"]
    (ws / "scenario-checks.json").write_text(json.dumps({"verified": checks}, indent=2))
    print(f"SCENARIO PASS: {len(checks)} checks; evidence: {ws}")


if __name__ == "__main__":
    main()
