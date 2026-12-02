# Topic suggestions

Cassini can read each meeting's transcript and suggest which of your topics it
was about. A person confirms or rejects every suggestion; only a confirm writes
a tag into the recording. This page is for the administrator who runs it. The
design is in [proposals/automatic-tagging](./proposals/automatic-tagging/README.md).

> **Status: preview.** Topics are suggested on the meeting page and in a
> review queue, and recurring themes no topic covers are proposed as new
> topics. Each of these, and the Settings card, is marked **Preview** and
> carries the line "Topic suggestions are a preview. They can be wrong or miss
> topics, and have been tested on English meetings only." (on the meeting page,
> in each suggestion's details). On English meetings, measured against
> labelled meetings, about 3 suggestions in 4 are right and about 3 in 5 of
> the topics a meeting is about are found
> ([evaluation](./proposals/automatic-tagging/evaluation.md), Gate 2). It
> stays a preview because:
>
> - the labels came from two model labellers, not people, so nobody has yet
>   checked what those numbers are worth;
> - English is the only validated language. Suggestions on meetings in other
>   languages say that their language is not validated;
> - it has run only on amd64 servers, on the CPU. arm64 and the CUDA image are
>   not tested.

## Unannounced preview

Topic suggestions ship in every release but are locked, and not announced:
until someone unlocks them on a server, Settings shows no card and no model
for them, the meeting page, **Needs review** and Manage tags show nothing, and
nothing runs. They are being tried on the maintainer's own server first, and
nothing in the release notes, the docs index, the privacy page, the app's
deploy options or `cassini-operator --help` mentions them.

To unlock them, from a shell on the Docker host:

```bash
docker exec nc_app_gocassini cassini-operator topics-preview on
```

Then, in **Settings**, download the **Topic suggestions** model and switch
suggestions on, as in [Switching it on](#switching-it-on). The running
operator notices the change at its next request; no restart is needed.

To lock them again:

```bash
docker exec nc_app_gocassini cassini-operator topics-preview off
```

Locked, they behave as if switched off: nothing is read, queued or suggested,
and Settings hides them. Everything they stored is kept, and so is the
Settings switch, so `topics-preview on` brings them back as they were.
`cassini-operator topics-preview status` says whether they are locked and
whether the Settings switch is on. `backfill-topics` refuses while they are
locked.

## Words used on this page

- **Topic**: a tag with a written definition, described by the people who tag
  meetings.
- **Passage**: a stretch of 25 to 120 words of one transcript, cut at sentence
  ends, pauses and speaker changes. Each passage gets one vector.
- **Vector** (embedding): 768 numbers that place a text by meaning, so similar
  subjects end up close together.

## Reviewing many meetings

**Needs review** in the rooms list opens the queue: every suggestion waiting
on the meetings you can read (in the selected room, when one is), grouped by
topic, each with a short quote. Select its timestamp to open the quoted passage. Confirm or reject one meeting at a time, or
use **Select all shown meetings**, uncheck any exceptions, and choose **Confirm selected** (up to 100 meetings): each meeting is decided
exactly as it would be on its own page. From the keyboard, the arrows move
between meetings, Space selects, C confirms and R says "not this meeting".

The queue opens with the preview line, then one line of coverage, for
example "Checked 112 of the 130 meetings you can see · 12 waiting · 6 could
not be checked (no transcript) · 9 in languages not yet validated", and its
limits: a missing suggestion does not mean the topic was absent. List rows
carry a dashed "2 suggested" badge. Tag filters and search never match a
suggestion. Like search, the queue lists the meetings your current shares let
you read; opening or deciding one checks your access to that recording again.

## Starter topics

Switching on the preview installs nine editable topics, also on servers already
trying it. A server that has the first six receives the three newer ones.

| Topic | Finds | Where it looks |
| --- | --- | --- |
| **Agenda** | Someone starting the meeting: what it is for, what it will cover, who goes first. | First fifth, up to five minutes |
| **Chitchat** | Greetings and personal catch-ups before the meeting starts. | First fifth, up to five minutes |
| **Tech check** | People checking or fixing sound, microphones, video or the connection. | Anywhere |
| **Decisions** | Someone stating a choice the group or a participant made. | Anywhere |
| **Action items** | Promises and requests to do a concrete task after the meeting. | Anywhere |
| **Scheduling** | Arranging when to meet next, and who will be away, late or unavailable. | Anywhere |
| **Open questions** | A question nobody can answer yet, a choice still to make, or a subject put off to later. | Anywhere |
| **Concerns** | Someone voicing a worry, a risk or a hesitation about a plan. | Anywhere |
| **Wrapping up** | Last questions, thanks and goodbyes. | Last fifth, up to two minutes |

Pricing and Product naming remain optional examples in the topic editor.

These starters look for an English speech cue and compare its surrounding passage
to the definition. One matching passage can be enough. Hesitation sounds and
repeated words inside a cue do not stop a match. Decisions and commitments that
nobody puts into words, unfamiliar phrasing and very short exchanges can be
missed: on the recordings used to choose the cues, about four in five
suggestions were right, and a starter found well under half of what a reader
would mark. Action items is the widest: expect about two passages per meeting.
Open **Needs review**, choose a timestamp, then use **Choose passages to tag**
to keep the moments you want.

The cues were chosen on labelled passages
([evaluation](./proposals/automatic-tagging/evaluation.md), "Starter topics,
second round"). Blockers, Kudos, Introductions and Recap were measured and
left out.

An existing topic with the same name takes precedence. You can retire a starter
or edit its definition. An edited definition uses the regular topic scorer.
Restarting or switching the preview back on preserves those choices.
In **Manage tags → Topics** a starter still on Cassini's wording carries a
**Built-in** badge, and its editor says where in the meeting it looks. Changing
the definition shows a warning before you save: the topic then loses its cues
and is matched like a topic you described. The topic's **History** can bring
the built-in wording back.

A starter nobody edited follows Cassini's wording: when an update rewords it,
the history shows that revision as "reworded by Cassini". New cues apply after
each meeting is read again, which the update starts by itself.

## Describing topics

Once an administrator enables suggestions, any signed-in reader with access to
at least one meeting can create and edit definitions in **Manage tags → Topics**.
The library includes topics that have yet to match a recording. Applying a
manual or suggested tag to a recording requires read access to that recording.

- **New topic**: choose an editable example or start with a name and a definition of up to 1,000 characters, written in
  your own words as you would explain the subject to a new colleague. People who can tag meetings can see the name and definition.
- As you type a definition, **Passage preview** checks up to your 60 newest
  indexed meetings. It shows the total number of qualifying spans, up to three
  matching excerpts, and up to three **Possible missed matches**. Cassini picks
  these last examples from the passages it would skip, choosing the ones most
  similar in meaning to your definition.
  Choose **Browse all matches** to see all qualifying passages in pages of 20,
  ordered by match strength. Click a timestamp to open the transcript in another tab and keep editing.
  The preview includes previously reviewed passages. It saves no topics,
  suggestions or tags.
- **Write the definition in the language the meetings are held in.** A
  definition in another language matches less: on our two Italian meetings,
  English definitions found 3 of the 7 labelled topics.
- **Describe as topic…** on an existing tag keeps that tag, so meetings that
  already carry it count as the topic's. When the tag is on meetings from only
  one conversation you can read, the editor warns that describing it shows its
  name to everyone.
- **Edit** changes the name, colour or definition. A new name is also written
  into your own meetings, as a rename in the Tags tab is; meetings you cannot
  read keep the old name. A new definition is compared with every checked
  meeting again, from the stored vectors, without reading the meetings again.
- **Retire** stops suggestions for the topic; its tags stay on meetings, and
  **Restore** brings it back. A topic whose name you want again for something
  else can be restored or left retired, in which case a new topic gets a new
  id.
- **History** lists every revision. Whoever wrote a revision, or an
  administrator, can remove it from the history (for text that should never
  have been saved); the current revision cannot be removed.

Limits: at most 200 active topics, and at most 30 new topics or definition
changes per person per hour, because each one is compared with the whole
archive. Counts on the tab ("On 4 meetings · 2 to review") are over the
meetings you can read. **Very common** marks a topic suggested or confirmed on
most of them: its definition is probably too general.

Typing a topic's name in the tag picker uses the topic's tag, with its
colour, rather than starting a second tag with the same name. Renaming,
recolouring or merging a tag in the Tags tab updates its topic too; merging a
topic into another tag retires it into that tag, which takes its definition if
it has none, and keeps the rejections people made.

## Reviewing suggestions

On a meeting's page, after its tags, a **Suggested** group shows the topics
Cassini suggests for it, with a dashed outline. Opening one shows:

- the topic's definition;
- why it was suggested, in words ("Discussed for about 3 minutes across 2
  passages", or "One short, focused discussion");
- the passages it rests on, each with a transcript excerpt and a timestamp.
  Select a time to open the transcript, scroll to the words, and seek the player. While it is open, those passages are
  underlined with dots in the transcript;
- "Suggested from the transcript. Not saved to the recording until someone
  confirms it.", the preview line, and, until the meeting's language has been
  validated, "Suggestions have not been checked for this meeting's language."

**Confirm meeting** writes the topic into the recording as an ordinary tag on the
whole meeting, credited to you, exactly as if you had added it yourself. Where
the recording already has a tag with the same name, that tag is used, so the
meeting never shows two chips with one name. **Not this meeting** records a
rejection: the topic is never suggested for that meeting again, whatever
changes later (a rerun, a new model, a new definition). Both can be undone
from the message that follows, and a rejection can be **reopened** later from
"Decided for this meeting".

To tag specific moments, turn on **Choose passages to tag**. All passages start
selected. Uncheck any exceptions, then choose **Tag N passages**. Cassini saves
one time-range mark for each selected passage. The selection survives opening
a timestamp and returning to that topic. **Undo** takes back the whole group.

A meeting whose audio changed after it was tagged must have its old tags
sorted out before a topic can be confirmed; rejecting still works.

Scores are never shown, only the rule in words and the number of supporting
words. Suggestions are not in the recording, its copies, search or the public
viewer until someone confirms them.

## New topics

**Manage tags → New topics** lists themes that keep coming up in a room's
meetings and no topic covers: passages of at least 40 words, from meetings of
the last 90 days, that match no topic and are close in meaning to each other,
on at least three meetings on three different days. At most 12 per room. Each
card shows a draft name and a few words, taken from those meetings' own
transcripts, and quotes from them.

- A proposal is shown only to someone who can read **every** meeting it draws
  on, because its draft name and words come from all of them. What remains is
  an absence signal, weaker than search's: a passage you can read may be
  missing from a theme because a meeting you cannot read pulled the theme
  elsewhere.
- Speakers' names never become a draft name: the vectors file keeps a hash of
  each word of each speaker's name, never the name, and naming leaves those
  words out.
- Themes that are mostly greetings and wrap-ups, or that come up in most of a
  room's meetings, are listed last and folded.
- **Create topic** asks for a name and a definition written by you; the draft
  stays beside the fields. You can reuse a keyword directly. If you reuse two
  or more distinct draft terms, confirm the wording for the shared library. The new topic's suggestions are then reviewed like any
  other; nothing is confirmed automatically.
- **Link to topic** says the theme is an existing topic, and checks that topic
  again on these meetings. If you edit its definition, the same confirmation
  applies to newly added draft terms.
- **Dismiss** keeps the theme from being proposed again, even after a model
  change; **Restore** undoes it.

Rooms are looked at again at most every six hours after a new meeting, every
room once a night, and only while nobody is recording. When a meeting is
deleted, its proposals disappear until they are rebuilt from the meetings
that remain; one left with fewer than three meetings is dropped.

## Switching it on

Unlock them first: see [Unannounced preview](#unannounced-preview).

1. In **Settings**, download the **Topic suggestions** model (289 MB, 319 MB on
   disk, Apache 2.0). Cassini checks it on this server's CPU after the
   download. Offline hosts can use `cassini models pack` and `cassini models
   import`.
2. Turn on **Suggest topics after each meeting**. The switch stays disabled
   until the model's check passes. The preview line above it says what to
   expect.
3. Optionally, **Check past meetings**, with a start date if you want only the
   recent ones. The first batch defaults to up to 10 meetings. Repeat to check another batch, or select **All matching meetings**. Switching suggestions on does not do this by itself, because it
   costs about 10 s of CPU per meeting on a host shared with Nextcloud and Talk.

From then on, every published meeting is read once. A rerun with the same
transcript is not read again, and adding marks never makes a meeting count as
changed.

## What runs, and when

- **One meeting at a time, after recordings.** A recording that starts stops
  the reading at once; the meeting goes back to the queue with nothing lost.
  A past meeting does not start while a build is queued; one already running
  finishes first.
- **Memory.** A reading needs about 1.5 GB free on top of the build headroom.
  When it is not free, the meeting waits five minutes and tries again.
- **The inference lock.** Transcription, model checks and voice separation take
  the same lock. A reading waits for it as long as it takes; that wait is not
  a failure. Once it holds the lock, a reading has 10 minutes.
- **Threads.** 4 by default, or fewer on a smaller host. `CASSINI_TOPICS_THREADS`
  or the `threads` setting choose 1 to 16; it changes only the speed.

A meeting that fails is tried again after 1 minute, doubling up to 6 hours. After
5 failures it is **blocked**, and Settings lists it with the error and a
**Retry** button. A meeting with no transcript, an empty one, or one whose bytes
do not match their checksum is recorded as **could not be checked**, with the
reason. It never counts as a meeting with no topics. A recording published in
one of the format drafts before version 1 is read from its job's own bundle,
as search does; when retention has removed the bundle, it is recorded as
**published in an older file format**.

`cassini-operator backfill-topics [--since YYYY-MM-DD] [--limit N]` queues past
meetings from a shell, like the Settings button. It only queues; the running
operator does the work.

## Topics that tune themselves

Custom definitions use the following threshold fitting. The unedited starter definitions use their speech cues and fixed thresholds.

Every confirm and reject is kept with the scores that led to the suggestion.
Once a topic has at least 20 reviewed suggestions on its current definition, 5
of them rejected, Cassini tries a stricter bar for that topic alone.
Tags people added by hand do not count: they say nothing about the meetings
nobody tagged. It
keeps the new bar only if it decides those meetings better than the shared
one when each meeting is left out of its own fit; otherwise the topic stays on
the shared bar. A changed bar rescores the topic from stored vectors, without
reading any meeting again. Editing the definition drops the fitted bar until
the new definition has its own 20 decisions.

`cassini-operator topics-export [--out FILE]` writes every decision with its
scores, as JSON lines, for analysis on the server: meeting file names, topic
ids, scores and detected languages, but no transcript text, topic names,
definitions or user ids, and nothing from deleted meetings. No page in Cassini
shows these numbers, for the reason in [What Settings shows](#what-settings-shows).

## What is stored

| Where | What | Disposable? |
|---|---|---|
| `topics.sqlite3`, beside the operator database | For each checked meeting: passage times, word counts, starter cue flags and vectors. No text, titles, rooms or user ids. About 280 KiB per meeting. | Yes. If it is deleted, Cassini reads every meeting again. |
| `annotations.sqlite3` | The topic library: names, definitions, colours and every revision with who made it (shown to administrators only, in the topic suggestions status). |  No. |
| `annotations.sqlite3` | The work queue: which meetings were checked, when, why one could not be, and which model read it. The vectors of the built-in control texts. | No: back it up with the rest of the annotations database. |

Settings shows the size of `topics.sqlite3` in the status.

**Upgrading to this version is one-way.** It moves the annotations database to
schema 9, which an older Cassini refuses to open, and that takes tagging down.
Back up `annotations.sqlite3` before upgrading.

## What Settings shows

Settings shows counts of meetings by work state, never what was suggested: an
administrator sees no more meetings than anyone else, and a count of
suggestions across the archive would say something about meetings they cannot
read.

- **Checked**, **waiting**, **could not be checked** (with the reason) and
  **blocked** meetings.
- Whether meetings from before the switch was turned on are included.
- **Paused** when the model is missing, or its check failed. A check that
  fails takes readiness away; a check that only waited for memory or the lock
  leaves it as it was. Cassini checks the model again after every restart while
  suggestions are on.

## Changing models

A new model, or a change to how transcripts are cut or embedded, makes the
stored vectors stale. Cassini queues every checked meeting to be read again,
after new recordings, and never compares vectors from two models.

## When a meeting is deleted

Retention deletes a retired meeting's vectors and every topic row derived from
it, in both databases.

## Configuration

| Variable | Meaning |
|---|---|
| `CASSINI_TOPICS_THREADS` | CPU threads the topic suggestions model uses (default `min(4, CPUs)`, clamped to 1–16); changes only the speed, never a vector |

It is not declared in the app's deploy options while topic suggestions are an
unannounced preview, so AppAPI does not pass it to the container; it applies
where the operator's environment is set directly (a development or compose
stack). The `threads` setting does the same from the API.

## API

These are part of the [operator API](./reference/api.md); job paths there are
root-mounted, and in the installed ExApp the settings routes take the
`/operator` prefix.

### Settings

```http
GET  /settings/topics
PUT  /settings/topics            {"enabled": true, "threads": 0}
POST /settings/topics/backfill   {"since": "2026-06-01", "limit": 10}
POST /settings/topics/retry      {"meetings": ["<name>.opus"]}
```

ADMIN. While the preview is locked, `GET` answers 404 and every other call
409. Unlocked, `GET` returns the switch and content-free work status:
`{enabled, threads, available, ready, reason?, modelRevision, scorerVersion,
enabledAt, backfillSince, counts, unavailable, oldestWaitingSeconds, blocked,
vectorsBytes, worker}`. `counts` are meetings by work state (`queued`,
`running`, `done`, `unavailable`, `blocked`), `unavailable` the meetings that
could not be checked by reason. It never carries suggestion or verdict counts.

`PUT` answers 409 when it would switch suggestions on before the topic
suggestions model is installed and its check passed. `threads` is 0 for the
default (4, or fewer on a smaller host) or 1 to 16. `backfill` queues every
archived meeting not checked yet, optionally only those recorded on or after
`since`, and answers `{queued, estimateSeconds}`; it needs suggestions on.
`retry` queues blocked meetings again, the named ones or all.

### Topic library

```http
GET  annotations/topics
POST annotations/topics/library                         {requestId, label, definition, color?, icon?, fromTagId?, separate?}
POST annotations/topics/library/<tagId>                 {requestId, expectRevision, label?, definition?, color?, icon?, status?}
GET  annotations/topics/library/<tagId>/history
POST annotations/topics/library/<tagId>/history/<rev>   {requestId, action: "redact"}
GET  annotations/topics/library/<tagId>/rooms
```

USER, beside the tag routes. While the preview is locked they answer as
when suggestions are switched off. They are answered over the caller's visible meetings:
404 when they can read none, 502 when that cannot be worked out. `GET` answers
`{enabled:false}` while topic suggestions are off, and every `POST` 409
`disabled`. Responses carry no user ids. Refusals carry an `error` code:
`label-taken` and `topic-retired` (both with the `tagId` that holds the label),
`revision-conflict`, `rate-limited` (429), `library-full`, `current-revision`,
`not-allowed` (403). A `requestId` reused with the same body replays the first
answer.

### Topic review

```http
GET  annotations/topics/meetings/<meetingId>
POST annotations/topics/meetings/<meetingId>/<tagId>   {requestId, decision: "confirm" | "confirm-passages" | "reject" | "undo" | "reopen", passages?: [{startMs, endMs}]}
GET  annotations/topics/coverage[?room=<roomId>]
GET  annotations/topics/review[?tag=&room=&cursor=&limit=]
POST annotations/topics/review/batch                    {requestId, tagId, meetingIds[≤100], decision: "confirm" | "reject"}
GET  annotations/topics/proposals[?room=<roomId>]
POST annotations/topics/matches                         {definition, tagId?, page?} → {checked, available, matched, matches, closest, page, pageSize}
POST annotations/topics/proposals/<id>                  {requestId, action: "approve" | "link" | "dismiss" | "restore", label?, definition?, color?, tagId?, confirmTerms?}
```

USER. The meeting must be one the caller can read now (404 otherwise). `GET`
answers `{enabled, state, reason?, language, validatedLanguage, confirmable,
blockedReason?, suggestions:[{tagId, label, definition, color, icon, rule,
supportWords, evidence:[{startMs, endMs, wordCount, counted}]}],
decided:[{tagId, label, verdict, source, by, at}]}`; no score is served. A
confirm writes a whole-meeting mark credited to the caller and the verdict in
one transaction, and answers `{verdict, annotations}` with the meeting's new
annotations; a retry with the same `requestId` replays the first answer.
For `confirm-passages`, provide 1–200 distinct ranges from the current suggestion.
The server writes the selected time-range marks and the decision atomically.
A stale range returns `evidence-changed`; Undo reverses the group.
Refusals: `marks-unresolved`, `not-pending`, `already-decided`, `confirmed`
(reopen of a confirm: remove the tag instead), `topic-retired`. Coverage
counts the caller's visible meetings: `{visible, checked, waiting, notChecked,
unavailable:{reason:n}, blocked, checkedSince, unvalidatedLanguage,
unknownLanguage}`.

The review queue pages pending suggestions over the caller's visible meetings
(at most 50 a page): `{groups:[{tagId, label, color, icon, total,
items:[{meetingId, title, date, room, rule, supportWords, quote?, quoteStartMs?}]}], next,
total, byMeeting, coverage}`. A quote comes from the search index, for a
meeting the caller can read. A batch decides each named meeting as a single
decision would and answers `{results:[{meetingId, status, error?}]}`, where
status is `confirmed`, `rejected`, `not-found` or `error`.

Proposals are listed only when every meeting they draw on is in the caller's
visible set: `{proposals:[{id, roomId, room, state, draftName, hints,
flags:{edges, routine}, nearest?, meetings, days, evidence:[{meetingId, title,
date, startMs, endMs, quote}]}]}`. `approve` needs a `label` and `definition`
and answers 409 `terms-from-meetings` when they reuse two or more distinct
draft terms unless `confirmTerms` is set; it creates the topic with origin `proposal`. `link`
needs an active topic's `tagId`.
