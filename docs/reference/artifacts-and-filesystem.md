# Artifacts and filesystem

This page describes Zirmeto’s main artifact types and the operator’s runtime layout.

Transcription-only publication uses portable `.json` instead of `.opus`, including
the corresponding current, sealed and published paths described below. The
`artifact_opus_path` API field retains its historical name for both formats.
JSON publication normally retains source bundles for reruns. With explicit
`delete-after-processing` retention, successful promotion keeps only JSON;
terminal success or failure triggers journaled removal of source bundles, Opus
aliases and attempt media staging. Disposal subprocesses use job-owned
`runs/<job-id>--attempt-NNN.scratch` temporary directories, also removed by cleanup.
See [source disposal](../proposals/source-media-disposal/implementation.md).

## The four artifact shapes to know

| Artifact | Produced by | Purpose |
|---|---|---|
| `.run` bundle | record | durable capture output |
| `.meeting` bundle | build | transient build scratch (intermediate; packed into `.opus`) |
| `.site` bundle | publish | static viewer export |
| portable `.opus` | build/packaging flow; the operator's **seal** stage | the one canonical user-facing meeting format and only durable published contract |

The `.opus` portable file is the single user-facing deliverable. The `.meeting`
bundle and its manifests (`zirmeto.json` = `cassini.meeting.v1`, `manifest.json`
= `cassini.meeting-artifact.v1`) are internal build scratch, not a published
contract, and are scheduled for retirement once build/publish stop depending on
them.

## Common bundle manifest idea

Zirmeto bundles use `zirmeto.json` as the top-level bundle manifest.

Across bundle types, these fields answer the same questions:

- `kind` — what kind of artifact is this?
- `state` — is it preparing, ready, or failed?
- `stage` — where did processing stop?

Common state values:

- `preparing`
- `ready`
- `failed`

That shared model is what makes stage boundaries inspectable and rerunnable.

## `.run` bundle

Typical contents:

- `zirmeto.json`
- `recording.mkv`
- optional `session/` directory

Conceptually:

- input: Talk room
- output: reusable captured media

Use `.run` when you need to rerun or inspect the build stage.

New live `.run` manifests and source `session.json` indexes include
`capture_mode`: `audio-only` (default) or `audio-video` (explicit opt-in).
Operator recording jobs also store this admission snapshot and `retain_video` in
their request JSON. Missing provenance on an older recording means **unknown**,
not proof that video was excluded.

Audio-only sessions contain audio RTP logs and audio logical tracks; opted-in
sessions may also contain video logs and source MKV tracks. Audio RTCP and normal
transport/signaling are retained in both modes. Capture mode does not change the
portable `.opus` publication contract. Changing the policy affects new captures;
existing-source build and publish operations preserve their source. Source
retention determines when the whole source artifact, including opted-in video,
is deleted.

## `.meeting` bundle

Typical contents:

- `zirmeto.json`
- `meeting.webm`
- `transcript.words.v1.json`
- `manifest.json`
- optional `captions.vtt`
- optional `summary.md`

Conceptually:

- input: `.run` or raw `.mkv`
- output: an intermediate bundle staged for packing into a portable `.opus`

`meeting.webm` is the meeting's only Opus encode; packing copies its packets
into the `.opus` unchanged. How it is encoded is set by a named encode policy.
The default, `match-source`, sizes the encode from the recording's tracks:

- audio bandwidth (the highest frequency kept) stops where the widest track
  stops: a 16 kHz phone recording holds nothing above 8 kHz, so the mix is
  coded up to 8 kHz; Talk tracks count as full range (up to 20 kHz);
- bitrate is a third over what the highest-rate track spent per channel while
  someone was speaking, never above 64 kb/s. Per channel because the mix is
  mono (one channel): a participant sending stereo (two channels) at 64 kb/s
  counts as 32 kb/s, about what their voice needs once the two are mixed into
  one. The channel count is read from each Opus packet, since a Talk track's
  header says stereo whether or not the sender codes it. A track with fewer
  than 50 packets (about a second of Talk audio; often a participant who
  never unmuted) does not count.

`manifest.json` records the choice as `audioEncode`. A bundle without that
record was built with the earlier encode, policy `fixed-64k` (64 kb/s whatever
the sources carried). `zirmeto-nc build --audio-encode <policy>` rebuilds with a
named policy.

The `.meeting` bundle is transient build scratch, not a published format. Its
`zirmeto.json` and `manifest.json` are internal staging manifests, not a
consumer contract, and are scheduled for retirement. Prefer the portable `.opus`
as the durable, user-facing meeting artifact.

## `.site` bundle

Typical contents (lightweight by default — D-531):

- `catalog.json`
- `meetings/<meeting-id>/...`
- site-level `zirmeto.json`
- `index.html` + `assets/...` — **only** when published with `--rebuild-viewer`;
  by default the viewer shell is served from the Docker image, not the site

Conceptually:

- input: one or more ready `.meeting` bundles
- output: static browser-deliverable meeting library

Use `.site` when you need something the viewer can serve directly.

## Portable `.opus`

A portable Zirmeto `.opus` file is:

- an ordinary Ogg Opus audio file
- with Zirmeto metadata embedded inside it
- loadable by the viewer in portable mode

Conceptually:

- input: the same capture/build pipeline
- output: one file rather than an explicit bundle directory

## Published meeting directories vs raw `.meeting` bundles

A published meeting directory under `meetings/<id>/` is viewer-ready export output.

It may include extra viewer-facing files that were materialized during publish.

So:

- raw `.meeting` bundles are transient build scratch (an intermediate that gets packed into a portable `.opus`), not the canonical deliverable
- published meeting directories are exported viewer artifacts derived during publish

The canonical user-facing meeting artifact is the portable `.opus` file.

## Operator runtime layout

Assume these roots:

- `work-root = /var/lib/zirmeto-operator/jobs`
- `site-root = /srv/zirmeto-site/published`

### Canonical reusable artifacts

```text
<work-root>/current/
  <job-id>.run/
  <job-id>.meeting/
  <job-id>.opus
```

This is the operator’s canonical current library.

Think of it as “the latest successful reusable artifacts per logical job”.

`<job-id>.opus` is a **promotion** of the artifact an attempt sealed — a hard link
where the filesystem allows one — not an independent pack of the same meeting. It
is committed with a single atomic rename, so a reader sees either the whole
previous portable meeting or the whole new one, never neither.

### Attempt-local retained artifacts

```text
<work-root>/runs/
  <job-id>--attempt-001.run/
  <job-id>--attempt-001.logs/
    record.log
    build.log
    seal.log
    publish.log
  <job-id>--attempt-002.meeting/
  <job-id>--attempt-002.seal/
    <job-id>.opus
  <job-id>--attempt-002.site/
```

This is the preserved attempt history.

Think of it as “what happened in each execution pass”.

The `.seal` directory holds that attempt's portable meeting, and its shape is the
product of two constraints that pull in different directions:

- it has to be **attempt-scoped**, so a rerun cannot overwrite the artifact a
  queued publish is about to deliver — that race is exactly what D-583 removed;
- its **file name has to stay the job id**, because the static-site exporter
  derives a meeting's catalog id from the input file's stem. A file named
  `<job-id>--attempt-002.opus` would publish a rerun as a second, separate
  meeting rather than updating the first.

A directory per attempt satisfies both. The file inside it is immutable: it is
written once, digested, and never rewritten.

### Live published site

```text
<site-root>/
```

In deployment packaging, the shared parent mount is:

```text
/srv/zirmeto-site
```

and the live site itself is:

```text
/srv/zirmeto-site/published
```

> **The site root is only used by the `local` publish sink.** Under
> `--sink nextcloud-files` (the default for an installed ExApp) recordings are
> written into the `zirmeto` service account's Files and nothing is written
> here, so the operator does not serve this directory at all — archive requests
> go to Nextcloud or 404. The per-attempt `runs/<job>--attempt-NNN.site`
> directory is staging either way, and is removed once the sink accepts the
> meeting. See `docs/reference/configuration.md` for `--sink`.

Nextcloud Files holds installed ExApp recordings at
`zirmeto/ZirmetoRecordings/meetings/<job-id>.opus`. This private owner directory
has no remote `catalog.json`. The app shares each file through Nextcloud's core
sharing API and reads it as the caller. `/status` reports the owner root as
`recordings_access.root`. See
[Recording access and cutover](../direct-shares-cutover.md).

## Why both `current/` and `runs/` exist

The split exists so Zirmeto can do both of these well:

- preserve attempt history
- keep one canonical current artifact set per logical job

That is what enables:

- downstream reruns from preserved capture
- publish from the canonical current meeting library
- inspection of old failures without losing the winning artifact set

## Job-summary vs attempt-row artifact semantics

At the logical job summary level:

- `artifact_run_path` points at canonical `current/<job-id>.run`
- `artifact_meeting_path` points at canonical `current/<job-id>.meeting`
- `artifact_opus_path` points at canonical `current/<job-id>.opus`
- `artifact_opus_sha256` is the SHA-256 of the artifact the current attempt sealed
- `artifact_site_path` points at the live shared site root

At the attempt level:

- `.run`, `.meeting`, and `.site` paths point at attempt-local retained outputs when those outputs were created for that attempt
- `artifact_opus_path` points at that attempt's own immutable
  `runs/<job-id>--attempt-NNN.seal/<job-id>.opus`, and `artifact_opus_sha256` is
  its digest
- rerun attempts typically reuse the canonical `.run` and create fresh attempt-local `.meeting`, `.seal` and `.site` outputs
- a rerun rebuilds the audio with the encode policy recorded in `current/<job-id>.meeting` (`fixed-64k` when it records none), so the rebuilt `.opus` has the same audio and the marks made on the published one carry over; when that record cannot be read, the rerun fails rather than guess an encode that would discard the marks. Publication promotes that bundle, so it is absent when nothing was published yet or the publication carried no audio (a transcription-only `.json`); those reruns take the default encode. A published `.opus` whose local copy the retention policy expired has no readable record, so its rerun fails

The split is the same one every stage uses, and it is what lets a publish deliver
a specific attempt's artifact rather than whatever is currently canonical:

```text
  job row      current/<job-id>.opus                        what is canonical now
  attempt row  runs/<job-id>--attempt-NNN.seal/<job-id>.opus what this attempt sealed
```

## Retention

Configure container-local retention in Operator → Storage. All policies default
to keep forever; recordings, attempt history, current output archives and stage
logs can expire independently using UTC calendar dates. Job metadata and external
published recordings remain. Successful duplicate cleanup is independent of age.
The old artifact-retention flag/environment variable is deprecated and ignored.

See [container retention](../container-retention.md) for categories, date anchors,
exact deletion paths, whole-recording expiry, recovery, deployment and diagnostics.

## Live site lineage

When the operator promotes a successful site into the live root, the live site manifest can record lineage such as:

- `published_by_job_id`
- `published_by_attempt_number`
- `published_at_utc`

That makes it possible to answer: which attempt produced the currently served site?

## See also

- [Core pipeline](../core-pipeline.md)
- [Operator stack](../operator-stack.md)
