# Zirmeto Operator

`zirmeto-operator` is the long-running control-plane binary for Zirmeto's operator-backed meeting pipeline.

It is intentionally an orchestration and persistence wrapper around the existing Zirmeto CLI.
The operator does **not** implement live recording, build, or publish logic itself. Instead, it:
- accepts and persists jobs
- applies stage-specific concurrency rules
- runs `zirmeto-nc doctor --target record`
- invokes `zirmeto-nc record`, `zirmeto-nc build`, and `zirmeto-nc publish`
- persists logical job summaries, attempt history, and stop metadata
- reads downstream bundle manifests back on failure for lightweight error reporting

That boundary is deliberate. It keeps the operator focused on admission, lifecycle control, queueing, persistence, and observability while reusing the recorder/build/publish behavior already implemented in Zirmeto.

## Current scope (V5 runtime)

The current operator runtime supports:
- `POST /jobs?provider=nextcloud-talk` for live Nextcloud Talk recording jobs
- `POST /jobs/:id/stop` for intentional stop during the record stage
- `POST /jobs/:id/rerun` for explicit rerun of failed jobs
- `GET|POST /jobs/:id/summary` to see what writing a meeting's summary would cost, then write or regenerate it without transcribing again (ADMIN)
- `GET /summaries/missing` for the published meetings without a summary and the cost of writing them all (ADMIN)
- `GET|POST annotations/meetings/:id/summary`, the same for a meeting's readers (USER; see below for who may replace one)
- `GET /jobs` for logical-job summaries
- `GET /jobs/:id` for logical-job summary plus attempt history
- `GET /events` for tagged SSE job/attempt state-change events emitted from successful persisted operator writes
- real live record via `zirmeto-nc doctor --target record` then `zirmeto-nc record`
- queued build via `zirmeto-nc build`
- queued publish via `zirmeto-nc publish`
- versioned SQLite schema migrations tracked in `schema_migrations`
- persisted stop metadata on both the current attempt summary and attempt history
- startup interruption marking for any non-terminal persisted job and attempt

This is the implemented V5 operator slice: real Talk capture, explicit stop happy path, migration-backed persistence, failure inspection, explicit rerun, and the existing build/publish backbone.

## Operator architecture

The runtime is still one process with one HTTP server and one in-process scheduler/runtime.

```mermaid
flowchart TD
  HTTP["HTTP API\nPOST /jobs\nPOST /jobs/:id/stop\nPOST /jobs/:id/rerun\nGET /jobs\nGET /jobs/:id\nGET /events"] --> RT["main runtime\nvalidation\nadmission\nstate transitions"]
  RT --> DB[("SQLite jobs + job_attempts DB")]
  RT --> MIG["migration runner\nembedded SQL\nschema_migrations"]

  RT --> REC["record runtime\nlive zirmeto-nc record\nfixed slots"]
  REC --> REG["live record registry\nprocess handle + stop state"]
  REC --> RUN["per-attempt .run bundle\n<work-root>/<job-id>--attempt-XXX.run"]
  REC --> BQ["build queue"]

  BQ --> BUILD["build runtime\nworker pool\nmax-build-workers"]
  BUILD --> MEET["per-attempt meeting bundle\n<work-root>/<job-id>--attempt-XXX.meeting"]
  BUILD --> PQ["publish queue"]

  PQ --> PUB["publish runtime\nsingle worker"]
  PUB --> PSITE["per-attempt site bundle\n<work-root>/<job-id>--attempt-XXX.site"]
  PSITE --> SITE["live published site\n<site-root>"]

  REC --> CLI["Zirmeto CLI\ndoctor / record / build / publish"]
  BUILD --> CLI
  PUB --> CLI

  BUILD --> MAN1["failure extractor\nmeeting zirmeto.json"]
  PUB --> MAN2["failure extractor\nsite zirmeto.json"]
  MAN1 --> DB
  MAN2 --> DB
  DB --> HTTP
```

### Concurrency model

- **record runtime**
  - fixed-slot admission only
  - no durable queue
  - overflow returns busy and creates no job row
- **build runtime**
  - queue-backed
  - configurable worker pool
- **publish runtime**
  - queue-backed
  - intentionally flattened to one worker
  - every publish refreshes the shared site root serially

## Pipeline flowcharts

### Startup migration + interruption flow

On startup the operator first settles schema, then marks any non-terminal persisted job and current attempt as interrupted.

```mermaid
flowchart TD
  A["process start"] --> B["open SQLite store"]
  B --> C["load embedded migrations"]
  C --> D["baseline legacy V1 DB if needed"]
  D --> E["apply pending up migrations only"]
  E --> F{"job state is succeeded or failed?"}
  F -->|yes| G["leave row unchanged"]
  F -->|no| H["set state=interrupted\npreserve stage\nset interrupted_at + updated_at"]
  G --> I["start HTTP server + runtimes"]
  H --> I
```

### Job admission flow

```mermaid
flowchart TD
  A["POST /jobs?provider=nextcloud-talk"] --> B{"provider/body valid?"}
  B -->|no| R1["400 reject\nno job row"]
  B -->|yes| C{"record slot available?"}
  C -->|no| R2["503 busy\nno job row"]
  C -->|yes| D["normalize request\ninsert queued job row + attempt 1"]
  D --> E["start async record work"]
  E --> F["return 202 + job id"]
```

### Explicit rerun flow

```mermaid
flowchart TD
  A["POST /jobs/:id/rerun"] --> B{"job is done/failed?"}
  B -->|no unknown| N1["404 not found"]
  B -->|no wrong state| N2["409 not eligible"]
  B -->|yes but slots full| N3["503 busy\nno new attempt"]
  B -->|yes and slot available| C["copy preserved request_json\ninsert attempt N+1"]
  C --> D["update jobs summary\ncurrent_attempt_number + rerun_count"]
  D --> E["start async record work for attempt N+1"]
  E --> F["return 202 + job id + attempt number"]
```

### Live record happy path

```mermaid
flowchart TD
  A["record worker starts"] --> B["zirmeto-nc doctor --target record"]
  B --> C{"doctor succeeded?"}
  C -->|no| D["mark job done/failed"]
  C -->|yes| E["run zirmeto-nc record --call ... --out <job>.run"]
  E --> F{"usable .run finalized?"}
  F -->|no| G["mark job done/failed"]
  F -->|yes| H["persist artifact_run_path\nrecord_finished_at\nstop metadata"]
  H --> I["set stage=build state=queued\nset build_queued_at"]
  I --> J["push into build queue"]
  J --> K["build worker picks task"]
```

### Explicit stop happy path

```mermaid
flowchart TD
  A["POST /jobs/:id/stop"] --> B{"job is record/running?"}
  B -->|no unknown| N1["404 not found"]
  B -->|no wrong state| N2["409 not stoppable"]
  B -->|yes| C{"stop already in progress?"}
  C -->|yes| D["202 accepted"]
  C -->|no| E["persist stop_requested_at\nstop_signal_sent_at"]
  E --> F["send SIGTERM to zirmeto-nc record"]
  F --> G{"process exits within grace?"}
  G -->|yes| H["classify operator_requested if .run finalized"]
  G -->|no| I["hard kill fallback"]
  H --> J["continue to build/publish if usable .run exists"]
  I --> K["fail honestly if usable .run does not exist"]
```

### Build + publish flow

```mermaid
flowchart TD
  A["build worker starts"] --> B["run zirmeto-nc build <job>.run --out <job>.meeting"]
  B --> C{"build succeeded?"}
  C -->|no| D["read partial meeting zirmeto.json when present\npersist lightweight error\nstate=failed"]
  C -->|yes| E["persist artifact_meeting_path\nbuild_finished_at"]
  E --> F["set stage=publish state=queued\nset publish_queued_at"]
  F --> G["single publish worker picks task"]
  G --> H["run zirmeto-nc publish <work-root>/current/<job-id>.meeting --out <job>--attempt-XXX.site"]
  H --> I{"publish succeeded?"}
  I -->|no| J["read retained partial attempt site zirmeto.json\npersist lightweight error\nstate=failed"]
  I -->|yes| K["publish sink upserts the meeting into <site-root>\nwrite lineage in live zirmeto.json\npersist artifact_site_path\npublish_finished_at\ncompleted_at\nstate=succeeded"]
```

## Current implementation

### Record stage

The V1 fixture-backed record placeholder is no longer used by the operator runtime.

The current record stage:
- validates and normalizes the V2 trigger body
- defaults `talkAuthMode` to `hpb-internal`
- keeps `guest-participant` as an explicit fallback mode only
- defaults `guestName` to `ZirmetoRecorder`
- defaults `stopWhenRoomEmpty` to `true`
- defaults `roomEmptyGrace` to `30`
- runs `zirmeto-nc doctor --target record`
- runs `zirmeto-nc record --talk-auth-mode <mode> --call <url> --out <job>--attempt-XXX.run --name <guestName>`
- forwards explicit `baseURL` / `roomToken` as the native Talk target when present
- forwards `--duration`, `--stop-when-room-empty`, and `--room-empty-grace` only when explicitly requested
- keeps one canonical `.run` bundle per attempt under `<work-root>`

### Stop model

The explicit stop path is now part of the happy path.

The operator:
- keeps an in-memory registry of live record subprocesses
- accepts stop only while the job is `record/running`
- records `stop_requested_at` and `stop_signal_sent_at`
- sends `SIGTERM` first
- waits a bounded grace period
- falls back to hard kill only if the subprocess does not exit
- continues into build/publish if the recorder finalized a usable `.run`

The operator persists stop metadata on the current attempt summary and attempt history rather than mutating recorder-owned filesystem artifacts.

### Stop classification

The persisted stop model currently distinguishes:
- `room_empty`
- `duration_limit`
- `operator_requested`
- `signaling_connection_error`
- `join_failed`
- `no_audio_captured`
- `record_process_exit_nonzero`

`operator_requested` is intentionally operator-owned classification:
- if the operator accepted stop
- sent SIGTERM
- and the recorder finalized cleanly
- the job is still `done/succeeded`
- and `stop_reason=operator_requested` carries the distinction

### Build stage

Build still uses the Zirmeto CLI directly:

```bash
zirmeto-nc build <work-root>/<job-id>--attempt-XXX.run --out <work-root>/<job-id>--attempt-XXX.meeting
```

That produces a meeting bundle at:

```text
<work-root>/<job-id>--attempt-XXX.meeting/
```

The operator persists that directory in the active attempt row and mirrors the current or winning attempt path onto `jobs.artifact_meeting_path`.

### Publish stage

Publish still uses the Zirmeto CLI directly, but now targets an attempt-scoped retained site bundle first:

```bash
zirmeto-nc publish <work-root>/current/<job-id>.meeting --out <work-root>/runs/<job-id>--attempt-XXX.site
```

On success, the operator promotes a copy of that retained attempt site into the live shared site root:

```text
<site-root>/
```

Important details:
- the publish worker is still serialized to one worker
- every attempt keeps its own `.site` bundle for inspection
- failed publishes leave the current live `<site-root>` untouched
- successful publishes update the live `<site-root>` from the retained attempt-local `.site` bundle
- the live `zirmeto.json` gets optional lineage fields:
  - `published_by_job_id`
  - `published_by_attempt_number`
  - `published_at_utc`

The operator persists the retained attempt-local `.site` path on the attempt row and mirrors the live shared site path onto `jobs.artifact_site_path`.

## Why the operator shells out to Zirmeto CLI

The operator is intentionally an orchestration wrapper, not a second implementation of recorder/build/publish behavior.

That gives a few benefits:
- reuse existing Zirmeto orchestration as-is
- preserve current doctor/record/build/publish behavior
- avoid pulling recorder internals across the sibling-module boundary
- keep the operator focused on admission, queueing, persistence, and state transitions

This also works well on failure because the CLI already writes bundle manifests such as `zirmeto.json`.
The operator reads those manifests back from known output paths and uses them for lightweight failure reporting.

Examples:
- `build stage build: transcriber exploded`
- `publish stage publish: exporter exploded`

## Development vs prebuilt binaries

By default the operator resolves `CASSINI_BIN` to:

```text
<reporoot>/bin/zirmeto-nc
```

That wrapper script currently builds a fresh temporary Zirmeto binary on each call before executing it.
In development this is helpful because:
- it simulates real stage latency
- it exercises the same shell boundary the operator will use in practice
- it avoids hiding integration assumptions behind an in-process shortcut

For production-style use, point `CASSINI_BIN` at a prebuilt executable:

```bash
export CASSINI_BIN=/abs/path/to/prebuilt/zirmeto
```

The same idea applies to launching the operator itself. The convenience path:

```bash
./bin/zirmeto-nc operator start
```

ultimately resolves to `bin/zirmeto-operator`, which also builds a temporary binary when used from the repo checkout. That is fine for development. For a fixed binary path, set:

```bash
export CASSINI_OPERATOR_BIN=/abs/path/to/prebuilt/zirmeto-operator
```

## HTTP API

The operator API is intended to sit behind a same-origin UI proxy (for example the control panel Vite server or a deployment reverse proxy).
It does not need to emit browser CORS headers itself.

### Create a job

```http
POST /jobs?provider=nextcloud-talk
Content-Type: application/json

{
  "platform": "nextcloud-talk",
  "url": "https://example.test/call",
  "talkAuthMode": "hpb-internal",
  "guestName": "ZirmetoRecorder",
  "duration": 120,
  "stopWhenRoomEmpty": true,
  "roomEmptyGrace": 30
}
```

Behavior:
- accepts only `provider=nextcloud-talk`
- requires `platform="nextcloud-talk"`
- requires `url` or `baseURL + roomToken`
- supports optional `talkAuthMode`, `talkConnectURL`, `guestName`, `duration`, `stopWhenRoomEmpty`, and `roomEmptyGrace`
- normalizes defaults to `talkAuthMode=hpb-internal`, `guestName=ZirmetoRecorder`, `stopWhenRoomEmpty=true`, `roomEmptyGrace=30`
- `talkAuthMode=guest-participant` remains available as the explicit fallback
- returns `202` with a ULID job id
- returns `503` with no job row when record capacity is full

### Stop a running job

```http
POST /jobs/:id/stop
```

Behavior:
- returns `404` for unknown jobs
- returns `409` when the job is not in `record/running`
- returns `202` when stop is accepted or already in progress
- sends `SIGTERM` to the live `zirmeto-nc record` subprocess
- continues to build/publish when the run finalizes cleanly

### Rerun a failed job

```http
POST /jobs/:id/rerun
```

Behavior:
- returns `404` for unknown jobs
- returns `409` when the job is not in `done/failed`
- returns `503` when record capacity is full and no new attempt is created
- returns `202` with the logical job id plus the new `attempt_number`
- reuses the preserved normalized `request_json`
- starts a fresh attempt from `record` again
- preserves older attempts rather than overwriting them

### Write or regenerate a meeting's summary

```http
GET  /jobs/:id/summary
POST /jobs/:id/summary   {"replace": false}
GET  /summaries/missing
```

A `summarize` attempt writes a summary into the job's published meeting
without transcribing it again: it copies the published bundle, runs
`zirmeto-nc meetings summarize --force` with the LLM settings, and the ordinary
seal and publish deliver it (marks and shares kept, as for a speaker-edit
`refine`). The summary goes into the bundle so later speaker edits keep it.

- `GET` says what it would do and cost before anything is sent: `calls` (1),
  `words`, `estimated_input_tokens`, `provider`, `model`, `external` (the
  endpoint is not on this network, so it may be billed), `has_summary`, and
  `available` or a `reason` (`not_published`, `no_transcript`,
  `summaries_off`, `no_local_copy`, `busy`).
- `POST` queues it, `202` with the new `attempt_number`. Replacing an
  existing summary needs `{"replace": true}` (`409 has_summary` otherwise).
  Unlike a rerun it does not need the capture: the summary is written into
  the published meeting, so it works after retention removed the capture.
  A job whose meeting is deleted after processing has nothing to write
  into, and `reason` is `no_local_copy`. In the job list and the run, a
  summarize attempt's `build` stage is its summary step
  (`current_trigger_kind` is `summarize`).
- `GET /summaries/missing` lists published meetings with a transcript and no
  summary, with the total calls and estimated tokens: the dry run of a
  backfill.

Readers use `annotations/meetings/:id/summary` (`hasSummary`, `canWrite`,
`canRegenerate`, the same cost fields in camelCase, and `state`: `idle`,
`writing` or `failed`). Anyone who can read the meeting may write a missing
summary; replacing one is for a Nextcloud administrator or an owner or
moderator of the meeting's Talk room, the people Talk lets record it, asked
of Nextcloud as the caller (`403` otherwise). A reader asks for at most
`CASSINI_SUMMARY_WRITES_PER_HOUR` (default 10) an hour.

### List jobs

```http
GET /jobs
```

Returns full persisted job rows ordered newest first, including stop metadata such as `stop_reason`, `stop_requested_at`, `stop_signal_sent_at`, `record_exit_code`, and `record_stop_detail`.
These are logical-job summary rows, not full attempt-history payloads.

### Get one job

```http
GET /jobs/:id
```

Returns the full persisted row for that job, including any persisted stop metadata.
In V5 this response is wrapped as:

```json
{
  "job": { "... logical job summary ..." },
  "attempts": [
    { "... newest attempt ..." },
    { "... older preserved attempt ..." }
  ]
}
```

The `attempts` array is ordered newest first and includes attempt-scoped artifact paths, stop metadata, failure summaries, and log-path fields such as:
- `record_log_path`
- `build_log_path`
- `publish_log_path`

### Event stream

```http
GET /events
Accept: text/event-stream
```

Returns a broadcast SSE feed of tagged structured state-change events.

Current v1 event model:
- emitted after successful persisted job/attempt state writes
- uses event names such as `job.created`, `job.updated`, and `attempt.updated`
- payloads carry the current `job` summary row and, when relevant, the current `attempt`
- intended to be consumed together with snapshot reads from `GET /jobs` and `GET /jobs/:id`

## Runtime defaults

By default the operator keeps its runtime-owned state under:

```text
<reporoot>/zirmeto-operator/runtime/
```

| Path | Default |
|---|---|
| SQLite DB | `zirmeto-operator/runtime/jobs.sqlite3` |
| Work root | `zirmeto-operator/runtime/jobs` |
| Published site root | `zirmeto-operator/runtime/site` |

## Config surface

Flags:
- `--bind`
- `--db`
- `--work-root`
- `--site-root`
- `--zirmeto-bin`
- `--max-record-workers`
- `--max-build-workers`

Environment:
- `CASSINI_REPO_ROOT`
- `CASSINI_OPERATOR_BIN`
- `CASSINI_BIN`
- `WORK_ROOT`
- `SITE_ROOT`
- `MAX_RECORD_WORKERS`
- `MAX_BUILD_WORKERS`

## How to run locally

### Start the local Talk stack

From repo root:

```bash
./bin/zirmeto-nc dev stack up
```

Create a room:

```bash
CALL_URL="$(./bin/zirmeto-nc dev room create --name "Operator V2 validation" | tail -n1)"
echo "$CALL_URL"
```

### Start the operator

```bash
rm -rf zirmeto-operator/runtime
mkdir -p zirmeto-operator/runtime
./bin/zirmeto-nc operator start --bind 127.0.0.1:19080
```

Startup logs should print lines like:
- `db -> ...`
- `work_root -> ...`
- `site_root -> ...`
- `zirmeto_bin -> ...`
- `max_record_workers -> ...`
- `max_build_workers -> ...`

### Trigger a live job

```bash
curl -s -X POST \
  'http://127.0.0.1:19080/jobs?provider=nextcloud-talk' \
  -H 'content-type: application/json' \
  -d "{\"platform\":\"nextcloud-talk\",\"url\":\"$CALL_URL\"}"
```

Join the meeting in the browser and speak normally.

### Stop a running job if needed

```bash
curl -s -X POST http://127.0.0.1:19080/jobs/<job-id>/stop
```

### What to observe

Read job state:

```bash
curl -s http://127.0.0.1:19080/jobs
curl -s http://127.0.0.1:19080/jobs/<job-id>
```

Watch for transitions such as:
- `record/queued`
- `record/running`
- `build/queued`
- `build/running`
- `publish/queued`
- `publish/running`
- `done/succeeded`

Inspect produced artifacts:

```bash
find zirmeto-operator/runtime/jobs -maxdepth 2 | sort
find zirmeto-operator/runtime/site -maxdepth 3 | sort
```

Serve the published site if you want to inspect the output:

```bash
./bin/zirmeto-nc serve ./zirmeto-operator/runtime/site
```

## Schema migrations

On normal startup the operator:
- loads embedded numbered SQL migrations
- baselines pre-migration V1-shaped DBs onto the initial schema version when needed
- auto-applies pending **up** migrations only
- never auto-runs down migrations
- fails fast if migration history is inconsistent

The current migration set includes:
- `0001_initial_jobs.*.sql`
- `0002_record_stop_metadata.*.sql`
- `0003_job_attempts.*.sql`

## Job model

The operator now uses two persistence levels.

### `jobs` summary row

A logical job summary row stores:
- stable ULID `id`
- original `request_json`
- `provider`
- `stage`
- `state`
- `current_attempt_number`
- `rerun_count`
- artifact paths for `.run`, `.meeting`, and the live shared site output
- lightweight `error`
- stop metadata:
  - `stop_reason`
  - `stop_requested_at`
  - `stop_signal_sent_at`
  - `record_exit_code`
  - `record_stop_detail`
- per-stage timestamps
- `interrupted_at`
- `completed_at`

These fields describe the current or winning attempt for the logical job.

### `job_attempts` history row

An attempt row stores:
- `job_id`
- `attempt_number`
- `trigger_kind` (`initial`, `rerun`, `refine` for speaker edits, or `summarize`)
- what the transcription and summary steps did (`transcription_status`/`reason`/`detail`, `summary_status`/`reason`), copied from the built bundle
- `summary_mode`: `rewrite` when a speaker-edit save asked to rewrite the summary, empty to keep it
- preserved normalized `request_json`
- `stage`
- `state`
- attempt-scoped artifact paths for `.run`, `.meeting`, and retained `.site` output
- lightweight `error`
- stop metadata:
  - `stop_reason`
  - `stop_requested_at`
  - `stop_signal_sent_at`
  - `record_exit_code`
  - `record_stop_detail`
- attempt log-path fields:
  - `record_log_path`
  - `build_log_path`
  - `publish_log_path`
- per-stage timestamps
- `interrupted_at`
- `completed_at`

### Stage values

- `record`
- `build`
- `publish`
- `done`

### State values

- `queued`
- `running`
- `succeeded`
- `failed`
- `interrupted`

## Worker semantics

### Record stage

- capped by `max-record-workers`
- overflow returns busy and inserts no job row
- runs `zirmeto-nc doctor --target record`
- runs `zirmeto-nc record --talk-auth-mode <mode> --call <url> --out <job>--attempt-XXX.run --name <guestName>`
- forwards optional native Talk target fields `baseURL` / `roomToken` when present
- forwards optional `duration`, `stopWhenRoomEmpty`, and `roomEmptyGrace` only when explicitly requested
- keeps one canonical per-attempt `.run` bundle for downstream build

### Build stage

- queue-backed
- configurable worker count
- runs `zirmeto-nc build <job>--attempt-XXX.run --out <job>--attempt-XXX.meeting`

### Publish stage

- queue-backed
- always processed by one publish worker
- runs `zirmeto-nc publish <work-root>/current/<job-id>.meeting --out <work-root>/runs/<job-id>--attempt-XXX.site` (one meeting, not the library)
- on success, promotes a copy of that retained attempt site into `<site-root>`

## Failure reporting

The operator keeps logging on stdout/stderr.

For build/publish failures it also tries to recover lightweight failure detail from partial bundle manifests:
- build reads partial meeting `zirmeto.json`
- publish reads partial site `zirmeto.json`
- stored error shape prefers manifest `stage` + manifest `error`

For record-stage observability, the operator persists stop metadata and subprocess exit metadata on the job row.
For V5 inspection, the operator also persists attempt-scoped history and log-path fields on `job_attempts`.

## Restart semantics

On startup the operator marks every non-terminal job and attempt as interrupted before serving new work:
- queued jobs become `interrupted`
- running jobs become `interrupted`
- last `stage` is preserved
- completed `succeeded` and `failed` jobs are left unchanged

This is intentionally honest rather than resumptive. Automatic retry/resume is still not part of the operator scope; V5 adds explicit rerun instead.

## Testing

Repo-local automated checks:

```bash
cd zirmeto-operator
go test ./...
go build ./...

cd ../zirmeto-go-recorder
go test ./internal/zirmeto/...
```

CI also runs operator unit tests through `.github/workflows/ci.yml`.

For the operator runtime model — jobs, attempts, live recording, failure
inspection, and the rerun flow — see [../docs/operator-stack.md](../docs/operator-stack.md)
and the [operator API reference](../docs/reference/api.md).

## Annotation persistence and archive sync

Annotation POSTs commit a complete desired document and its search/tag rows to
`annotations.sqlite3` before returning `200`. GET reads that desired document;
it checks caller access with Nextcloud metadata but does not download audio.
Older recordings are imported in the background; an unprepared meeting returns
retryable `503`, while unreadable annotations remain unavailable.

Responses include an opaque `stateToken` and `sync` (`saved`, `pending`,
`delayed`, or `blocked`, plus desired/confirmed snapshot IDs). POST accepts an
optional `stateToken` precondition and `requestId` idempotency key. A repeated key
for the same caller and request returns the original response; changing its
payload returns `409`. Receipts remain for seven days, longer while archive sync
or a bulk job remains unresolved. `operationId` still groups marks for undo and
is not an idempotency key. Legacy `expectRevision` remains supported, but cannot
detect reconstruction of a lost database; use `stateToken` for that.

Two workers scan durable pending state at startup and every 30 seconds, alongside
immediate wake-ups. Each selects the latest desired snapshot under the same
recording lock used by republish. Transient errors retry from roughly five seconds
up to five minutes with jitter. A persisted in-flight snapshot and actual remote
content inspection recover an interrupted or ambiguous upload without confirming
a newer edit accidentally. Up to two imports and two sync workers may stage at
once; each recording is limited to 1 GiB, with an input and output copy per worker
plus the CLI's temporary rewrite files. Budget disk space for those temporary
copies. Shutdown waits for workers, importers, and accepted bulk jobs.

Republishing a damaged recording with the same audio restores its durable desired
annotations, even if they were previously marked synced. Replacement intent is
persisted before upload and reconciled after content verification or restart.
If a republish changes the audio digest, the replacement starts without the old
annotations, including pending edits; changing audio under one meeting ID is an
exceptional replacement, not an annotation migration.

The UI retains saved tags while showing delayed/blocked archive status. After
repairing a missing/unreadable recording, use **Retry recording update**, or POST
`{"ops":[],"retrySync":true}` to the same meeting route. Retry rechecks the remote
baseline; it never forces an overwrite of unexpected annotations. Bulk rename,
merge and delete keep durable target lists and progress across restarts. Tag
colors/icons remain in their separate style store.

Existing recordings are imported immediately on startup. Transient failures
retry automatically, and listing or opening a meeting also starts an import
when its document is missing. Opening it returns a retryable 503 while preparing.
The initial vocabulary gate stays closed until transient catalog imports finish,
preventing new edits from creating duplicate tag identities. Downloaded recordings
whose annotation content cannot be read stay outside coverage.

Keep the database volume durable. Managed schema migrations preserve it and
refuse unknown versions. If the entire volume is lost, rebuild desired and
confirmed state from the current `.opus` files with a new token generation;
unarchived edits and request receipts cannot be recovered. The database is no
longer a disposable cache. Back up SQLite consistently, including its WAL, rather
than copying only an open database file.

If only derived tag/search rows are lost, annotation backfill restores them from
the durable desired documents before checking the archive. Pending edits remain
searchable even when the archived document is older or temporarily unavailable;
rebuilding these rows does not confirm those edits as archived.

This design requires one active operator and operator-owned annotation writes.
Nextcloud ETags are conditional-write guards, not content hashes: the local
harness can reuse an ETag for equal-size writes in the same timestamp second.
The shared recording lock and downloaded-content verification are therefore
required. Run standalone annotation backfill only while the operator is stopped: file
locks coordinate one process. Multiple active operators or outside annotation writers need additional
coordination and are not supported by this queue.

List selection tagging uses `POST /annotations/batch` with `meetingIds` (1–100
unique catalog IDs), a required `requestId`, `ops`, and optional `tagStyles`.
Only whole-meeting `mark` and `unmark-tag` operations are supported. The caller's
visible catalog is resolved once and up to four current file permission checks
run concurrently before one transaction commits all documents, projections,
and the batch receipt. A rejected target rolls back the entire batch. Responses
contain `results` for every target and `tags` metadata for immediate rendering;
tag counts in this metadata are not a replacement for the vocabulary counts.
A repeated batch key replays the original response, while changed input returns
409. Batch receipts have the same seven-day minimum retention, extended while
any target remains unsynchronized. Both archive workers are woken after commit.
