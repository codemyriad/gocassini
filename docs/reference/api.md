# Operator API reference

This page covers the operator’s HTTP API and SSE event stream.

The operator API is primarily an operational backend surface.

The app's Operator section calls the administrative job and settings API.
The installed meeting browser also uses USER APIs for annotations, search, and
insights. AppAPI enforces each route's permissions.

The job paths below assume a root-mounted operator. In the installed ExApp,
prefix them with `/operator` under the AppAPI proxy. Annotations and insights
are sibling routes, outside that prefix.

See also:

- [Control panel](../components/control-panel.md)
- [Operator stack](../operator-stack.md)

## Create a job

```http
POST /jobs?provider=nextcloud-talk
Content-Type: application/json

{
  "platform": "nextcloud-talk",
  "url": "https://...",
  "guestName": "ZirmetoRecorder",
  "duration": 120,
  "stopWhenRoomEmpty": true,
  "roomEmptyGrace": 30
}
```

Behavior:

- accepts only `provider=nextcloud-talk`
- requires `platform = nextcloud-talk`
- requires `url`
- supports optional `guestName`, `duration`, `stopWhenRoomEmpty`, and `roomEmptyGrace`
- normalizes defaults before persistence
- requires an available recording slot
- returns `202` on acceptance
- returns `503` when recording capacity is full
- creates **no** job row on recording-capacity rejection

## Capture policy

`GET /settings` returns `retain_video` as a boolean, false by default. The
administrator-only `PUT /settings` accepts an optional `retain_video` boolean
and an optional `quality` field. Omitting `quality` preserves both the current
quality and its automatic/user policy source; explicitly supplying it pins the
quality as user-selected. Omitting `retain_video` preserves the saved choice;
explicit false disables future video capture. The app offers this choice in
**Operator → Publish pipeline**, independently of retention confirmation or
reminder dismissal. Hardware detection and unrelated settings updates preserve
explicit consent.

Recording admission resolves the trusted saved policy and stores `retain_video`
and `capture_mode` (`audio-only` or `audio-video`) in the job's request JSON.
Caller-supplied recording parameters cannot override it. The admitted child is
launched with that immutable snapshot, including an explicit `--retain-video`
boolean. A later Save changes subsequent captures. Older jobs without a capture
mode remain unknown; build/publish reruns reuse their existing media.

## List jobs

```http
GET /jobs
```

Returns newest-first logical job summaries.

This is the summary read model, not the full attempt history view.

### Room fields

On `job`:

- `room_name` — the Talk conversation's display name as it was when the job ran

It is `null` for a non-Talk job, for a job whose room-name lookup never
completed, and for any job recorded before this field existed.

The conversation's **token** is stored alongside it but is deliberately not
returned. For a public conversation the token is also the link that joins it, so
what leaves the operator is a one-way derivation of it — the `roomId` in a
published catalog — and never the token itself.

## Get one job

```http
GET /jobs/:id
```

Returns:

- `job` — the logical summary row
- `attempts` — newest-first attempt history

Useful for:

- current stage/state
- current artifact pointers
- preserved failures and reruns
- attempt-local artifact and log paths

### Seal-stage fields

The `seal` stage adds these fields to the response.

On `job`:

- `seal_queued_at`, `seal_started_at`, `seal_finished_at`
- `artifact_opus_path` — the canonical promotion, `current/<id>.opus`
- `artifact_opus_sha256` — the SHA-256 of the sealed file

On each entry of `attempts`:

- the same five fields, where `artifact_opus_path` is that attempt’s own immutable
  sealed file, `runs/<id>--attempt-NNN.seal/<id>.opus`
- `seal_log_path` — `runs/<id>--attempt-NNN.logs/seal.log`

All of them are `null` until the stage that writes them runs.

The split is the same one every other stage uses:

```text
job row      current/<id>.opus                 what is canonical now
attempt row  runs/<id>--attempt-NNN.seal/...   what this attempt sealed
```

`artifact_opus_sha256` is written by the seal and re-checked by the publish that
follows it, so the two rows together say which exact bytes were delivered.

## Stop a job

```http
POST /jobs/:id/stop
```

Behavior:

- valid only for `record/running`
- returns `404` for unknown jobs
- returns `409` when the job is not stoppable
- returns `202` when stop is accepted or already in progress
- sends `SIGTERM` to the live `zirmeto-nc record` subprocess first
- may escalate if the subprocess does not exit in time

Important meaning:

- this stops recording
- it does not automatically mean the whole job is abandoned
- if the recorder finalized a usable `.run`, the job can still continue through build and publish

## Rerun a job

```http
POST /jobs/:id/rerun
```

Behavior:

- valid only for terminal jobs
- requires a canonical ready `.run`
- creates a new attempt
- queues that attempt directly at `build/queued`
- returns `202` with the new attempt number

Current reruns are downstream-only:

- they do not re-record the meeting
- they reuse the preserved canonical `.run`
- they create fresh attempt-local `.meeting` and `.site` outputs

## Event stream

```http
GET /events
Accept: text/event-stream
```

Current event types:

- `job.created`
- `job.updated`
- `attempt.updated`

Each event carries:

- the current summary-row `job`
- the current `attempt` when available

The control panel uses this together with snapshot reads from `GET /jobs` and `GET /jobs/:id`.

## Storage usage index

```http
GET /storage/usage/details
POST /storage/usage/details
```

`GET` returns the most recently built storage index without scanning the
filesystem or Nextcloud. `POST` rebuilds that index and returns the refreshed
state in the same response. The response includes current and legacy published
Nextcloud roots, local directory totals, and retention `categories`. Each category
has `id`, `bytes`, `files`, `undated_bytes`, `undated_files`, and `days` containing
UTC `{date, bytes, files}` aggregates. Dates follow retention lifecycle records;
they describe files still retained, not historical disk usage. `category_error`
indicates incomplete lifecycle classification. Directory `formats` remain for
API compatibility. See [storage usage](../storage-usage.md) for category mappings,
accounting scope and chart controls.

The operator also rebuilds this index on fixed five-minute UTC boundaries. A
`POST` does not move or reset that schedule.

## Summary of stage and state values

Stage values:

- `record`
- `build`
- `seal` — packing the portable `.opus` this attempt will publish
- `publish`
- `done`

State values:

- `queued`
- `running`
- `succeeded`
- `failed`
- `interrupted`

Typical successful initial lifecycle:

```text
record/queued
-> record/running
-> build/queued
-> build/running
-> seal/queued
-> seal/running
-> publish/queued
-> publish/running
-> done/succeeded
```

Typical rerun lifecycle:

```text
build/queued
-> build/running
-> seal/queued
-> seal/running
-> publish/queued
-> publish/running
-> done/succeeded
```

`publish/queued` is reachable only through a completed seal. A job that reaches
`done/failed` from `seal` did not produce a verifiable portable meeting, and its
`error` carries the pack failure; the retry is a rerun, exactly as it is for a
failed build or publish.

A restart mid-pipeline resolves like this:

```text
  at crash            after restart          resumes?
  ────────────────    ───────────────────    ──────────────────────────────
  record/*            record/interrupted     no  — rerun
  build/queued        build/queued           yes — requeue dispatcher
  seal/queued         seal/queued            yes — requeue dispatcher
  publish/queued      publish/queued         yes — requeue dispatcher
  build|seal|publish  <stage>/interrupted    no  — the subprocess died; rerun
    /running
```

## Insights

Ask one question of several meetings and keep the answer.

These are the operator's only **USER** routes with a body: every logged-in
Nextcloud account may call them, and each call acts only on meetings that caller
can already read. They also sit at the container root, not under the operator
base path — `/insights`, the same shape as `/published/*`, not `/operator/…`.

### Create a run

```http
POST /insights
Content-Type: application/json

{
  "meetingIds": ["..."],
  "workflow": "summarise",
  "question": "",
  "provider": "",
  "model": ""
}
```

Behavior:

- requires at least one `meetingIds` entry
- `workflow` is optional — it falls back to the configured insight template
  when that can run, else to `summarise`: the same `default` that
  `GET /operator/insights/workflows` advertises. A configured template that
  cannot run is logged, not refused. A `workflow` that is named and cannot run
  is a `400`. `zirmeto-nc insight workflows --json` lists the registry
- `question` belongs only to a workflow that has somewhere to put one, and is
  refused **both ways**: sent to a workflow that takes none it would be dropped
  without being asked, and withheld from one that needs it the prompt would go
  out with its placeholder still in it. Either mistake is a `400`. The shipped
  `ask` workflow ("Ask your own question") takes one and requires it; every
  other shipped workflow asks its own. A custom template takes one exactly
  when its instruction contains `{{QUESTION}}` (see
  [Insight templates](#insight-templates))
- `provider` is optional — the id of one of the configured AI endpoints
  (`GET /operator/ai/providers` lists them). Absent, the deployment's
  configured insight endpoint answers; an unknown id is a `400`
- `model` is optional and needs `provider` (a model with no provider is a
  `400`). Absent or empty, the run asks for that endpoint's default model — the
  one set on the provider in AI providers. The app never sends one today; the
  field stays so a per-run override can return without a wire change
- returns `201` with the run

### List the caller's runs

```http
GET /insights
```

Returns `{"insights": [ ... ]}` — the runs that caller created, newest first,
and nobody else's.

### Get one run

```http
GET /insights/:id
```

Returns the run plus `document`, the finished markdown, once it has succeeded.

### Retry a failed run

```http
POST /insights/:id/retry
```

Valid only for a run in `failed`. The id is stable across attempts; each retry
increments `attemptNumber`. A retry replays the request as it was made — the
same workflow, meetings, question and the endpoint the caller picked — and
falls back to the deployment's configured endpoint only when the request named
none, or named one that has since been removed. A run that failed with
`template-changed` is a `409`: the retry would run the same template version
and be refused again, so it has to be asked anew.

### The run object

```json
{ "id": "ins_0123456789abcdef", "status": "queued",
  "createdBy": "alice", "attemptNumber": 1,
  "workflowId": "summarise", "workflowVersion": "v0", "workflowSha256": "...",
  "meetingIds": ["..."], "roomIds": ["..."], "question": "",
  "requestedProvider": "", "requestedModel": "",
  "provider": "", "model": "", "documentPath": "",
  "reason": "", "error": "",
  "createdAt": "RFC3339", "updatedAt": "RFC3339" }
```

`requestedProvider` and `requestedModel` are what the caller asked for (the
create body's `provider` and `model`); `provider` and `model` are what the latest
attempt actually reached, and are empty until an attempt has resolved them.

`status` is `queued`, `running`, `succeeded` or `failed` — the same four words
the `zirmeto-nc insight` CLI uses, deliberately not the job pipeline's five.

`reason` says why a `failed` run failed, as one token; it is `""` on any other
status. The operator stores only the token — the sentence a reader sees for it
is the app's, so a run that failed months ago reads in the current words. The
technical detail (the child's stderr, an HTTP status) is in the operator log,
never on the run.

| `reason` | Meaning |
|---|---|
| `bad-request` | `zirmeto-nc insight run` refused the request (exit 2) |
| `no-provider` | no AI endpoint is configured (exit 3) |
| `provider-refused` | the endpoint refused the call: key, quota, model name (exit 4) |
| `model-failed` | the model did not answer (exit 5) |
| `template-changed` | the template was edited or deleted after the run was requested, so the version its record names is no longer there to run (exit 6) |
| `write-failed` | the answer was produced but could not be written (exit 1) |
| `deliver-failed` | the document could not be PUT into the caller's Nextcloud files |
| `timeout` | the attempt hit the run timeout |
| `staging-failed` | the staging directory or catalog could not be written |
| `catalog-failed` | the caller's meeting list could not be read, or was empty |
| `meeting-unavailable` | a picked meeting is not readable by the caller (401/403/404) |
| `download-failed` | a recording could not be fetched from Nextcloud |
| `assemble-failed` | `zirmeto-nc meetings context` could not build the bundle |
| `interrupted` | the operator shut down or restarted, or the attempt stopped, before the run finished |
| `unknown` | an exit code the contract does not name |

`error` carries the same token for one release, for an app built against the
old field. Runs that failed before tokens existed still carry a sentence there,
prefixed with one of the first four tokens.

### Status codes

| Code | When |
|---|---|
| `400` | A request that cannot be run: no meetings, too many, an unknown workflow, a malformed id. Refused before any Nextcloud call |
| `404` | A meeting, or a run, the caller may not read — indistinguishable from one that does not exist |
| `409` | A retry against a run that is not `failed` — `queued` or `running` (it is already moving), or `succeeded` (it already has an answer) — or one that failed with `template-changed` |
| `502` | A scan that failed, or a request with no caller identity |

A failure is never an empty `200`.

### Insight templates

The templates a run can name. Built-in ones are compiled into the recorder;
custom ones are `<id>.md` files in the templates directory on the app's volume
(`operator/templates` under `APP_PERSISTENT_STORAGE`, or `--templates-root` /
`CASSINI_TEMPLATES_DIR`). Each file is front matter (`name`, `description`,
`version`) between two `---` lines, and the instruction as the body. The front
matter is not YAML: each value sits on one line, plain or quoted (`"..."` with
Go/JSON escapes, or `'...'` with `''` for a quote), and a `#` in a value is
part of it, never a comment (only a line that starts with `#` is skipped). A template takes the caller's
question when its instruction carries `{{QUESTION}}`, built in or custom, and
only then; there is no other input yet. A custom file with any `question` key,
or with `{{TEMPLATE}}` in its body, is listed as broken.

```http
GET /operator/insights/workflows                 (USER)
GET /operator/settings/workflows                 (ADMIN)
PUT /operator/settings/workflows/<id>            (ADMIN)
DELETE /operator/settings/workflows/<id>         (ADMIN)
```

- `GET /operator/insights/workflows` is what anybody generating an insight
  picks from: `{"default": "<id>", "templates": [...]}`, with `id`, `name`,
  `description`, `takesQuestion` and `origin` for each template that can run,
  and never the instruction. `default` is the configured insight template when
  it can run, else `summarise`; the Generate card opens on it. It is sent
  `Cache-Control: no-store`

- `GET` mirrors `zirmeto-nc insight workflows --json`: `id`, `version`, `sha256`,
  `name`, `description`, `origin` (`Built in` or `Custom`) and the
  `instruction` the model receives. A custom file that cannot run is listed
  with an `error` and no `sha256`, and a run that names it is a `400` carrying
  that reason. It still carries what could be read from the file — its body
  as `instruction` (the whole file when no front matter closes), and the
  `name` and `version` when those lines parse — so it can be opened and fixed.
  A templates directory that cannot be read leaves the built-ins listed; the
  operator logs the recorder's warning saying why no custom template is there
- `PUT` takes `{"name", "description", "instruction"}` (`description` may be
  empty), writes the
  file with the previous version plus one (the listed version, which a broken
  file still carries when its `version` line parses),
  never lower than the version a deleted template of that id reached (kept in
  `.versions.json` in the templates directory; one that does not decode is
  logged and read as empty). The file is checked alone in a
  staging directory first; one the recorder will not run never reaches the
  templates directory, and the save is a `400` with the recorder's reason.
  Otherwise it is renamed into place and the answer is the saved entry.
  A built-in id is a `400`: start a custom template from it instead. With
  `If-None-Match: *` the `PUT` only creates: a template already there under
  that id is a `412`, and the panel sends it for every new template
- `DELETE` removes a custom template. A built-in is a `400`, a missing one a
  `404`, and one that is the configured summary or insight template a `409` —
  unless the file shares a built-in's id, which it never runs in place of, so
  deleting it is allowed. The `409` body carries `step` (`summary` or
  `insight`) beside `error`. A file whose stem is not a usable id
  (`Team notes.md`) is listed broken under that stem and can be deleted by it,
  but never saved under it. A delete goes ahead when the registry cannot be
  listed (the id is then treated as no built-in's, and its version is not
  recorded), so a directory whose templates break the listing can be put right
- `PUT /operator/settings/llm` refuses (`400`) a summary or insight `template`
  changed to one that does not exist or cannot run. It is serialised with
  template saves and deletes, so a template cannot be deleted while a step is
  being pointed at it

## What the API does not try to be

The current API is not:

- a viewer content API
- a direct filesystem browser
- a durable work-queue API

It is the operator’s control and inspection surface. The one exception is
`/insights`: it is per-caller and multi-user by construction, which is why it
lives outside the ADMIN operator surface rather than beside `/jobs`.

## Publication and source retention

`GET/PUT /settings` includes `source_retention`: `storage-policy` (default) or
`delete-after-processing`. Omission preserves the saved choice. Disposal requires
`meeting_format=json`, `retain_video=false`, and enabled prepared transcription;
incompatible combinations return 400, and an unprepared selection returns 409.
The administrator can change settings during a recording. Admission freezes
capture and publication/retention policy in the job's request JSON; disposal jobs
also preserve their required transcription settings. Legacy jobs are unchanged.

Job details expose `availability.source_retention` and optional
`availability.media_cleanup` with `status` (`waiting`, `pending`, `error`,
`completed`), `last_error` and `completed_at`. Job-list rows include
`media_cleanup`; disposal state events include both that job field and
`availability`. Successfully removed source media uses availability `deleted`,
distinct from age-based `expired`. Rerun returns 409 for disposal jobs even if
cleanup has not finished.

`POST /jobs/{id}/cleanup` requests a cleanup retry for a terminal disposal job.
It returns 202 and resets the retry deadline; the worker checks due work every
30 seconds, subject to existing job/archive locks. It never reruns processing.
The installed `/operator/jobs/{id}/cleanup` route is ADMIN-only and requires the
normal versioned AppAPI route update when deploying.
