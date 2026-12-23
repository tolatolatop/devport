#!/usr/bin/env python3
"""Local, isolated control-plane benchmark. Never uses an existing database."""

import argparse
import http.client
import json
import os
import secrets
import signal
import socket
import statistics
import subprocess
import tempfile
import time
from pathlib import Path


def docker(*args, env=None):
    return subprocess.check_output(["docker", *args], env=env, text=True).strip()


def rss(pid):
    lines = Path(f"/proc/{pid}/status").read_text().splitlines()
    value = next(line for line in lines if line.startswith("VmRSS:"))
    return round(float(value.split()[1]) / 1024, 2)


def request(conn, path, body=None, headers=None):
    conn.request(
        "POST" if body else "GET",
        path,
        body=json.dumps(body) if body else None,
        headers={
            **(headers or {}),
            "Content-Type": "application/json",
            "X-DevPlatform": "1",
        },
    )
    response = conn.getresponse()
    data = response.read()
    if response.status >= 300:
        raise RuntimeError(f"{path}: HTTP {response.status}")
    return data


def unused_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def measure(binary, work, samples, password, database="", coder=False):
    port = unused_port()
    addr = f"127.0.0.1:{port}"
    env = {"PATH": os.environ["PATH"], "HOME": str(work), "LANG": "C.UTF-8"}
    if coder:
        env.update(CODER_PG_CONNECTION_URL=database, CHECKPOINT_DISABLE="1")
        cmd = [
            binary,
            "server",
            "--http-address",
            addr,
            "--access-url",
            "http://" + addr,
            "--cache-dir",
            str(work / "cache"),
            "--telemetry=false",
            "--update-check=false",
            "--oauth2-github-default-provider-enable=false",
            "--external-auth-github-default-provider-enable=false",
            "--disable-template-builder=true",
            "--derp-server-stun-addresses",
            "disable",
            "--block-direct-connections=true",
            "--provisioner-daemons",
            "3",
        ]
    else:
        env.update(DP_ADMIN_PASSWORD=password, DP_DATABASE_URL=database)
        cmd = [binary, "serve", "-listen", addr, "-data", str(work / "data")]
    with open(work / "output.log", "w") as output:
        started = time.monotonic()
        p = subprocess.Popen(
            cmd, cwd=work, env=env, stdout=output, stderr=output, start_new_session=True
        )
        try:
            # A short connect timeout avoids counting a full TCP retry during startup.
            while time.monotonic() - started < 60:
                if p.poll() is not None:
                    raise RuntimeError(f"server exited with {p.returncode}")
                probe = http.client.HTTPConnection("127.0.0.1", port, timeout=0.04)
                try:
                    request(probe, "/healthz")
                    break
                except (OSError, RuntimeError, http.client.HTTPException):
                    time.sleep(0.015)
                finally:
                    probe.close()
            else:
                raise TimeoutError("server startup")
            startup = time.monotonic() - started
            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
            if coder:
                request(
                    conn,
                    "/api/v2/users/first",
                    {
                        "email": "bench@example.com",
                        "username": "bench",
                        "password": password,
                        "trial": False,
                    },
                )
                session = json.loads(
                    request(
                        conn,
                        "/api/v2/users/login",
                        {"email": "bench@example.com", "password": password},
                    )
                )
                headers = {"Coder-Session-Token": session["session_token"]}
                path = "/api/v2/workspaces"
            else:
                session = json.loads(
                    request(
                        conn,
                        "/api/login",
                        {"login": "admin", "password": password, "cli": True},
                    )
                )
                headers = {"Authorization": "Bearer " + session["token"]}
                path = "/api/workspaces"
            for _ in range(12):
                result = json.loads(request(conn, path, headers=headers))
                if result["workspaces"] if coder else result:
                    raise RuntimeError("expected empty workspace list")
            time.sleep(1)
            idle = rss(p.pid)
            latency = []
            for _ in range(samples):
                start = time.perf_counter_ns()
                request(conn, path, headers=headers)
                latency.append((time.perf_counter_ns() - start) / 1e6)
            conn.close()
            time.sleep(1)
            return {
                "size_mib": round(binary.stat().st_size / 2**20, 2),
                "startup_s": round(startup, 3),
                "rss_idle_mib": idle,
                "rss_after_mib": rss(p.pid),
                "count": len(latency),
                "median_ms": round(statistics.median(latency), 4),
                "p95_ms": round(sorted(latency)[int(0.95 * len(latency))], 4),
            }
        finally:
            if p.poll() is None:
                p.terminate()
                try:
                    p.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    os.killpg(p.pid, signal.SIGKILL)
                    p.wait()


def compare(args):
    password = secrets.token_urlsafe(24) + "!2Aa"
    container = None
    try:
        cases = []
        if args.coder or args.postgres:
            container = docker(
                "run",
                "--rm",
                "-d",
                "--pull=never",
                "-e",
                "POSTGRES_PASSWORD",
                "-p",
                "127.0.0.1::5432",
                "postgres:17-alpine",
                env=dict(os.environ, POSTGRES_PASSWORD=password),
            )
            addr = docker("port", container, "5432/tcp").splitlines()[0]
            for _ in range(60):
                try:
                    docker(
                        "exec",
                        container,
                        "pg_isready",
                        "-h",
                        "127.0.0.1",
                        "-U",
                        "postgres",
                    )
                    break
                except subprocess.CalledProcessError:
                    time.sleep(0.25)
            else:
                raise TimeoutError("disposable PostgreSQL startup")
            pgurl = "postgres://postgres:" + password + "@" + addr + "/"
            for name, binary in [("coder", args.coder), ("devportpg", args.binary)]:
                if not binary:
                    continue
                docker("exec", container, "createdb", "-U", "postgres", name)
                cases.append((name, binary, pgurl + name + "?sslmode=disable"))
        cases.append(("devport", args.binary, ""))
        for name, binary, dsn in cases:
            with tempfile.TemporaryDirectory(prefix="workspace-bench-") as temp:
                result = measure(
                    binary.resolve(),
                    Path(temp),
                    args.samples,
                    password,
                    dsn,
                    name == "coder",
                )
                print(json.dumps({"case": name, **result}), flush=True)
    finally:
        if container:
            docker("stop", "--time", "5", container)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("bin/devport"))
    parser.add_argument(
        "--coder", type=Path, help="optional local Coder v2.39.7 binary"
    )
    parser.add_argument(
        "--postgres", action="store_true", help="also test with disposable PostgreSQL"
    )
    parser.add_argument("--samples", type=int, default=120)
    parser.add_argument("--rounds", type=int, default=1)
    args = parser.parse_args()
    if args.samples < 1 or args.rounds < 1:
        parser.error("samples and rounds must be positive")
    for _ in range(args.rounds):
        compare(args)
