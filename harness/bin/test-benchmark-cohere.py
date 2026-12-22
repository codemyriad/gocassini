#!/usr/bin/env python3
"""Offline checks for recorder benchmark hardware attribution."""

from pathlib import Path
import runpy
import unittest

probe = runpy.run_path(str(Path(__file__).with_name("benchmark-cohere.py")))
compute_device = probe["compute_device"]
backend_proof = probe["backend_proof"]

CPU = "cohere_v2: using cpu backend (strict)"
CUDA = "cohere_v2: using cuda backend: CUDA0"


class RecorderProofTest(unittest.TestCase):
    def test_operator_budget_is_distinct_from_standalone_override(self):
        env = probe["thread_environment"]
        self.assertEqual(env(None, 6), {
            "CASSINI_STT_NUM_THREADS": "6",
            "CASSINI_STT_THREADS_MANAGED": "1",
            "CASSINI_STT_STREAM_CONCURRENCY": "1",
        })
        self.assertEqual(env(6, None)["CASSINI_STT_NUM_THREADS"], "6")
        self.assertEqual(env(6, None)["CASSINI_STT_THREADS_MANAGED"], "")
        self.assertEqual(env(None, None)["CASSINI_STT_NUM_THREADS"], "")

    def test_requires_exact_compute_pid(self):
        apps = "1112, GPU-unrelated\n 112, GPU-recorder\n"
        self.assertEqual(compute_device(apps, "112"), "GPU-recorder")
        self.assertIsNone(compute_device(apps, "12"))
        self.assertIsNone(compute_device("112, [N/A]", "112"))
        self.assertIsNone(compute_device("0, GPU-idle", "0"))

    def test_recognizes_native_backends(self):
        self.assertEqual(backend_proof("begin\n" + CPU + "\nend", "cpu", None), CPU)
        self.assertEqual(backend_proof(CUDA, "cuda", "RTX"), CUDA)

    def test_rejects_missing_or_conflicting_proof(self):
        for log, backend, device in (
            (CPU, "cuda", "RTX"),
            (CUDA, "cuda", None),
            ("", "cuda", "RTX"),
            (CUDA + "\n" + CPU, "cuda", "RTX"),
            (CUDA, "cpu", None),
            ("debug: " + CUDA, "cuda", "RTX"),
        ):
            with self.subTest(log=log, backend=backend, device=device):
                with self.assertRaises(SystemExit):
                    backend_proof(log, backend, device)


if __name__ == "__main__":
    unittest.main()
