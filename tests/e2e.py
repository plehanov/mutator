#!/usr/bin/env python3
"""Изолированная проверка: только собственный systemd-сервис и его cgroups."""
import argparse
import json
import os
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
    host.update(memory_mib=192, system_reserve_mib=64, initial_parallel=2,
                affinity_mode="process",
                max_parallel=2, poll_ms=100, log_limit_mib=1,
                max_core_busy_percent=100, max_cpu_busy_percent=100,
                exit_when_idle=False, tune_window_sec=5)
    host_path.write_text(json.dumps(host))
    work = ws / "work"
    work.mkdir()

    def job(name, extra=(), **kwargs):
        j = dict(version=1, id=name, profile="fixture-v1",
                 command=[fixture, *extra], dir=str(work), cores=1,
                 memory_mib=64, pids=64, timeout_sec=10,
                 workspace_mode="shared", labels={"theme": ["e2e"]})
        j.update(kwargs)
        return j

    jobs = [job(f"ok-{i}") for i in range(6)]
    jobs += [
        job("failure", ["-exit", "7"]),
        job("timeout", ["-duration", "10s"], timeout_sec=1),
        job("oom", ["-alloc-mib", "96"], memory_mib=16, profile="oom-fixture"),
        job("descendant", ["-spawn"], profile="descendant-fixture"),
        job("log-quota", ["-log-bytes", str(2 * 1024 * 1024)]),
        job("lock-a", ["-duration", "400ms"], locks=["e2e-only"]),
        job("lock-b", ["-duration", "400ms"], locks=["e2e-only"]),
    ]
    catalog = dict(version=1, tests=jobs, groups={"e2e": {"match": {"theme": ["e2e"]}}})
    (ws / "configs/catalog.json").write_text(json.dumps(catalog))
    subprocess.run([binary, "validate", "--workspace", str(ws), "--group", "e2e", "--batch", "e2e"],
                   check=True, stdout=subprocess.DEVNULL)
    unit = f"mutator-e2e-{os.getpid()}"
    command = ["/usr/bin/systemd-run", "--user", "--wait", "--pipe", "--collect",
               "--unit", unit, "--property=Delegate=yes", "--property=CPUQuota=50%",
               "--property=MemoryMax=512M", "--property=MemorySwapMax=0",
               "--property=Nice=15", "--", binary, "run", "--workspace", str(ws),
               "--group", "e2e", "--batch", "e2e", "--delegate-self", "--quiet"]
    transcript = ws / "service.log"
    with transcript.open("w") as log:
        process = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT)
        try:
            deadline = time.monotonic() + 40
            state = None
            submitted = False
            snapshots = []
            while time.monotonic() < deadline:
                path = ws / "out/run.json"
                if path.exists():
                    state = json.loads(path.read_text())
                    if state.get("phase") == "running" and not submitted:
                        dynamic = job("dynamic")
                        dynamic["batch"] = "client-two"
                        job_path = ws / "dynamic.json"
                        job_path.write_text(json.dumps(dynamic))
                        subprocess.run([binary, "submit", "--workspace", str(ws), "--job", str(job_path)],
                                       check=True, stdout=subprocess.DEVNULL)
                        submitted = True
                    snapshots.append(dict(sequence=state["sequence"], phase=state["phase"],
                                          running=sum(e["status"] == "running" for e in state["entries"].values())))
                    if len(state["entries"]) == 14 and all(e["status"] not in ("queued", "running")
                                                            for e in state["entries"].values()):
                        break
                if process.poll() is not None:
                    raise RuntimeError(f"runner exited early:\n{transcript.read_text()}")
                time.sleep(0.1)
            else:
                raise TimeoutError(f"run did not complete:\n{transcript.read_text()}\n{state}")
            entries = state["entries"]
            expected = {"failure": "failed", "timeout": "timed_out", "oom": "oom", "descendant": "failed"}
            for name, status in expected.items():
                assert entries[f"e2e.{name}"]["status"] == status, entries[f"e2e.{name}"]
            successes = [e for e in entries.values() if e["status"] == "succeeded"]
            assert len(successes) == 10, entries
            for e in successes:
                assert e["counts"]["affinity_verified"] == 1, e
                assert e["counts"]["memory_limit_verified"] == 1, e
            assert entries["e2e.log-quota"]["log_truncated"]
            log_path = ws / "out/artifacts/e2e.log-quota/attempt-1/output.log"
            assert log_path.stat().st_size == 1024 * 1024
            a, b = entries["e2e.lock-a"], entries["e2e.lock-b"]
            assert a["finished"] <= b["started"] or b["finished"] <= a["started"], (a, b)
            assert max(s["running"] for s in snapshots) == 2, snapshots
            status = subprocess.check_output([binary, "status", "--workspace", str(ws), "--batch", "e2e", "--json"])
            assert len(json.loads(status)["tasks"]) == 13
            heuristic = json.loads(subprocess.check_output([binary, "heuristics", "--workspace", str(ws)]))
            assert heuristic["version"] == 1 and heuristic["profiles"], heuristic
            assert len(heuristic["hardware_key"]) == 64
            subprocess.run([binary, "report", "--workspace", str(ws)], check=True, stdout=subprocess.DEVNULL)
            (ws / "checks.json").write_text(json.dumps(dict(
                verified=["real-cgroup-affinity", "hard-memory-limit", "isolated-oom",
                          "timeout", "descendant-cleanup", "named-lock", "bounded-logs",
                          "dynamic-submit", "batch-status", "heuristics", "parallel-groups"],
                tasks=len(entries), successes=len(successes), snapshots=snapshots), indent=2))
            print(f"E2E PASS: 14 tasks, 10 successes, 4 expected failures; evidence: {ws}")
        finally:
            subprocess.run(["systemctl", "--user", "stop", unit + ".service"], check=False,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.terminate()
                process.wait(timeout=5)


if __name__ == "__main__":
    main()
