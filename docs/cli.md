# The zirmeto CLI from a checkout

This page is for people working in the repo. If you want to run Zirmeto on a
Nextcloud, install the app instead — see
[Installing Zirmeto as a Nextcloud ExApp](./exapp-install.md). If you want to
read published recordings from outside Nextcloud, see
[Agent access to meeting recordings](./agent-meeting-access.md); that path needs
no checkout.

From a source checkout, use the wrapper:

```bash
./bin/zirmeto-nc
```

It builds the current `zirmeto` CLI from the Go module and runs it from your
current working directory. Output paths are resolved from that directory.

## First commands

See what the CLI exposes:

```bash
./bin/zirmeto-nc --help
```

Validate the environment before expensive work starts:

```bash
./bin/zirmeto-nc doctor
```

If `doctor` reports an unwritable Zirmeto cache or model directory, fix that
path or point Zirmeto at a writable cache root before building:

```bash
export CASSINI_CACHE_ROOT="$PWD/.cache/zirmeto"
./bin/zirmeto-nc doctor
```

## The main flow

Set your Talk room URL:

```bash
export CALL_URL="https://cloud.example.com/call/<ROOM_TOKEN>"
```

Record a meeting and finish with one portable file:

```bash
./bin/zirmeto-nc record --call "$CALL_URL" --out "./My Meetings/2026-03-11 Weekly Sync.opus"
```

Recording defaults to audio only. To retain camera video in the source capture,
explicitly add `--retain-video`:

```bash
./bin/zirmeto-nc record --call "$CALL_URL" --retain-video --out ./runs/weekly-sync.run
```

`--retain-video=false` explicitly selects the default. The portable `.opus` output
contains audio only in either mode. CLI capture flags apply to that invocation;
installed recordings use the administrator's saved **Capture video** policy.
Rebuilding an existing source keeps its media and does not start another capture.

If Zirmeto fails after capture or during processing, fix the issue and rerun the
same command with the same `--out` path. Zirmeto keeps resumable state in a
hidden `.zirmeto-work/` directory next to the target file and reuses the
finished recording or finished meeting artifact where it can.

Inspect the resulting file:

```bash
./bin/zirmeto-nc inspect "./My Meetings/2026-03-11 Weekly Sync.opus"
```

If you already have a recording, build the portable file from that:

```bash
./bin/zirmeto-nc build /path/to/meeting.mkv --out "./My Meetings/Imported Meeting.opus"
```

## Trying it without a real call

The portable-file path needs a real meeting. For local smoke tests and
diagnostics, simulate mode writes a debug `.run` bundle:

```bash
./bin/zirmeto-nc record --simulate --out ./runs/demo.run
./bin/zirmeto-nc inspect ./runs/demo.run
```

Browse an already-generated sample site from this checkout:

```bash
./bin/zirmeto-nc serve ./zirmeto-viewer/exports/static-meetings
```

If you have processed `.opus` recordings, build a browser view of them in one
step:

```bash
cd zirmeto-viewer
npm install
npm run build
node ./scripts/export-static-meetings.mjs \
  --source-dir /path/to/your/processed-opus \
  --output-dir /tmp/zirmeto-opus-view
cd ..
./bin/zirmeto-nc serve /tmp/zirmeto-opus-view
```

## The explicit pipeline

To keep the internal working artifacts visible, run the stages yourself:

```bash
./bin/zirmeto-nc record --call "$CALL_URL" --out ./runs/weekly-sync.run
./bin/zirmeto-nc build ./runs/weekly-sync.run --out ./meetings/weekly-sync.meeting
./bin/zirmeto-nc publish ./meetings --out ./site
./bin/zirmeto-nc serve ./site
```

`inspect` reads any primary Zirmeto artifact:

```bash
./bin/zirmeto-nc inspect "./My Meetings/2026-03-11 Weekly Sync.opus"
./bin/zirmeto-nc inspect ./runs/weekly-sync.run
./bin/zirmeto-nc inspect ./meetings/weekly-sync.meeting
./bin/zirmeto-nc inspect ./site
```

See [Artifacts and filesystem](./reference/artifacts-and-filesystem.md) for what
each artifact holds.

When several people shared one participant's device, separate their voices in
a built bundle. `diarize` measures one participant's own track (it needs the
Nemotron diarization model, see
[Separating voices on a shared device](./speaker-separation.md)); `apply`
rewrites the bundle from its original transcript and runs no model:

```bash
./bin/zirmeto-nc speakers show ./meetings/weekly-sync.meeting
./bin/zirmeto-nc speakers diarize ./runs/weekly-sync.run --speaker spk_... --out ./turns/spk_....json
./bin/zirmeto-nc speakers apply ./meetings/weekly-sync.meeting --edits ./edits.json --turns-dir ./turns
./bin/zirmeto-nc pack ./meetings/weekly-sync.meeting --out "./Weekly Sync.opus"
```

## The harness

The local Talk lab and the showcase/demo flows live under `zirmeto-nc dev`:

```bash
./bin/zirmeto-nc dev stack up
./bin/zirmeto-nc dev room create --name "Local room"
cp .envrc.example .envrc
direnv allow
./bin/zirmeto-nc dev smoke
./bin/zirmeto-nc dev fixture prepare-showcase
./bin/zirmeto-nc dev player showcase --call-url "$CALL_URL"
```

The harness implementation is under [`harness/`](../harness/README.md).

## Viewer demo data

See [Development in the viewer README](../zirmeto-viewer/README.md#development) for the meetings the
viewer dev server reads and how to fill it.

## The commands

```text
zirmeto-nc annotate   Read and write the tags and marks a packed .opus file carries
zirmeto-nc build      Build a browser-ready meeting artifact from a recording
zirmeto-nc dev        Access the local harness namespace
zirmeto-nc doctor     Validate the local environment before expensive work starts
zirmeto-nc insight    Ask one question of several meetings and keep the answer
zirmeto-nc inspect    Inspect a run, meeting, site, or lower-level Zirmeto artifact
zirmeto-nc meetings   Read the meeting recordings your Nextcloud account may access
zirmeto-nc operator   Launch the separate zirmeto-operator binary
zirmeto-nc pack       Pack a built .meeting bundle into a portable .opus file
zirmeto-nc publish    Publish one or more meeting bundles as a static site
zirmeto-nc record     Record a meeting into one portable artifact
zirmeto-nc retag      Rewrite a packed .opus file's room, job and recording-start fields without re-encoding it
zirmeto-nc serve      Serve a static Zirmeto site locally
zirmeto-nc speakers   Separate the voices of people who shared one device
```

`zirmeto-nc meetings` reads published recordings out of Nextcloud as a given
Nextcloud user — see
[Agent access to meeting recordings](./agent-meeting-access.md).
