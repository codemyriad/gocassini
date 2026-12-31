"""Offline regressions for CI assertions and retention; no Docker/network calls."""
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import subprocess
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parents[1]


def version(identifier, digest, tags, created="2020-01-01T00:00:00Z"):
    return dict(id=identifier, name="sha256:" + digest, created_at=created,
                metadata=dict(container=dict(tags=tags)))


class InfrastructureTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="zirmeto-ci-tests-")
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.env = dict(os.environ, RUNNER_TEMP=str(self.directory), OWNER="test-owner",
                        GH_TOKEN="test-token", DRY_RUN="true", KEEP="1",
                        LOG_DIR=str(self.directory), GITHUB_ACTIONS="true")
        self.env["PATH"] = str(self.directory) + os.pathsep + os.environ["PATH"]

    def executable(self, name, body):
        path = self.directory / name
        path.write_text("#!/usr/bin/env python3\n" + textwrap.dedent(body))
        path.chmod(0o755)

    def run_script(self, script, *args, **env):
        return subprocess.run([str(ROOT / script), *args], cwd=ROOT,
                              env=dict(self.env, **env), text=True, capture_output=True)

    def quality(self, words, **kwargs):
        path = self.directory / "transcript.json"
        path.write_text(json.dumps({"segments": [{"words": [{"text": w} for w in words]}]}))
        return subprocess.run(["python3", str(ROOT / "harness/bin/verify-smoke-transcript.py"),
                               str(path), *[item for key, value in kwargs.items()
                                            for item in ("--" + key, value)]],
                              text=True, capture_output=True)

    def test_quality_accepts_normalised_words_and_rejects_wrong_or_empty_transcript(self):
        self.assertEqual(self.quality(["Héllo,", "WORLD!"], expected="hello world").returncode, 0)
        for words in ([], ["totally unrelated gibberish"]):
            result = self.quality(words, expected="hello world")
            self.assertNotEqual(result.returncode, 0, result.stdout)
        for threshold in ("nan", "0", "-1", "1.1"):
            self.assertNotEqual(self.quality(["hello"], expected="hello", minimum=threshold).returncode, 0)

    def test_talk_ports_reserve_janus_and_the_persistent_model_mirror(self):
        result = subprocess.run(["bash", "-euc", """
            unset MODEL_MIRROR_PORT NEXTCLOUD_HOST_PORT
            source harness/bin/lib/ci-ports.sh
            for ((pid = 0; pid < 900; pid++)); do
                harness_talk_nextcloud_port "$pid"
            done
            harness_talk_nextcloud_port 2294480
            MODEL_MIRROR_PORT=28189 harness_talk_nextcloud_port 88
            MODEL_MIRROR_PORT=28187 harness_talk_nextcloud_port 87
            MODEL_MIRROR_PORT=28999 harness_talk_nextcloud_port 899
            NEXTCLOUD_HOST_PORT=37580 harness_talk_nextcloud_port 88
        """], cwd=ROOT, env=self.env, text=True, capture_output=True, check=True)
        ports = list(map(int, result.stdout.splitlines()))
        self.assertEqual(len(ports), 905)
        for pid, port in enumerate(ports[:900]):
            self.assertIn(port, range(28100, 29000))
            self.assertNotIn(port, (28188, 28480))
            if 28100 + pid not in (28188, 28480):
                self.assertEqual(port, 28100 + pid)
        for port, mirror in zip(ports[900:904], (28480, 28189, 28187, 28999)):
            self.assertIn(port, range(28100, 29000))
            self.assertNotIn(port, (28188, mirror))
        self.assertEqual(ports[-1], 37580)

    def test_talk_signaling_avoids_the_port_published_by_the_mirror(self):
        self.executable("docker", '''
            import sys
            if sys.argv[1:3] == ["network", "inspect"]:
                print("172.17.0.1")
        ''')
        self.executable("curl", "pass")
        for override in ("", "28189"):
            with self.subTest(override=override):
                mirror = self.run_script("harness/bin/ci-model-mirror.sh", MODEL_MIRROR_PORT=override)
                self.assertEqual(mirror.returncode, 0, mirror.stderr)
                cache_port = mirror.stdout.strip().rsplit(":", 1)[-1]
                self.assertEqual(cache_port, override or "28480")
                # Force a collision where the Talk harness renders the signaling allowlist.
                result = subprocess.run(["bash", "-euc", '''
                    SCRIPT_DIR=$PWD/harness/bin
                    HARNESS_DIR=$PWD/harness
                    IMAGE_REF=test APP_ID=test APP_VERSION=1 APP_SECRET=test TALK_RECORDING_SECRET=test
                    source "$SCRIPT_DIR/lib/talk-roundtrip.sh" >&2
                    echo "$NEXTCLOUD_HOST_PORT"
                '''], cwd=ROOT, env=dict(self.env, MODEL_MIRROR_PORT=override, NEXTCLOUD_HOST_PORT=cache_port),
                    text=True, capture_output=True, check=True)
                chosen = result.stdout.strip()
                self.assertNotIn(chosen, (cache_port, "28188"))
                lines = (self.directory / "signaling.conf").read_text().splitlines()
                ports = {line.rsplit(":", 1)[-1] for line in lines if line.startswith("url = http://")}
                self.assertEqual(ports, {chosen})

    def test_phase_timing_preserves_command_failure(self):
        script = self.directory / "phases.sh"
        script.write_text('''#!/usr/bin/env bash
set -euo pipefail
source "$1/harness/bin/lib/ci-phases.sh"
trap 'rc=$?; ci_phase_end "$rc"; exit "$rc"' EXIT
ci_phase_begin product
bash -c 'exit 7'
exit 0
''')
        result = subprocess.run(["bash", str(script), str(ROOT)], env=self.env,
                                text=True, capture_output=True)
        self.assertEqual(result.returncode, 7, result.stderr)

    def registry_fixture(self):
        self.executable("gh", '''
            import os, pathlib, sys
            root = pathlib.Path(os.environ["RUNNER_TEMP"])
            if "DELETE" in sys.argv:
                with (root / "deleted").open("a") as out:
                    out.write(sys.argv[-1].rsplit("/", 1)[-1] + "\\n")
            elif os.environ.get("LIST_FAILED"):
                sys.exit(1)
            else:
                print((root / "versions.json").read_text())
        ''')
        self.executable("docker", '''
            import json, os, sys
            if sys.argv[1] == "login":
                sys.stdin.read()
                sys.exit(0)
            ref = sys.argv[-1]
            if os.environ.get("MISSING_REF") and ref.endswith(os.environ["MISSING_REF"]):
                sys.exit(1)
            if "INVALID_MANIFEST" in os.environ:
                print(os.environ["INVALID_MANIFEST"])
            elif ref.endswith(":1.0.0"):
                print(json.dumps({"schemaVersion": 2, "manifests": [{"digest": "sha256:release-child"}]}))
            elif ref.endswith(":second"):
                print(json.dumps({"schemaVersion": 2, "manifests": [{"digest": "sha256:newest-child"},
                                               {"digest": "sha256:attestation"}]}))
            elif ref.endswith(":buildcache"):
                print(json.dumps({"schemaVersion": 2, "manifests": [{"digest": "sha256:cache-child"}]}))
            elif ref.endswith(":sha-new"):
                print(json.dumps({"schemaVersion": 2, "manifests": [{"digest": "sha256:rolling-child"}]}))
            else:
                print(json.dumps({"schemaVersion": 2, "config": {}, "layers": []}))
        ''')
        recent = datetime.now(timezone.utc).isoformat()
        versions = [version(1, "release", ["1.0.0"]), version(2, "release-child", []),
                    version(3, "rolling", ["sha-new"], "2021-01-01T00:00:00Z"),
                    version(4, "rolling-child", []), version(5, "expired", ["sha-old"]),
                    version(6, "orphan", []), version(7, "upload", [], recent)]
        # gh --paginate returns adjacent JSON arrays; retention must see all pages.
        (self.directory / "versions.json").write_text(json.dumps(versions[:4]) + "\n" + json.dumps(versions[4:]))

    def test_retention_dry_run_then_delete_preserves_named_and_child_manifests(self):
        self.registry_fixture()
        script = "scripts/prune-container-images.sh"
        result = self.run_script(script, "images")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("DRY RUN: would delete zirmeto-nc version 5", result.stdout)
        self.assertIn("DRY RUN: would delete zirmeto-nc version 6", result.stdout)
        self.assertFalse((self.directory / "deleted").exists())
        result = self.run_script(script, "images", DRY_RUN="false")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.directory / "deleted").read_text().splitlines(), ["5", "6"])
        result = self.run_script(script, "verify")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotEqual(self.run_script(script, "verify", MISSING_REF="@sha256:release-child").returncode, 0)

    def test_registry_inspection_failure_prevents_deletion(self):
        self.registry_fixture()
        result = self.run_script("scripts/prune-container-images.sh", "images", DRY_RUN="false", MISSING_REF=":1.0.0")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.directory / "deleted").exists())

    def test_base_retention_counts_tagged_bases_across_pages_and_protects_their_children(self):
        self.registry_fixture()
        script = "scripts/prune-container-images.sh"
        # An index, its children and a newer compiler cache must leave
        # room for the previous tagged base and its child across pages.
        listing = self.directory / "versions.json"
        extra = [
            version(8, "newest", ["second"], "2022-01-01T00:00:00Z"),
            version(9, "cache", ["buildcache"], "2023-01-01T00:00:00Z"),
            version(10, "newest-child", [], "2022-01-01T00:00:00Z"),
            version(11, "attestation", [], "2022-01-01T00:00:00Z"),
            version(12, "cache-child", [], "2023-01-01T00:00:00Z"),
        ]
        listing.write_text(listing.read_text() + "\n" + json.dumps(extra))
        release_tags = self.directory / "keep-tags.txt"
        release_tags.write_text("latest\n")
        result = self.run_script(script, "cuda-base", KEEP="2")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("DRY RUN: would delete zirmeto-nc-cuda-base version 5", result.stdout)
        self.assertFalse((self.directory / "deleted").exists())
        result = self.run_script(script, "cuda-base", KEEP="2", DRY_RUN="false")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(sorted((self.directory / "deleted").read_text().splitlines()), ["1", "2", "5", "6"])
        self.assertEqual(release_tags.read_text(), "latest\n")

    def test_base_inspection_failure_prevents_all_deletion(self):
        self.registry_fixture()
        result = self.run_script("scripts/prune-container-images.sh", "cuda-base", DRY_RUN="false",
                                 MISSING_REF=":sha-new")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.directory / "deleted").exists())

    def test_incomplete_registry_responses_never_authorize_deletion(self):
        self.registry_fixture()
        script = "scripts/prune-container-images.sh"
        for raw in ("", "{}", '{"schemaVersion":2,"manifests":[{}]}', '{"schemaVersion":2,"manifests":null}'):
            with self.subTest(raw=raw):
                result = self.run_script(script, "cuda-base", DRY_RUN="false", INVALID_MANIFEST=raw)
                self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.directory / "deleted").exists())
        (self.directory / "keep-tags.txt").write_text("1.0.0\n")
        self.assertNotEqual(self.run_script(script, "verify", INVALID_MANIFEST="").returncode, 0)

    def test_no_retained_tags_prevents_deletion(self):
        self.registry_fixture()
        listing = self.directory / "versions.json"
        for mode, tags in (("cuda-base", []), ("images", ["sha-new"])):
            listing.write_text(json.dumps([version(1, "image", tags), version(2, "child", [])]))
            result = self.run_script("scripts/prune-container-images.sh", mode, DRY_RUN="false")
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((self.directory / "deleted").exists())

    def test_invalid_retention_settings_prevent_all_deletion(self):
        self.registry_fixture()
        for override in ({"KEEP": "0"}, {"KEEP": "-1"}, {"UNTAGGED_GRACE_SECONDS": "-1"}):
            result = self.run_script("scripts/prune-container-images.sh", "cuda-base", DRY_RUN="false", **override)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Invalid retention count", result.stderr)
        self.assertFalse((self.directory / "deleted").exists())

    def test_retention_rejects_bad_dates_and_listing_failures_before_deletion(self):
        self.registry_fixture()
        listing = self.directory / "versions.json"
        bad = version(8, "recent", [], "unknown")
        listing.write_text(listing.read_text() + "\n" + json.dumps([bad]))
        for mode in ("images", "cuda-base"):
            for failure in ("", "1"):
                result = self.run_script("scripts/prune-container-images.sh", mode, DRY_RUN="false",
                                         LIST_FAILED=failure)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Failed to list" if failure else "jq:", result.stderr)
        self.assertFalse((self.directory / "deleted").exists())

    def test_default_tagged_version_limits_and_permanent_aliases(self):
        self.registry_fixture()
        self.env.pop("KEEP")
        for mode, permanent, count in (("images", "1.0.0", 10), ("cuda-base", "buildcache", 5)):
            with self.subTest(mode=mode):
                rows = [version(1, "permanent", [permanent, "sha-alias"])]
                rows.extend(version(i, f"build-{i}", [f"sha-{i}"], f"2025-01-{i:02}T00:00:00Z")
                            for i in range(2, count + 3))
                (self.directory / "versions.json").write_text(json.dumps(rows))
                result = self.run_script("scripts/prune-container-images.sh", mode, DRY_RUN="false")
                self.assertEqual(result.returncode, 0, result.stderr)
                deleted = self.directory / "deleted"
                self.assertEqual(deleted.read_text().splitlines(), ["2"])
                deleted.unlink()
        self.assertEqual((self.directory / "keep-tags.txt").read_text().splitlines(), ["1.0.0"])

    def test_cuda_cleanup_only_when_needed(self):
        self.executable("df", '''
            import os, pathlib
            cleaned = (pathlib.Path(os.environ["RUNNER_TEMP"]) / "reclaimed").exists()
            free = os.environ["FREE_AFTER" if cleaned else "FREE_BEFORE"]
            print("Filesystem 1024-blocks Used Available Capacity Mounted on")
            print("/dev/test 150000000 10000000 " + free + " 10% /")
        ''')
        self.executable("sudo", '''
            import os, pathlib, sys
            root = pathlib.Path(os.environ["RUNNER_TEMP"])
            with (root / "sudo-calls").open("a") as out:
                out.write(" ".join(sys.argv[1:]) + "\\n")
            (root / "reclaimed").touch()
        ''')
        script = "scripts/ci-cuda-build-space.sh"
        result = self.run_script(script, FREE_BEFORE="86000000", FREE_AFTER="110000000")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.directory / "sudo-calls").exists())
        result = self.run_script(script, FREE_BEFORE="14000000", FREE_AFTER="20000000")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("rm -rf", (self.directory / "sudo-calls").read_text())

    def test_ci_can_be_dispatched_on_any_commit(self):
        # A manual run must test the requested commit in every job, not the
        # dispatched branch's head: one checkout without the ref would
        # silently mix two commits into a single green run.
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        self.assertIn("\n  workflow_dispatch:\n    inputs:\n      ref:\n", workflow)
        lines = workflow.splitlines()
        checkouts = [i for i, line in enumerate(lines)
                     if line.strip().startswith("uses: actions/checkout@")]
        self.assertGreater(len(checkouts), 0)
        for i in checkouts:
            indent = len(lines[i]) - len(lines[i].lstrip())
            block = []
            for line in lines[i + 1:]:
                if line.strip() and len(line) - len(line.lstrip()) <= indent - 2:
                    break
                block.append(line.strip())
            self.assertIn("ref: ${{ inputs.ref }}", block, f"checkout at ci.yml:{i + 1}")
        self.assertIn("${{ inputs.ref }}", workflow.split("concurrency:")[1].split("jobs:")[0])

    def test_configure_transcription_selects_advertised_model_and_surfaces_http_errors(self):
        self.executable("curl", '''
            import json, os, pathlib, sys
            args = sys.argv[1:]
            url = args[-1]
            method = args[args.index("-X") + 1] if "-X" in args else ("POST" if "-d" in args else "GET")
            body = json.loads(args[args.index("-d") + 1]) if "-d" in args else None
            models = json.loads(os.environ["CATALOGUE_MODELS"])
            if url.endswith("/settings") and method == "GET":
                print(json.dumps({"transcription_enabled": False}))
            elif "/settings/models?device=" in url:
                print(json.dumps({"models": models}))
            elif url.endswith("/settings/models/install"):
                if os.environ.get("FAIL_INSTALL") == "1":
                    print(json.dumps({"error": "model rejected by operator"}))
                    sys.stderr.write("curl: (22) The requested URL returned error: 400\\n")
                    sys.exit(22)
                (pathlib.Path(os.environ["RUNNER_TEMP"]) / "installed-model").write_text(body["model"])
                print(json.dumps({"id": "job-1", "revision": "rev-1", "state": "queued", "progress": {}}))
            elif url.endswith("/settings/models/jobs/job-1"):
                print(json.dumps({"id": "job-1", "revision": "rev-1", "state": "ready", "progress": {}, "error": None}))
            elif url.endswith("/settings") and method == "PUT":
                print(json.dumps(body))
            else:
                sys.exit(2)
        ''')
        script = "harness/bin/configure-test-transcription.sh"
        def run_case(device, model_ids, **extra):
            models = json.dumps([{"id": m, "kind": "speech", "installed": False} for m in model_ids]
                                + [{"id": "nemotron-3-diarization-int8", "kind": "diarization", "installed": False}])
            log_dir = self.directory / f"setup-{device}-{'-'.join(model_ids)}-{extra.get('FAIL_INSTALL', '0')}"
            env = dict(self.env, OPERATOR_URL="http://example.invalid/operator",
                       DEVICE=device, LOG_DIR=str(log_dir), CATALOGUE_MODELS=models, **extra)
            return subprocess.run(["bash", str(ROOT / script)], cwd=ROOT,
                                  env=env, text=True, capture_output=True)

        # Current catalogue prefers Parakeet Ultra v2 even if older ids also appear.
        res = run_case("cpu", ["parakeet-tdt-0.6b-v3-int8", "parakeet-ultra-0.6b-int8",
                               "parakeet-ultra-0.6b-int8-v2"])
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual((self.directory / "installed-model").read_text(), "parakeet-ultra-0.6b-int8-v2")

        # A canary image from before v2 falls back to the Ultra model it advertises.
        res = run_case("cpu", ["parakeet-tdt-0.6b-v3-int8", "parakeet-ultra-0.6b-int8"])
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual((self.directory / "installed-model").read_text(), "parakeet-ultra-0.6b-int8")

        # Frozen pre-Ultra canary image falls back to the v3 model it advertises.
        for device, legacy in (("cpu", "parakeet-tdt-0.6b-v3-int8"), ("cuda", "parakeet-tdt-0.6b-v3")):
            res = run_case(device, ["parakeet-tdt-ctc-110m-en-int8", legacy])
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertEqual((self.directory / "installed-model").read_text(), legacy)

        # Unmatched catalogue fails closed before POST /install and names advertised speech models.
        res = run_case("cpu", ["parakeet-tdt-ctc-110m-en-int8"])
        self.assertNotEqual(res.returncode, 0)
        self.assertIn("parakeet-tdt-ctc-110m-en-int8", res.stderr)

        # Multi-step `replaces` chains preserve catalogue order (not alphabetical order).
        custom_catalogue = self.directory / "catalogue.json"
        custom_catalogue.write_text(json.dumps({
            "models": [{
                "id": "parakeet-ultra-0.6b-int8-v2",
                "kind": "speech",
                "replaces": ["parakeet-ultra-0.6b-int8-prev", "parakeet-tdt-0.6b-v3-int8"],
            }]
        }))
        res = run_case("cpu", ["parakeet-tdt-0.6b-v3-int8", "parakeet-ultra-0.6b-int8-prev"],
                       CASSINI_TEST_CATALOGUE_PATH=str(custom_catalogue))
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual((self.directory / "installed-model").read_text(), "parakeet-ultra-0.6b-int8-prev")

        # Redirected curl --fail-with-body error payloads still reach stderr in CI logs.
        res = run_case("cpu", ["parakeet-ultra-0.6b-int8-v2"], FAIL_INSTALL="1")
        self.assertEqual(res.returncode, 22)
        self.assertIn("model rejected by operator", res.stderr)


if __name__ == "__main__":
    unittest.main()
