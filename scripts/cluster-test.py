#!/usr/bin/env python3
"""Exercise real processes and restart recovery with a shared test Docker daemon."""

import http.client
import json
import os
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


def until(label, test, seconds=45):
    start = time.monotonic()
    while time.monotonic() - start < seconds:
        try:
            if test():
                print(f"PASS {label} ({time.monotonic() - start:.2f}s)")
                return
        except (ConnectionError, http.client.HTTPException, TimeoutError):
            pass
        time.sleep(0.15)
    raise TimeoutError(label)


def main(work, log):
    count = 32
    workloads = os.environ.get("DP_TEST_WORKSPACES") == "1"
    binary = Path("bin/devport").resolve()
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    address = f"127.0.0.1:{port}"
    env = {"PATH": os.environ["PATH"], "HOME": str(work), "DP_LISTEN": address}
    password = secrets.token_hex(18)
    token = ""
    children = []

    def request(path, body=None, method=None):
        conn = http.client.HTTPConnection(address, timeout=25)
        try:
            headers = {"Content-Type": "application/json", "X-DevPlatform": "1"}
            if token:
                headers["Authorization"] = "Bearer " + token
            conn.request(
                method or ("GET" if body is None else "POST"),
                path,
                body=None if body is None else json.dumps(body),
                headers=headers,
            )
            response = conn.getresponse()
            result = response.read()
            if response.status >= 300:
                raise RuntimeError(f"{path}: HTTP {response.status}")
            return json.loads(result)
        finally:
            conn.close()

    def launch(args, **extra):
        proc = subprocess.Popen(
            args, cwd=work, env={**env, **extra}, stdout=log, stderr=log
        )
        children.append(proc)
        return proc

    def master():
        p = launch(
            [binary, "serve", "-mode", "master", "-workers", "8"],
            DP_ADMIN_PASSWORD=password,
            DP_DOCKER_HOST="invalid",
        )
        until("master HTTP ready", lambda: request("/healthz")["status"] == "ok")
        return p

    def online():
        nodes = request("/api/slaves")
        return len(nodes) == count and all(
            n["online"] and n["resources"]["docker"] and n["resources"]["cpu"]
            for n in nodes
        )

    def start_workspaces():
        policy = request("/api/organization")["org"]["policy"]
        policy.update(user_budget=count, max_workspaces=count, budget=count)
        request("/api/policy", policy, "PUT")

        def launch_workspace(i):
            w = request("/api/workspaces", {"name": f"lab-{i}", "template": "alpine"})
            return w["slave"]

        with ThreadPoolExecutor(8) as pool:
            assigned = set(pool.map(launch_workspace, range(count)))
        assert assigned == {f"node-{i}" for i in range(count)}

        def running():
            items = request("/api/workspaces")
            for w in items:
                if w["status"] == "error":
                    raise RuntimeError(f"{w['slave']}: {w.get('error')}")
            return len(items) == count and all(w["status"] == "running" for w in items)

        until(f"{count} Alpine workspaces on distinct slaves", running, 120)

    def probe_workspaces(write):
        def probe(w):
            # A container-local hostname and a file in its named volume
            # verify that calls still reach the same workspace after restart.
            cmd = "cat /workspace/probe"
            if write:
                cmd = "hostname > /workspace/probe && " + cmd
            result = request(f"/api/workspaces/{w['id']}/exec", {"command": cmd})
            assert result["code"] == 0 and result["stdout"].strip() == w["name"]
            return w["slave"]

        with ThreadPoolExecutor(8) as pool:
            assert len(set(pool.map(probe, request("/api/workspaces")))) == count
        print(f"PASS {count} remote execs and volume checks")

    def cleanup_workspaces():
        def remove():
            items = request("/api/workspaces")
            for w in items:
                assert w["owner"] == "admin" and w["name"].startswith("lab-")
                if w["status"] in {"running", "error", "stopped"}:
                    request(f"/api/workspaces/{w['id']}/delete", {"confirm": w["name"]})
            return not items

        until("removed test workspaces and volumes", remove, 120)

    try:
        host = master()
        token = request(
            "/api/login", {"login": "admin", "password": password, "cli": True}
        )["token"]
        for n in range(count):
            path = work / f"node-{n}.json"
            path.touch(mode=0o600)
            path.write_text(json.dumps(request("/api/slaves", {"name": f"node-{n}"})))
            launch(
                [binary.parent / "devport-slave", "-config", path]
                if n
                else [binary, "serve", "-mode", "slave", "-slave-config", path],
                DP_DATABASE_URL="invalid",
                DP_DATA=str(work / "forbidden"),
            )
        until(f"{count} slave processes with Docker", online)
        assert not (work / "forbidden").exists()
        first = {n["name"]: n["last_seen"] for n in request("/api/slaves")}
        until(
            "all heartbeats advanced",
            lambda: all(
                n["last_seen"] > first[n["name"]] for n in request("/api/slaves")
            ),
        )
        try:
            if workloads:
                start_workspaces()
                probe_workspaces(True)
            host.terminate()
            assert host.wait(15) == 0
            master()
            until("all slaves recovered after master restart", online)
            assert all(p.poll() is None for p in children if p != host)
            if workloads:
                probe_workspaces(False)
        finally:
            if workloads:
                cleanup_workspaces()
        for name in first:
            request("/api/slaves/" + name, {"confirm": name}, "DELETE")
        assert request("/api/slaves") == []
        print("PASS removed every registration")
    finally:
        for proc in reversed(children):
            if proc.poll() is None:
                proc.terminate()
        for proc in children:
            try:
                proc.wait(10)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()


if __name__ == "__main__":
    directory = Path(tempfile.mkdtemp(prefix="devport-cluster-"))
    try:
        with (directory / "cluster.log").open("w") as output:
            main(directory, output)
    except BaseException:
        print("Check test cleanup and logs in", directory)
        raise
    else:
        shutil.rmtree(directory)
