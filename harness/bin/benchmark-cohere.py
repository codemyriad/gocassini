#!/usr/bin/env python3
"""Measure the recorder test binary in an isolated Linux ExApp image."""

import argparse
import hashlib
import json
from pathlib import Path
import platform
import re
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
REVISION = "fcdf11ce393741db1bf7a84c9d3b6d74c6684866"
FIXTURES = {
    "fleurs-en.wav": "7835bd6ffb54ce38a2a9bcde3905ba424faed94d50a474f21a9cbe9209b869df",
    "jfk.wav": "59dfb9a4acb36fe2a2affc14bacbee2920ff435cb13cc314a08c13f66ba7860e",
}


def output(*args):
    return subprocess.check_output(args, cwd=ROOT, text=True).strip()


def observe_gpu(container):
    # The test binary is PID 1. Match its host PID, ignoring other GPU users.
    pid = output("docker", "inspect", "-f", "{{.State.Pid}}", container)
    while pid != "0":
        apps = output("nvidia-smi", "--query-compute-apps=pid,gpu_uuid",
                      "--format=csv,noheader")
        for line in apps.splitlines():
            owner, _, uuid = line.partition(",")
            if owner == pid and uuid.strip():
                return output("nvidia-smi", "-i", uuid.strip(),
                              "--query-gpu=name,driver_version", "--format=csv,noheader")
        time.sleep(0.1)
        pid = output("docker", "inspect", "-f", "{{.State.Pid}}", container)
    return None


def measure(args, work):
    for name, digest in FIXTURES.items():
        path = work / name
        output("curl", "-fsSL", "--retry", "3", "-o", path,
               f"https://raw.githubusercontent.com/handy-computer/transcribe.cpp/{REVISION}/samples/{name}")
        if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            raise SystemExit(f"Unexpected fixture digest for {name}")

    output("go", "-C", "cassini-go-recorder", "test", "-c", "-o", work / "probe",
           "./internal/transcribe")
    cuda = args.backend == "cuda"
    gpu = ["--gpus", "all"] if cuda else []
    container = output("docker", "create", *gpu, "--network=none", "--read-only",
                       "-v", f"{work}:/bench:ro", "-v", f"{args.model.resolve(strict=True)}:/model.gguf:ro",
                       "-e", f"CASSINI_BENCH_DEVICE={args.backend}", "--entrypoint", "/bench/probe",
                       args.image, "-test.run=^TestCohereSharedFixtures$", "-test.timeout=5m")
    try:
        image = output("docker", "inspect", "-f", "{{.Image}}", container)
        output("docker", "start", container)
        hardware = {"kernel": platform.release(), "arch": platform.machine(),
                    "cpu": next(line.split(":", 1)[1].strip() for line in
                                Path("/proc/cpuinfo").read_text().splitlines()
                                if line.startswith(("model name", "Hardware")))}
        if cuda:
            hardware["gpu_and_driver"] = observe_gpu(container)
        status = output("docker", "wait", container)
        logs = subprocess.check_output(["docker", "logs", container], stderr=subprocess.STDOUT, text=True)
        if status != "0":
            raise SystemExit(f"Probe exited {status}: " + "\n".join(
                line for line in logs.splitlines() if "go:" in line or "error while loading" in line))
        backend = "cuda backend: CUDA[0-9]+" if cuda else "cpu backend"
        proof = re.search("cohere_v2: using " + backend, logs)
        if cuda and not hardware["gpu_and_driver"]:
            raise SystemExit("No NVIDIA compute process matched the test container")
        if not proof:
            raise SystemExit("Native backend selection unverified")
        report = json.loads(next(line.removeprefix("MEASUREMENT ") for line in
                                 logs.splitlines() if line.startswith("MEASUREMENT ")))
        report.update(hardware=hardware, image_id=image, device_log=proof.group(),
                      recorder_commit=output("git", "rev-parse", "HEAD"))
        return report
    finally:
        output("docker", "rm", "-f", container)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("backend", choices=("cpu", "cuda"))
    parser.add_argument("image")
    parser.add_argument("model", type=Path)
    with tempfile.TemporaryDirectory(dir=ROOT) as temp:
        print(json.dumps(measure(parser.parse_args(), Path(temp)), indent=2))
