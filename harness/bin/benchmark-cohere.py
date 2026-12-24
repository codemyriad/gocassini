#!/usr/bin/env python3
"""Measure the recorder test binary in an isolated Linux ExApp image."""

import argparse
import hashlib
import json
import os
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


def compute_device(apps, pid):
    for line in apps.splitlines():
        owner, _, uuid = line.partition(",")
        if pid != "0" and owner.strip() == pid and uuid.strip().startswith("GPU-"):
            return uuid.strip()
    return None


def backend_proof(logs, backend, gpu):
    if backend == "cuda" and not gpu:
        raise SystemExit("No NVIDIA compute process matched the test container")
    selections = re.findall(r"^cohere_v2: using (.+)$", logs, re.MULTILINE)
    pattern = r"cuda backend: CUDA[0-9]+" if backend == "cuda" else r"cpu backend( \(strict\))?"
    if not selections or not all(re.fullmatch(pattern, line) for line in selections):
        raise SystemExit("Native backend selection unverified")
    return "cohere_v2: using " + selections[0]


def observe_gpu(container):
    # The test binary is PID 1. Match its host PID, ignoring other GPU users.
    pid = output("docker", "inspect", "-f", "{{.State.Pid}}", container)
    while pid != "0":
        apps = output("nvidia-smi", "--query-compute-apps=pid,gpu_uuid",
                      "--format=csv,noheader")
        uuid = compute_device(apps, pid)
        if uuid:
            return output("nvidia-smi", "-i", uuid,
                          "--query-gpu=name,driver_version,compute_cap", "--format=csv,noheader")
        time.sleep(0.1)
        pid = output("docker", "inspect", "-f", "{{.State.Pid}}", container)
    return None


def checked_commit():
    if output("git", "status", "--porcelain", "--", "zirmeto-go-recorder", "harness/bin/benchmark-cohere.py"):
        raise SystemExit("Commit changes to the recorder and probe before benchmarking")
    return output("git", "rev-parse", "HEAD")


def thread_environment(threads, operator_budget):
    # Clear any baked values. The operator sets a host ceiling and uses one
    # stream at a time. Replay a supplied ceiling without guessing the reserve.
    return {
        "CASSINI_STT_NUM_THREADS": str(threads or operator_budget or ""),
        "CASSINI_STT_THREADS_MANAGED": "1" if operator_budget else "",
        "CASSINI_STT_STREAM_CONCURRENCY": "1",
    }


def measure(args, work):
    if args.operator_budget and args.backend != "cpu":
        raise SystemExit("The operator CPU budget only applies to CPU images")
    endpoint = output("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
    if not endpoint.startswith("unix://") or not os.getenv("DOCKER_HOST", "unix://").startswith("unix://"):
        raise SystemExit("Use a local Docker socket on the machine being measured")
    commit = checked_commit()
    work.chmod(0o755)

    for name, digest in FIXTURES.items():
        path = work / name
        if args.fixtures:
            path.write_bytes((args.fixtures / name).read_bytes())
        else:
            output("curl", "-fsSL", "--retry", "3", "-o", path,
                   f"https://raw.githubusercontent.com/handy-computer/transcribe.cpp/{REVISION}/samples/{name}")
        if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
            raise SystemExit(f"Unexpected fixture digest for {name}")

    output("go", "-C", "zirmeto-go-recorder", "test", "-c", "-o", work / "probe",
           "./internal/transcribe")
    if commit != checked_commit():
        raise SystemExit("Recorder checkout changed during build")
    flags = []
    for key, value in thread_environment(args.threads, args.operator_budget).items():
        flags.extend(["-e", f"{key}={value}"])
    if args.backend == "cpu":
        if args.nvidia_driver_dir:
            raise SystemExit("Driver mapping is only valid for CUDA")
        return [run(args, work, flags, commit)]
    if args.nvidia_driver_dir:
        # Some nested Linux hosts expose compute devices directly. Restrict
        # this mode to GPU 0 and a read-only host driver directory.
        drivers = args.nvidia_driver_dir.resolve(strict=True)
        if not (drivers / "libcuda.so.1").is_file():
            raise SystemExit("Missing libcuda.so.1")
        flags += ["--device=/dev/nvidia0", "--device=/dev/nvidiactl", "--device=/dev/nvidia-uvm",
                  "-v", f"{drivers}:/run/nvidia:ro", "-e", "LD_LIBRARY_PATH=/run/nvidia:/opt/zirmeto/lib"]
    else:
        flags += ["--gpus", "all"]
    cache = output("docker", "volume", "create")
    try:
        flags += ["-v", f"{cache}:/compute-cache", "-e", "CUDA_CACHE_PATH=/compute-cache"]
        first = run(args, work, flags, commit)
        second = run(args, work, flags, commit, image=first["image_id"])
        return [first, second]
    finally:
        output("docker", "volume", "rm", cache)


def run(args, work, flags, commit, image=None):
    cuda = args.backend == "cuda"
    observed = work / "gpu-observed"
    observed.unlink(missing_ok=True)
    container = output("docker", "create", *flags, "--network=none", "--read-only", "--no-healthcheck",
                       "-v", f"{work}:/bench:ro", "-v", f"{args.model.resolve(strict=True)}:/model.gguf:ro",
                       "-e", f"CASSINI_BENCH_DEVICE={args.backend}", "--entrypoint", "/bench/probe",
                       image or args.image, "-test.run=^TestCohereSharedFixtures$", "-test.timeout=5m")
    try:
        image = output("docker", "inspect", "-f", "{{.Image}}", container)
        output("docker", "start", container)
        hardware = {"kernel": platform.release(), "arch": platform.machine(),
                    "cpu": next(line.split(":", 1)[1].strip() for line in
                                Path("/proc/cpuinfo").read_text().splitlines()
                                if line.startswith(("model name", "Hardware")))}
        if cuda:
            hardware["gpu_and_driver"] = observe_gpu(container)
            if hardware["gpu_and_driver"]:
                observed.touch()
        status = output("docker", "wait", container)
        logs = subprocess.check_output(["docker", "logs", container], stderr=subprocess.STDOUT, text=True)
        if status != "0":
            raise SystemExit(f"Probe exited {status}: " + "\n".join(
                line for line in logs.splitlines()
                if any(key in line for key in (".go:", "error while loading", "not found (required by"))))
        proof = backend_proof(logs, args.backend, hardware.get("gpu_and_driver"))
        report = json.loads(next(line.removeprefix("MEASUREMENT ") for line in
                                 logs.splitlines() if line.startswith("MEASUREMENT ")))
        if report["backend"] != args.backend:
            raise SystemExit("Unexpected reported backend")
        if cuda:
            report["gpu_access"] = "device-mappings" if args.nvidia_driver_dir else "docker-gpus"
        policy = "override" if args.threads else "standalone"
        if args.operator_budget:
            if not report["managed_threads"] or report["thread_budget"] != args.operator_budget:
                raise SystemExit("Recorder did not receive the operator budget")
            policy = "operator-budget"
        if args.threads and report["threads"] != args.threads:
            raise SystemExit("Recorder did not apply the requested override")
        report.update(hardware=hardware, image_id=image, device_log=proof,
                      recorder_commit=commit, thread_policy=policy)
        return report
    finally:
        output("docker", "rm", "-f", container)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("backend", choices=("cpu", "cuda"))
    parser.add_argument("image")
    parser.add_argument("model", type=Path)
    group = parser.add_mutually_exclusive_group()
    group.add_argument("--threads", type=int, choices=range(1, 17), help="force a standalone recorder count")
    group.add_argument("--operator-budget", type=int, choices=range(1, 17),
                       help="replay the CPU budget after the Nextcloud operator reserve")
    parser.add_argument("--fixtures", type=Path, help="directory containing both pinned public WAVs")
    parser.add_argument("--nvidia-driver-dir", type=Path, help="use explicit GPU 0 devices and driver libraries")
    with tempfile.TemporaryDirectory() as temp:
        print(json.dumps(measure(parser.parse_args(), Path(temp)), indent=2))
