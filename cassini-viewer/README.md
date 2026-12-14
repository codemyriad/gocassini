# Cassini Viewer

`cassini-viewer` is the browser-facing side of the meeting artifact flow.

First pass goals:

- load one final audio artifact,
- load one `transcript.words.v1.json` transcript,
- render a readable transcript in the browser,
- seek audio by clicking segments or words,
- highlight the currently active segment,
- support simple transcript search.

This package is intentionally static-build friendly. `vite build` produces an `index.html` entry point that can be shipped with companion files such as:

```text
meeting-library/
  index.html
  catalog.json
  assets/...
  meetings/
    <meeting-id>/
      meeting.webm
      transcript.words.v1.json
      transcript.readable.v1.json
      captions.vtt
      chapters.vtt
      manifest.json
```

All production builds also generate external JavaScript source maps containing
the original source. Publish the `.map` files beside their matching scripts:
standalone maps live in `dist/assets/`, and embedded/public builds emit
`viewer.js.map` in their output directory. Keep each map paired with the exact
bundle that produced it.

## Updating the public viewer

Edit the shared component or `src/public.ts`, then run these commands from
the repository root with Node 22 and GNU tar installed.

```sh
npm ci
npx playwright install chromium
npm test -w cassini-viewer
npm run pack:embed -w cassini-viewer -- --version local --out "$PWD/build/embed"
```

The archive is self-contained. Extract it into an empty directory and run
`sha256sum -c SHA256SUMS` there. Serve the directory as static files.
[The embed contract](ATTRIBUTES.md) explains how to load a recording.
The runtime locates styles and translations beside its script, so you can
use your own host. No deployment credentials are needed to build or test it.

The release workflow runs
`npm run pack:embed -w cassini-viewer -- --version <version> --out <absolute-dir>`
to include the public script, map, CSS, translations and checksums. It attaches the archive and its SHA-256 file to the GitHub release. Hosts choose when to adopt it.

## Standalone meeting library

At runtime the app loads `catalog.json`, then fetches the selected meeting artifact from the
directory listed in that catalog entry. If exactly one meeting is listed, the app opens it
automatically. If several meetings are listed, the root `index.html` acts as the landing page and
the per-meeting view is `index.html?meeting=<meeting-id>`.

This publish-safe branch intentionally does not commit real meeting artifacts under `public/demo/`.
To preview the runtime-catalog UI, serve the built viewer next to a generated `catalog.json` and
artifact directories, or run the static export flow below.

## Contract with Cassini meeting artifacts

The viewer does not infer transcript structure from loose text.
It expects the canonical `transcript.words.v1` JSON contract produced by the
Cassini build pipeline and treats that as the source of truth for transcript
rendering and click-to-seek behavior.

The schema snapshot used for this bootstrap lives at [schema/transcript-words-v1.schema.json](schema/transcript-words-v1.schema.json).

## Development

```bash
cd cassini-viewer
npm install
npm run dev
```

The dev server serves `/catalog.json` and `/meetings/*` from
`cassini-viewer/exports/viewer-demo` (gitignored). Fill it one of two ways.

The public sample meeting:

```bash
cd cassini-viewer
mkdir -p exports/sample
curl -L -o exports/sample/cassini-final-moments.opus \
  https://format.gocassini.com/demo/cassini-final-moments.opus
node ./scripts/export-static-meetings.mjs \
  --source-dir exports/sample --output-dir exports/viewer-demo
```

Or the meetings your account can read on a Nextcloud, from the repository root
(set `CASSINI_NC_*` first; the download is confidential):

```bash
./bin/cassini dev meetings pull --out cassini-viewer/exports/viewer-demo
```

To start over, delete `cassini-viewer/exports/viewer-demo`.

Audio does not play on the Vite dev server; that is a known local-dev limitation.

## Validation

From the repository root, install the workspace and Chromium once:

```bash
npm ci
npx playwright install chromium
npm exec -w cassini-viewer -- playwright install chromium
```

The normal test command runs both Node unit tests and headless Chromium tests.
CI runs the same command and installs Chromium with its Linux system dependencies.

```bash
npm test -w cassini-viewer
npm run build -w cassini-viewer
```

To run only one test project, or inspect the browser while a test runs:

```bash
npm test -w cassini-viewer -- --project=unit
npm test -w cassini-viewer -- --project=browser
npm test -w cassini-viewer -- --project=browser --browser.headless=false
```

Browser tests use `*.browser.test.ts` beside the components they exercise. They
mount the real Svelte UI with synthetic data and require no Nextcloud instance,
recordings, or credentials. Node tests retain their existing `*.test.ts` names.

```text
npm test -w cassini-viewer
  +-- unit:    Node logic and server-rendered component tests
  +-- browser: Chromium interaction tests with controlled provider responses
```

Annotation browser tests cover pending whole-meeting edits across dialog navigation,
dependent region moves/removals, and text selection through region creation and
reopening in both the document and an embedded shadow root. Fresh app mounts verify
that saved provider data restores the region without an optimistic cache. These
tests verify frontend behavior; actual backend persistence is covered separately.

## Mechanical Timing Audit

When click-to-seek timing changes, do not rely only on JSON inspection or the UI highlight.
Double-check the final behavior mechanically by auditing the clicked token against the audio clip at its assigned timestamp.

Quick entry point:

```bash
fish -lc 'cd cassini-viewer && npm run audit:portable-token -- \
  --audio ./exports/viewer-demo/meetings/daily-meeting-2026-03-18--12:30.opus \
  --snippet "two or two or three days of work a month" \
  --word three'
```

Use this against the exact `.opus` file the UI serves before considering a timing fix done.

## Metadata Contract

Portable meetings are expected to carry enough metadata for the viewer to answer the basic user questions without showing raw JSON:

- when the meeting was recorded
- how long it is
- who is speaking
- when the file was processed
- which speech-to-text pipeline produced the transcript

For current Cassini files, the important fields are:

- `meeting.recordedAtLocal`: local wall-clock recording time shown as `Recorded`
- `meeting.processedAtUtc`: processing/export time shown as `Processed`
- `meeting.createdAtUtc`: portable file creation time
- `speakers`: rendered as readable speaker chips, not raw JSON
- `provenance.*`: rendered in the `Processing` section

The recorder captures its local wall-clock start once in `session.json` as
`recorded_at_local` (`YYYY-MM-DDTHH:MM:SS`, without a timezone). Remuxing preserves
it in the MKV container and embedded session report. The build reads that metadata
into `source.recordedAtLocal` in `manifest.json`, including when transcription is
disabled or fails. Older recordings without the metadata retain filename inference;
unknown recording times remain absent.

```text
session.json -> MKV recorded_at_local -> manifest.json source.recordedAtLocal
                                      -> Opus meeting.recordedAtLocal + tag
                                      -> transcription JSON source.meeting.recordedAtLocal
```

Portable packing copies the value into the embedded meeting manifest and
`CASSINI_RECORDED_AT_LOCAL` tag. Transcription-only packing and audio removal
preserve both. Rebuilding on a host with a different timezone does not convert the
saved label. Existing viewer formatting and retention precedence remain unchanged.
This applies to newly captured recordings; it does not backfill previously published
files.

## Static export

`./bin/cassini publish` is the preferred way to publish `.meeting` bundles. The
exporter it runs lives in `cassini-publisher` and can also be called directly.
Build self-contained browser packages from:

- directories that already contain `manifest.json`-style meeting artifacts, or
- processed `.opus` recordings produced by `cassini` (`.opus` files that contain
  embedded Cassini metadata)

From either source, export a ready-to-serve catalog with:

```bash
./cassini-publisher/bin/export-static-meetings.sh \
  --source-dir /path/to/meeting-artifacts \
  --output-dir /tmp/static-meetings
```

By default the export is **lightweight** (D-531): it writes the runtime meeting
catalog and per-meeting artifacts only — the viewer shell (`index.html` +
`assets/`) is served separately (from the Docker image in a deployment), so no
viewer `dist` is needed:

```text
exports/static-meetings/
  catalog.json
  meetings/
    daily-meeting--2026-03-04--12-36-53/
      meeting.opus
      transcript.words.v1.json
      transcript.readable.v1.json
      captions.vtt (optional)
      ...
```

Add `--rebuild-viewer` to also embed the viewer shell for a self-contained,
standalone-servable static site (this path requires the built viewer `dist`, and
builds it on demand):

```text
exports/static-meetings/
  index.html      # from the viewer build
  assets/...      # from the viewer build
  catalog.json
  meetings/...
```

Portable `.opus` inputs are decoded in the exporter and turned into the same
`transcript.words.v1` contract that the viewer expects, so no extra preprocessing
is required.

The generated `catalog.json` looks like:

```json
{
  "version": "cassini.viewer.catalog.v1",
  "meetings": [
    {
      "id": "daily-meeting--2026-03-04--12-36-53",
      "artifactPath": "./meetings/daily-meeting--2026-03-04--12-36-53",
      "title": "Daily Meeting",
      "dateLabel": "2026-03-04 12:36",
      "speakerCount": 6,
      "segmentCount": 42,
      "digestDurationMs": 1830000,
      "roomId": "rm_9f2a1c3d4e5b6a70",
      "roomName": "Daily Meeting",
      "jobId": "01K3Q7W8ZC9F0MJXQ2NB8V4RTD",
      "attemptNumber": 1
    }
  ]
}
```

`roomId` and `roomName` name the conversation the meeting was recorded in.
`roomId` is a deterministic one-way derivation of the room's identity — for a
Talk recording, of its conversation token — never the token itself, because for
a public conversation that token is also the link that joins it. Both are
optional and often absent: a meeting recorded before Cassini kept the room, or
one whose room lookup failed, simply has no room, and no consumer may require
one. They are separate from `title` because a title is free text that may have
been overridden or derived from a file name, while `roomName` is a claim about
which room this is — only the second is safe to group by.

**The two have different homes, which matters to anything that wants to change
one.** `roomId` lives in the `.opus`, and the exporter re-derives it from there
on every republish — so changing it means re-tagging the file (`cassini retag`,
which both maintenance scripts use). `roomName` lives only in this catalog: a
display name is editable and a sealed recording is not, so freezing a copy into
every artifact would mean honouring a rename by rewriting every file that room
ever produced. The operator stamps it onto the entry on every publish, from the
job's Talk binding, and carries the previous value across a republish when it
has none to stamp.

That name is the one the *job* recorded — the binding is written once, at record
start — so a republish restamps the same value rather than picking up a rename.
What moving it out of the artifact buys is not freshness but the ability to
correct it in one place; nothing refreshes it from Talk today.

`jobId` and `attemptNumber` say which operator job and attempt produced the
artifact. Both are optional — a meeting published by any other producer has
neither. `jobId` normally equals `id`, because the operator publishes its
artifact under the job id, but it is carried explicitly rather than assumed:
that equality is a convention of one publish path.

After the app has been built once, adding a new meeting to a deployed static site does not require
rebuilding JavaScript. Copy a new artifact directory under `meetings/<meeting-id>/` and append a new
entry to `catalog.json`.

If `public/demo/` exists in your working tree, `--source-dir` is optional and defaults to that directory.

For viewer-only development, the lower-level export implementation is still
available from this package:

```bash
cd cassini-viewer
npm run export:meetings -- --source-dir /path/to/meeting-artifacts
```
