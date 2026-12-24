# Zirmeto

> This page describes the Go recorder module in this directory. For what Zirmeto
> is as a product — the Nextcloud Talk app, what it does and how to install it —
> read the [root README](../README.md).

`zirmeto` is a CLI-first meeting recorder for Nextcloud Talk.
It is intentionally narrow: one job, one output contract, and strong behavior for automation.

If you are using Zirmeto as a product from this repo checkout, start at the
root and use [`./bin/zirmeto-nc`](../README.md):

```bash
./bin/zirmeto-nc record --call "$CALL_URL" --out "./My Meetings/Weekly Sync.opus"
./bin/zirmeto-nc inspect "./My Meetings/Weekly Sync.opus"
```

This README is for recorder-module internals, compatibility tooling, and the
lower-level Go commands that still exist behind the product CLI.

## Current scope (v1)
- Capture audio RTP streams from Nextcloud Talk meetings, with explicit video opt-in
- Persist a per-session artifact directory with `session.json`, `streams/*.rtplog`, and `events.ndjson`
- Compose a multi-track MKV (`.mkv`) as the recorder's internal primary deliverable
- Feed the higher-level Zirmeto product flow that now ends in a portable `.opus` meeting file
- Keep legacy `.csr` archive handling only for simulate mode and compatibility tooling
- Keep intermediate files deterministic and optionally cleanable
- Keep everything script-friendly and machine-friendly

## What this repo contains
- `cmd/zirmeto-nc`: the `zirmeto` product CLI
- `cmd/zirmeto-nc-recorder`: lower-level recorder command behind the `zirmeto-nc record` product surface
- `cmd/zirmeto-nc-inspect`: diagnostic inspection utility
- `cmd/zirmeto-nc-remux`: diagnostic or recovery remux from session artifacts (`session.json` + `streams/*.rtplog`)
- `internal/`: codec-agnostic recorder, signaling, and Nextcloud Talk adapters
- `../harness/`: local reproducible Nextcloud Talk lab implementation and E2E internals

## Internal Quickstart

```bash
cd zirmeto-go-recorder
go run ./cmd/zirmeto-nc-recorder --mode simulate --output /tmp/zirmeto.csr
../bin/zirmeto-nc inspect /tmp/zirmeto.csr
```

## Live Talk capture

```bash
cd zirmeto-go-recorder
go run ./cmd/zirmeto-nc-recorder \
  --mode talk \
  --call-url https://cloud.example.com/call/<ROOM_TOKEN> \
  --name ZirmetoObserver \
  --output /tmp/meeting.mkv
```

Talk capture defaults to audio only in both `zirmeto-nc record` and `zirmeto-nc-recorder`.
Add `--retain-video` (or `--retain-video=true`) to retain camera video in the
source capture. `--retain-video=false` selects audio only. Installed recordings
use the administrator's persisted **Capture video** choice, presented unchecked
alongside retention during setup. Each admitted recording freezes that choice.
Published portable `.opus` files contain audio only in either mode.

When audio is offered, a silent participant can have a connected transport without sending audio;
audio-only capture waits without repeatedly rebuilding that connection. An
entire call with no usable audio fails clearly and produces no empty recording.
Valid silent Opus packets remain usable audio.

In talk mode, `--output` can point directly at the final `.mkv`. Keep `--final-output` only if you need a separate compatibility path.

By default, talk mode auto-terminates when all remote participants leave (`--stop-when-room-empty=true`, `--room-empty-grace=30s`). Add `--duration <seconds>` only if you need a hard time limit.

Use `--help` on the flag-driven commands:

```bash
go run ./cmd/zirmeto-nc-recorder --help
go run ./cmd/zirmeto-nc-remux --help
```

`zirmeto-nc-inspect` is positional rather than flag-driven:

```bash
go run ./cmd/zirmeto-nc-inspect /tmp/meeting.mkv
```

## Integration test helper

```bash
cd ..
./harness/bin/ci-e2e.sh
```

This runs:
- local Nextcloud Talk stack
- room creation
- player clients
- recorder in live mode
- output validation

You can also run:

```bash
cd zirmeto-go-recorder
./e2e_with_publisher.sh
```

If `CALL_URL` is unset, it reuses `harness/runtime/last_call_url` or creates a fresh room in the local test stack.

Clean up:

```bash
../harness/bin/down.sh --volumes
```

## Output contract

- Final output: `.mkv` (single deliverable for playback/transcoding/transcription)
- Session artifact: `sessions/<id>/session.json`, `streams/*.rtplog`, `events.ndjson`
  with stream segmentation on SSRC/PT churn (same logical track can produce
  multiple stream segments)
- Final output compose path prefers session-artifact remux (`streams/*.rtplog`) and falls back to legacy intermediates if needed
  with timeline-aware offset planning from SR-corrected estimates.
- Final MKV embeds Zirmeto meeting metadata directly:
  - container tags such as `SESSION_ID` and `CASSINI_FORMAT`,
  - per-stream tags such as `LTID`, `STREAM_ID`, participant identity,
    `offset_seconds`, and `timeline_adjust_ns`,
  - attached portable JSON report (`zirmeto-report.v1.json`) for richer inspection.
- Report: optional `<final>.json` legacy sidecar with session and compose status
  when `--write-report` is enabled.
- Legacy archive file: `.csr` remains supported by simulate mode and inspect tooling,
  but it is no longer the normal Talk recording artifact.
- Intermediate per-session files: `<output>-segments-*` unless cleanup is enabled
- `zirmeto-nc-inspect` prints legacy archive summaries; session artifacts are written next to `.mkv` and available at `<final>/../sessions/<id>/`.
  For session artifacts it also prints per-stream validation issues, `segment_churn` (`ssrc_changes`, `pt_changes`, `max_gap_ms`), and stream close reasons.
  It also reports timeline delta diagnostics (`mean_abs`, `max_abs`, `last`) derived from RTP/RTCP.
- `zirmeto-nc-remux` can rebuild a multitrack MKV directly from session artifacts without using capture-time intermediate files.

The project is designed so the primary interface remains the CLI and file artifacts.

## Artifact Remux

Rebuild a multi-track MKV directly from a session artifact directory:

```bash
go run ./cmd/zirmeto-nc-remux \
  --session /tmp/sessions/<session_id>/session.json \
  --output /tmp/session-artifact-remux.mkv
```

Current supported codecs for artifact remux are Opus audio and VP8/VP9/H264/AV1 video.
