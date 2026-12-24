# Agent access to meeting recordings

How an agent — or any script — running **outside** Nextcloud reads the meetings a
Nextcloud account is allowed to read, and tags them, with no interactive
browser login.

## Goal

Give an agent what it needs to reason about your meetings:

| Command | What it answers |
|---------|-----------------|
| `zirmeto-nc meetings rooms` | Which conversations does this account have recordings from? |
| `zirmeto-nc meetings search "<words>"` | Where was this said, across the meetings I may read? |
| `zirmeto-nc meetings list` | Which meetings may this account read — optionally only a room's, a date range's, or a tag's? |
| `zirmeto-nc meetings fetch <id>` | Give me that meeting's single portable file. |
| `zirmeto-nc meetings context <id> [<id> ...]` | Give me those meetings as one document I can read. |
| `zirmeto-nc meetings tags` | Which tags are on the meetings I may read? |
| `zirmeto-nc meetings annotations <id>` | What is marked in that meeting, and by whom? |
| `zirmeto-nc meetings annotate <id> --ops <file>` | Mark that meeting, or remove marks, in one batch. |
| `zirmeto-nc meetings rename <id> <title>` | Rename that meeting for everyone with access (`--clear` restores the default). |

An agent that speaks MCP can read the same meetings without the CLI: see
[Connect an agent over MCP](#7-connect-an-agent-over-mcp). In the Zirmeto app,
**Connect an agent** at the foot of the rooms list shows the address and the
steps.

## How it works

The Zirmeto app serves a read surface. A command authenticates to Nextcloud
with the account's app password. Zirmeto asks Nextcloud for that caller's
current Files shares and uses its local SQLite index for meeting metadata.
Every recording read is made as the caller through Nextcloud WebDAV.

```text
zirmeto-nc meetings list -> Nextcloud authenticates caller
                      -> Zirmeto gets caller's current shares
                      -> local metadata provides titles and dates
                      -> filters narrow the visible meetings

zirmeto-nc meetings fetch <id> -> Zirmeto resolves the current share
                            -> Nextcloud WebDAV reads as caller
```

The installed app does not store a `catalog.json` in Nextcloud Files. The
standalone static exporter still creates one for portable archives.

`search` answers with references — meeting, speaker, and where in the recording
— and never with transcript text. That is deliberate rather than an omission:
reading what was actually said goes through `meetings context`, which fetches
the recording **as you**, so Nextcloud checks the permission on the words
themselves. A bug in search can at worst reveal that something exists.

Every search also reports how many of your readable meetings it actually
covered. A meeting the app could not index is reported as outside coverage
rather than as one with no matches, so "nothing found" never quietly means
"never looked".

Searching for a name also searches the spellings transcription produces for it,
because speech recognition reliably mangles project names — a result marked
`matched=alias` contains one of those, not the word you typed.

Three consequences worth internalising before you build on this:

- **A recording you may not read is answered `404`, exactly like one that does
  not exist.** That is deliberate: a recording you cannot see never reveals that
  it exists. The CLI therefore never says "forbidden" or "no such meeting" — it
  says *no recording you can read*.
- **An empty list means an empty list.** Against a current app, a failure to
  reach the archive is an error with a non-zero exit, not a `200` with nothing
  in it — so an agent can act on the difference. Against an older app reached
  through the `catalog.json` fallback the two are still indistinguishable, and
  the CLI says so rather than guessing.
- **Two commands write, through one route.** `meetings annotate` POSTs a
  batch of tags for one meeting (see [Tags and marks](#6-tags-and-marks)), and
  `meetings rename` POSTs a title for one — the same annotations route, the
  same visibility check. Everything else is `GET` and `HEAD`. Starting,
  stopping and re-running jobs stays on the operator's admin routes, off the
  agent path entirely. The viewer
  additionally offers deleting a meeting (`POST
  annotations/meetings/<id>/delete`, D-861) under the same rule — anyone who
  can read a meeting can delete it — but the CLI deliberately does not expose
  that route.

## Before you begin

You need:

1. **The `zirmeto` CLI.** From a checkout, `./bin/zirmeto-nc`. It needs `ffprobe` on
   `PATH` for `meetings context`, which reads the downloaded meeting's metadata.
   `zirmeto-nc doctor` checks for it.
2. **A Nextcloud account** on an instance running the Zirmeto app, which can read
   at least one recording. Verify in the browser first: if the account cannot see
   a meeting in the Zirmeto viewer, the CLI will not see it either. That is the
   whole point.
3. **A Nextcloud app password** for that account — not the login password.

### Create the app password

There is no CLI recipe for this; create it in the Nextcloud web UI.

1. Log in as the account the agent will act as.
2. Go to **Settings → Security → Devices & sessions**.
3. Under *Create new app password*, name it (for example `zirmeto-agent`) and
   confirm.
4. Copy the generated password immediately — Nextcloud shows it once.

Use an app password rather than the login password: it is scoped, revocable from
that same page without changing the account password, and it keeps working on an
instance that enforces two-factor authentication, where a login password over
Basic auth does not.

## 1. Point the CLI at your Nextcloud

Export the connection settings once. Passing the credential by environment
variable keeps it out of your shell history and out of the process list, where
`--app-password` would put it.

```bash
export CASSINI_NC_URL="https://cloud.example.com"
export CASSINI_NC_USER="alice"
export CASSINI_NC_APP_PASSWORD="xxxxx-xxxxx-xxxxx-xxxxx-xxxxx"
```

| Variable | Flag | Default |
|----------|------|---------|
| `CASSINI_NC_URL` | `--nextcloud-url` | *required* |
| `CASSINI_NC_USER` | `--user` | *required* |
| `CASSINI_NC_APP_PASSWORD` | `--app-password` | *required* |
| `CASSINI_NC_APP_ID` | `--app-id` | `zirmeto` |

A flag always wins over the environment. A bare host becomes `https://`, never
`http://`, so a typo cannot put the app password on the wire in clear text. Add
`--insecure` only against a local harness with a self-signed certificate.

## 2. List what the account may read

```bash
./bin/zirmeto-nc meetings list
```

Expected:

- A first line summarising the result:
  `meetings=2 caller=alice source=nextcloud-files`
- One line per meeting, newest first, matching the order the viewer shows:
  `meeting=01JZ8K… date=2026-08-11 10:32 room=rm_9f2a1c3d4e5b6a70 title=Daily Standup speakers=3 segments=120 duration_ms=1800000 fetchable=yes`.
  `date=` is the recording start in your local time zone with its offset, as
  one token (`date=2026-11-09T12:31+01:00`), when the meeting knows it, or the
  published zone-less `dateLabel` unchanged (`date=2026-08-11 10:32`) when it
  does not
- Exit code `0`.

`source=nextcloud-files` confirms the bytes came from Nextcloud Files, under
whichever audience that instance is set to: per-caller permissions where
recordings are visible to meeting participants, and every recording where they
are visible to anyone with a Nextcloud account. `source=unknown` means they did
not — you are most likely talking to a development operator serving a local
archive, which has no access control at all. `source=unrecognised` means the response
claimed some other origin, which is equally not a guarantee. Anything but
`nextcloud-files` also prints a warning on stderr, from all three commands.

`fetchable=no` marks a meeting recorded before the single-file format: it has no
portable `.opus`, so `fetch` and `context` cannot serve it.

For a machine-readable list, add `--json`. Entries are re-emitted exactly as the
server sent them, so the server's payload stays the single contract:

```bash
./bin/zirmeto-nc meetings list --json | jq -r '.meetings[0].id'
```

The document also carries `skipped`: the number of catalog entries that had no id
and were dropped. A non-zero value means the list is incomplete — the catalog is
malformed rather than short — so check it before treating the list as the whole
truth.

### Narrowing the list

Three optional filters, which combine — a meeting must satisfy all of the ones
you pass:

```bash
./bin/zirmeto-nc meetings list --room rm_9f2a1c3d4e5b6a70
./bin/zirmeto-nc meetings list --from 2026-08-01 --to 2026-08-31
./bin/zirmeto-nc meetings list --room rm_9f2a1c3d4e5b6a70 --from 2026-08-01 --json
```

`--from` and `--to` take `2026-08-11`, `2026-08-11 14:30`, or
`2026-08-11 14:30:05`, with no timezone: they are read in your local time zone.
A meeting whose catalog entry carries `recordedAtUtc` (when the recording
started) is compared by that instant. An older meeting with only a `dateLabel`
is compared by the label's digits, as before: that label is a wall clock whose
zone was never recorded, so no zone is claimed for it. A bare date covers the
whole day at both ends, so `--from 2026-08-01 --to 2026-08-31` means all of
August. A range whose ends are backwards is rejected (exit `2`) rather than
returning an empty list that would be indistinguishable from having no
recordings at all.

`--room` takes the `room=` value printed by `zirmeto-nc meetings rooms` — see
below. Matching is exact; there is no substring search.

When any filter is in effect the output gains a line naming it and counting what
it removed, so a short list is never mysterious:

```text
filter=from:2026-08-01 00:00:00 room:rm_9f2a1c3d4e5b6a70 excluded=37
```

In `--json` the same information is a `filter` object plus `excluded` and
`excludedUndated` counts. `excluded` is deliberately **not** folded into
`skipped`: `skipped` means the catalog is malformed, which a filter doing its
job is not.

A filter that matches nothing says so explicitly, and does not repeat the
mis-provisioned note — that would send you to debug a provisioning failure that
does not exist.

Meetings whose `dateLabel` cannot be parsed are left out of any dated range, in
both directions, and counted in a note. Their timestamp is unknown, so including
them would make the same meeting appear or vanish depending on which end of the
range you typed.

## 2b. List the rooms

```bash
./bin/zirmeto-nc meetings rooms
```

```text
rooms=2 caller=alice source=nextcloud-files
room=rm_9f2a1c3d4e5b6a70 name=Weekly Sync meetings=12 latest=2026-11-09T12:31+01:00 earliest=2026-05-05 10:30
room=rm_11bb22cc33dd44ee name=Old Standup meetings=3 latest=2026-07-02 09:00 earliest=2026-06-18 09:00
```

`latest=` and `earliest=` take the same two shapes as `list`'s `date=`.

The rooms are derived from the catalog you may already read, not fetched from
Talk, so a room you have no readable recording from does not appear. This
discloses nothing that `list` does not.

The `room=` column is the value `--room` accepts. It is a **derived id**, and
deliberately not the Talk conversation token: for a public conversation that
token is also the link that joins it, so publishing it alongside a recording
every signed-in account may read would turn "may read a past recording" into
"may join the live conversation". The id is a one-way function of the room's
identity — deterministic, so a room always derives the same id, and not
reversible into the token.

Set `CASSINI_ROOM_ID_PEPPER` on the app to a stable deployment-wide secret.
A Talk token is short, so an unpeppered derivation can be reversed by offline
enumeration. Choose the pepper once: changing it gives future meetings new
room ids, while existing recordings retain their published ids. Two rooms can
share a display name, so the CLI keeps distinct ids separate.

## 3. Read meetings as context

```bash
./bin/zirmeto-nc meetings context 01JZ8K3M4N5P6Q7R8S9T0VWXYZ
./bin/zirmeto-nc meetings context 01JZ8K3M… 01K2R4N7… 01K5T9P2…
```

Expected: a markdown document on stdout — for each meeting, its identity and
duration, the summary if one was generated, and the transcript as
speaker-attributed paragraphs. Use `--out FILE` to write it to a file instead,
or `--json` for the structured form (`zirmeto.meetings.context.v1`).

**Several ids produce one document**, holding the meetings in the order you
named them and separated by a `---` rule. In `--json` they arrive as a
`meetings` array whose every entry is exactly the single-meeting document the
command has always produced; one id is still that bare document, unwrapped. The
whole run is fetched against a single view of what you may read, and **an id you
cannot read fails all of it** — a bundle that quietly dropped a meeting would
answer a question asked of all of them using only some of them, and look right
doing it. The failing id is named on stderr, because the 404 wording cannot be.

`--timestamps` cites each passage's start time beside the speaker, as `MM:SS` or
`H:MM:SS` past an hour. Off by default, because it changes bytes consumers have
pinned. Use it when the answer has to point at where something was said; the
`--json` form always carries the raw timings whether or not it is set.

`--from` and `--to` read just a stretch of each meeting: only the passages
overlapping it, in milliseconds (what `search` and the JSON carry) or `MM:SS` /
`H:MM:SS` (what `--timestamps` prints). Reading two minutes around a moment
`search` found costs a fraction of the whole transcript. A passage straddling an
edge is kept whole; the meeting's details, summary and word count still describe
the whole meeting, and the document says which stretch it holds (a `- Window:`
line, or `window` in the JSON).

```bash
./bin/zirmeto-nc meetings context 01JZ8K3M… --from 12:00 --to 15:00
```

**Read this before quoting the transcript.** The transcript is *assembled from
the recording's word timings*, and both output modes label it
`derived-from-words`. A published meeting carries word-level timings and no
separately cleaned-up transcript, so paragraph breaks are inferred from pauses
and speaker changes. The words are verbatim; the punctuation and paragraphing are
not editorial. Do not present it as an edited or approved transcript.

If the meeting has no summary you get `_No summary was generated for this
meeting._` and a note on stderr. That is normal, not a failure: summaries are
generated only when the deployment has a summariser configured.

`--keep-opus FILE` keeps the download for one meeting; it is refused for several,
because one file cannot hold them. So is the same id given twice.

### Reading meeting files you already have

```bash
./bin/zirmeto-nc meetings context --local ./meetings/01JZ8K3M….opus
./bin/zirmeto-nc meetings context --local --catalog ./catalog.json ./meetings/*.opus
```

`--local` reads portable `.opus` files off disk instead of fetching ids from
Nextcloud, and needs none of the connection settings above. It is the same
reader, the same prose derivation and the same document — the file is simply
already there.

Two things follow from that, and both matter if you want the two paths to agree:

- **A meeting's id is its file's basename without the `.opus`.** That is how a
  published archive names a recording (`meetings/<id>.opus`), so files kept by
  `meetings fetch --out "<id>.opus"` keep the archive's ids for free.
- **The room is not in the file.** A catalog entry's room id is what the
  operator keeps current, and a room's display name lives only in the catalog
  because a name is editable and a sealed recording is not. `--catalog` points
  at a `catalog.json` to read both from, matched on the id, and a local run with
  one produces the same bytes as an id run over the same meetings. Without it a
  meeting renders with whatever room id its file was tagged with and no room
  name. A `--catalog` that does not list a named meeting is refused rather than
  quietly rendering it roomless.

## 4. The same document, served to the Zirmeto app

```text
GET published/meetings-context?ids=<id>,<id>[&format=json][&timestamps=true][&fromMs=<ms>][&toMs=<ms>]
```

The app needs the same bundle the CLI prints, and "the same" is only true by
construction if there is one implementation. So the operator does not assemble
one: it resolves what you may read exactly as it resolves `catalog.json`,
fetches each recording from Nextcloud Files **as you**, and runs
`zirmeto-nc meetings context --local` over the files — the CLI's own bytes, relayed.

It is a sibling of `catalog.json` under the same USER-level `published/` route,
so it is `GET`/`HEAD` only and needs no new server route.

| Answer | Means |
|---|---|
| `200` | The document, as `text/markdown` or `application/json` |
| `400` | The query is wrong — no ids, a repeated id, more than 20, an unreadable `format`/`timestamps`, or a window that ends before it starts. Nothing was fetched. |
| `404` | One of the ids is not in your readable set. Absent and denied are the same answer, as everywhere else here. |
| `502` | The request could not be answered: Nextcloud Files was unreachable, the caller could not be identified, or the render failed. **Never** an empty document. |

At most 20 meetings per request, because every id costs a whole recording
download and an uncapped set is a way to make the operator pull the archive.

## 5. Download the meeting file itself

```bash
./bin/zirmeto-nc meetings fetch 01JZ8K3M4N5P6Q7R8S9T0VWXYZ --out "./Daily Standup.opus"
```

Expected: `portable_meeting -> ./Daily Standup.opus bytes=…`, and a file that is
byte-identical to the published one. It is a single self-contained meeting —
audio plus the embedded transcript and summary — playable in any Opus player and
readable by `zirmeto-nc inspect`:

```bash
./bin/zirmeto-nc inspect "./Daily Standup.opus"
```

An interrupted download never lands at the destination: the transfer is staged
alongside it and moved into place only once complete, and an empty (0-byte) reply
is refused rather than saved as a `.opus` that fails when something reads it.

The file is created **readable by you only**. It holds a private meeting's audio
and transcript, and Nextcloud decided who may see it — so it is not published to
every account on a shared host. `chmod` it yourself if you need it wider.

## 6. Tags and marks

A **tag** is a label such as `hiring`. A **mark** puts a tag on a whole meeting,
or on a stretch of it. Marks are stored inside the recording's `.opus` file (see
[Annotations](./portable-meeting-format.md#annotations-tags-and-marks)), so
everyone who can read a meeting sees its marks, and a downloaded copy keeps
them.

### See what is tagged

```bash
./bin/zirmeto-nc meetings tags
```

```text
tags=2 caller=alice indexed=12 of 12 meeting(s) you can read
tag=tag_k3v9q2m7x4d8w1pz meetings=4 marks=9 label=hiring
tag=tag_p8r2w5n1c7e4t9aq meetings=1 marks=1 label=budget review
```

Only tags on meetings you can read appear. When `indexed` is lower than the
number of meetings you can read, a note says so: the app's tag index has not
read those meetings yet, so these counts, and `--tag`, do not cover them.

```bash
./bin/zirmeto-nc meetings annotations 01JZ8K3M4N5P6Q7R8S9T0VWXYZ
```

```text
meeting=01JZ8K3M4N5P6Q7R8S9T0VWXYZ revision=4 tags=1 marks=2 resolved=yes caller=alice
mark=mk_… target=meeting actor=person:alice created=2026-09-10T11:23:54Z operation=op_… tag_id=tag_k3v9q2m7x4d8w1pz tag=hiring
mark=mk_… target=14:29-14:44 actor=agent:alice created=2026-09-10T11:24:10Z operation=op_… tag_id=tag_k3v9q2m7x4d8w1pz tag=hiring
```

The app reads the marks out of the recording **as you**, so Nextcloud checks
that you may read it, exactly as it does for `context`. `target=` is `meeting`,
or the stretch of the recording to listen to. A value with a space in it is
quoted. `--json` prints the app's answer unchanged, including each range's
exact `startMs` and `endMs`.

`resolved=no` means the marks were made against different audio, for example
before the recording was processed again. Their times do not point into this
recording, and the app will not add new marks to it.

### Add and remove marks

Write the batch as an `{"ops": [...]}` document:

```json
{"ops": [
  {"op": "mark", "tag": {"label": "hiring"}, "target": {"kind": "meeting"}},
  {"op": "mark", "tag": {"label": "hiring"},
   "target": {"kind": "time-range", "startMs": 869000, "endMs": 884000}}
]}
```

```bash
./bin/zirmeto-nc meetings annotate 01JZ8K3M4N5P6Q7R8S9T0VWXYZ --ops ./ops.json
./bin/zirmeto-nc meetings annotate 01JZ8K3M4N5P6Q7R8S9T0VWXYZ --ops - < ./ops.json
```

```text
annotated=01JZ8K3M4N5P6Q7R8S9T0VWXYZ revision=5 operation=op_… added=2 removed=0 not_found=0 resolved=yes caller=alice
change=added mark=mk_…
change=added mark=mk_…
hint=undo this batch's marks with {"op": "undo-operation", "operationId": "op_…"}
```

Renaming goes through the same route as one `set-title` op, wrapped as its own
command. The title shows for everyone with access and travels inside the
meeting's portable file; `--clear` restores the recorded default.

```bash
./bin/zirmeto-nc meetings rename 01JZ8K3M4N5P6Q7R8S9T0VWXYZ "Q4 hiring sync"
./bin/zirmeto-nc meetings rename 01JZ8K3M4N5P6Q7R8S9T0VWXYZ --clear
```

```text
renamed=01JZ8K3M4N5P6Q7R8S9T0VWXYZ revision=6 caller=alice title=Q4 hiring sync
```

| Op | Effect |
|---|---|
| `mark` | Adds a mark. `tag` is `{"label": …}`, or `{"id": …}` for an existing tag. A label already used anywhere in the archive reuses that tag, ignoring case. `target` is `{"kind": "meeting"}`, or `{"kind": "time-range", "startMs": …, "endMs": …}` in milliseconds from the start of the recording |
| `unmark` | Removes one mark, by its `itemId` (the `mark=` value) |
| `unmark-tag` | Removes every mark of one `tagId` on this meeting, or only those with a given `target` |
| `undo-operation` | Removes every mark one batch added, by its `operationId` |
| `relabel` | Renames a tag on this meeting only |
| `merge-tag` | Moves every mark of one `tagId` on this meeting to `into` (`{"id": …, "label": …}`), dropping any that would duplicate one `into` already has |

Before an agent writes marks, know that:

- **Every mark carries your account.** The app stamps each new mark with the
  Nextcloud user you authenticate as. The command never sends a user id, so it
  cannot claim to be anyone else. `--actor-kind` says whether a person or an
  agent made the marks, and defaults to `agent` because this CLI is what agents
  drive. It is a label for display and undo, not a permission.
- **Tags are shared.** Anyone who can read a meeting can mark it, and everyone
  who can read it sees the marks.
- **Marks travel with the file.** A downloaded or shared recording carries its
  marks and the user id of whoever made each one.
- **Retrying is safe.** A mark identical to an existing one is not added again,
  and an `itemId` that does not exist is reported as `not_found` rather than
  failing the batch.
- **Undo is one op.** Every batch has an operation id (choose it with
  `--operation-id`), and `undo-operation` removes everything that batch added.
  The success output prints the op to send.
- **`--expect-revision N` guards against someone else's edit.** The batch is
  refused (exit `3`) unless the meeting's marks are still at revision `N`; `0`
  means "only if it has no marks yet". Without the flag, two batches sent at
  once both apply, one after the other, and neither is silently dropped.

A batch is at most 64 KiB and 200 ops. The CLI refuses a file that is not one
`{"ops": [...]}` document with at least one op before sending anything. The app
validates the ops themselves, and says what is wrong (exit `4`).

### Narrow a search or a list to a tag

```bash
./bin/zirmeto-nc meetings search "offer" --tag hiring
./bin/zirmeto-nc meetings list --tag hiring --from 2026-08-01
```

`--tag` takes a label or a `tag=` id. The app keeps only the meetings with a
mark of that tag **before** it searches, so a match is never hidden by
filtering a page of results. A search moment inside a marked stretch lists the
marks it falls in, as `marks=hiring`.

Before narrowing, the CLI asks the app for its tags. An app that does not offer
tags would ignore `--tag` and answer with every meeting as though it had
narrowed them, so against such an app the command fails instead. The same
answer adds a note when no meeting you can read carries the tag, or when some
of your meetings are not in the tag index yet. With `--json`, those notes go to
stderr as `warning=` lines.

## 7. Connect an agent over MCP

Zirmeto serves the same reads as an [MCP](https://modelcontextprotocol.io)
server, so an agent can use them as tools without the CLI installed. In the
Zirmeto app, **Connect an agent** at the foot of the rooms list opens a panel
with this instance's address and the three steps below.

```text
https://<your-nextcloud>/index.php/apps/app_api/proxy/zirmeto/mcp
```

It authenticates exactly as the CLI does, with the account's
[app password](#create-the-app-password), sent as a bearer token:
`Authorization: Bearer <app password>`. Nextcloud checks it and names the account
to Zirmeto, so the agent reads as that account and sees what it sees — no more.
For Claude Code:

```bash
claude mcp add --transport http zirmeto \
  https://<your-nextcloud>/index.php/apps/app_api/proxy/zirmeto/mcp \
  --header "Authorization: Bearer <app password>"
```

Other clients take the same address and header, usually as:

```json
{
  "mcpServers": {
    "zirmeto": {
      "type": "http",
      "url": "https://<your-nextcloud>/index.php/apps/app_api/proxy/zirmeto/mcp",
      "headers": { "Authorization": "Bearer <app password>" }
    }
  }
}
```

Revoking the app password in **Settings → Security → Devices & sessions**
disconnects the agent.

| Tool | Answers | Returns |
|------|---------|---------|
| `rooms` | Which conversations does this account have recordings from? | `meetings rooms --json` |
| `list` | Which meetings may this account read, optionally a room's (`room`), a date range's (`from`, `to`) or a tag's (`tag`)? A page at a time: `limit` (default 25, max 100) and `offset`, newest first | A page of `meetings list --json`: `total` counts every match, and each entry is the typed subset an agent acts on (`id`, `title`, `dateLabel`, `recordedAtUtc`, `roomId`, `roomName`, `roomDisplayName`, `speakerCount`, `segmentCount`, `durationMs`, `fetchable`), never the archive's storage paths |
| `search` | Where was this said? (`query`, optional `speaker`, `room`, `tag`, `limit`) | `meetings search --json`: references only |
| `context` | Give me those meetings to read. (`ids`, optional `fromMs`, `toMs`) | `zirmeto.meetings.context.v1`, always as the `meetings` container |
| `tags` | Which tags are on the meetings I may read? | `meetings tags --json` |
| `annotations` | What is marked in that meeting, and by whom? (`id`) | `meetings annotations --json` |

Every tool is **read-only**, and marked so, which lets careful clients skip the
per-call confirmation. Marking, renaming and downloading the meeting file stay
CLI-only for now. The rules are the CLI's:

- **Access is Nextcloud's.** Each tool resolves your current shares exactly as
  the matching CLI command does; a meeting you cannot read is reported exactly
  as one that does not exist.
- **`search` never returns what was said.** It names the meeting, the speaker
  and `startMs`/`endMs`; reading the words is `context`, which fetches the
  recording as you. To read around a hit, pass `fromMs` a minute before its
  `startMs`.
- **Failures are errors, never empty answers.** A tool that cannot answer — the
  index unavailable, Nextcloud unreachable, a call that arrived without an
  identity — returns a tool error saying so.

The server is stateless and answers each `POST` with one JSON body (no event
stream, no session), which is what passes through Nextcloud's AppAPI proxy
unchanged. It exists only where Zirmeto runs as a Nextcloud app; a standalone
operator, which cannot tell who is calling, does not serve it. Every call is
logged with the calling account, never with its arguments.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Success — including a `list` that found no readable meetings |
| `1` | Runtime failure: credentials rejected, nothing readable at that id, Nextcloud Files unavailable, unreadable meeting file |
| `2` | Usage or configuration error: a missing flag, a bad argument, an unparseable `--from`/`--to`, or a date range whose ends are backwards |
| `3` | `annotate` only: `--expect-revision` did not match, because someone else changed the marks |
| `4` | `annotate` only: the app refused the ops, or the batch is malformed or too large |
| `5` | `annotate` only: the meeting's marks were made against different audio, so none can be added |

Codes `3` to `5` mean the same as they do for `zirmeto-nc annotate`, which works on
a local file.

## Troubleshooting

**`Nextcloud rejected the credentials for user "alice"`** — the app password is
wrong, revoked, or belongs to a different account. Generate a new one. The error
names where the credential was read from (`env CASSINI_NC_APP_PASSWORD` or
`flag --app-password`) so you know which to fix; it never echoes the value.

**`meetings=0` with the mis-provisioned note** — either the account genuinely has
no readable recordings, or the recordings folder is not set up. Check the same
account in the Zirmeto viewer in a browser: if it sees nothing there either, this
is a provisioning question, not a CLI one.

**`your filter excluded all N readable meeting(s)`** — not a permissions or
provisioning problem: the account can read N meetings and your filter matched
none of them. Widen it, or run `zirmeto-nc meetings rooms` for a `room=` value that
exists. `--room` matches exactly and takes the printed value verbatim.

**A meeting shows `room=-`** — its published metadata contains no room id.
It remains readable without a room filter.

**`no recording you can read at that id`** — the id is absent from *this
account's* catalog. It may not exist, or it may exist and belong to someone else;
these are answered identically on purpose. Run `meetings list` to see what this
account can read.

**`Nextcloud Files is unavailable`** — an outage on the Nextcloud side, not a
permissions problem. Retrying later is reasonable; re-checking the app password
is not.

**`refusing to follow a redirect`** — the CLI will not follow redirects, because
the Nextcloud credentials would travel to wherever the redirect points. Set
`--nextcloud-url` to the URL your instance actually serves on (most often this
means `https://` rather than `http://`).

**`the catalog points outside the Nextcloud you configured`** — a catalog entry
named a different host. That is refused for the same reason: the request carries
your app password. If it is not an attack it is a misconfigured export, and it is
worth reporting.

**`read the downloaded meeting: … not a portable meeting`** — the fetched file is
not a Zirmeto portable `.opus`. Keep it with `--keep-opus FILE` and run
`zirmeto-nc inspect` on it to see what arrived.

**`ffprobe … executable file not found`** — `meetings context` needs `ffprobe` on
`PATH` to read the meeting's metadata, on both the id path and `--local`.
`meetings list` and `meetings fetch` do not. Install ffmpeg, or use `fetch` and
inspect elsewhere.

**`context failed on meeting id "…"; a bundle is all N of its meetings or none`**
— one id of several could not be read, so no document was produced. It is absent
or it belongs to someone else; these are answered identically on purpose. Drop
it, or run `meetings list` to see what this account can read.

**`this Zirmeto app does not offer tags and marks`** — the app is older than
tags, or it runs where a mark cannot be attributed to a Nextcloud user
(outside AppAPI, or publishing to a local folder). `--tag` fails for the same
reason instead of returning every meeting. Ask an administrator to update the
app.

**`the app is still building its tag index`** — the app is reading the tags out
of the recordings, after an upgrade or a reset. Wait and retry.

**`no longer at the revision you expected`** (exit `3`) — someone changed the
meeting's marks after you read them. Run `meetings annotations <id>` again and
decide whether your batch still makes sense.

**`the batch may or may not have been committed`** — the connection failed
before the app answered. Check with `meetings annotations <id>`. Re-running the
same ops is safe, because a mark that already exists is not added twice.

**`route declarations may predate tags`** — Nextcloud refused the write on the
annotations route. It applies an app's new routes only when the app's version
changes, so the app needs updating.

## Related

- [Portable meeting format](./portable-meeting-format.md) — the contract for the
  `.opus` file this fetches.
- [Nextcloud recordings permissions](./exapp-nextcloud-recordings-permissions.md)
  — who can read which recording, and how that is configured.
- [Operator API](./reference/api.md) — the full HTTP surface, including the admin
  routes this deliberately does not touch.
