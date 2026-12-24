# Topic suggestions

Zirmeto can read each meeting's transcript and suggest which of your topics it
was about. A person confirms or rejects every suggestion; only a confirm writes
a tag into the recording. This page is for the administrator who runs it. The
design is in [proposals/automatic-tagging](./proposals/automatic-tagging/README.md).

> **Status: preview.** Topics are suggested on the meeting page and in a
> review queue, and recurring subjects no topic covers are proposed as new
> topics. Each of these, and the Settings card, is marked **Preview** and
> carries the line "Topic suggestions are a preview. They can be wrong or miss
> topics, and have been tested on English meetings only." (on the meeting page,
> in each suggestion's details). On English meetings, measured against
> labelled meetings, about 3 suggestions in 4 for the topics people describe
> are right, and about 3 in 5 of the topics a meeting is about are found
> ([evaluation](./proposals/automatic-tagging/evaluation.md), Gate 2). The
> built-in [starter topics](#starter-topics) follow another rule and were
> measured on their own. It stays a preview because:
>
> - the labels came from model labellers, not people, so nobody has yet
>   checked what those numbers are worth;
> - English is the only validated language. Suggestions on meetings in other
>   languages say that their language is not validated;
> - it has run only on amd64 servers, on the CPU. arm64 and the CUDA image are
>   not tested.
>
> The words of the topic screens are in the app's translation dictionaries,
> in English only for now. Readers in other languages see them in English
> until they are translated.

## Unannounced preview

Topic suggestions ship in every release but are locked, and not announced:
until someone unlocks them on a server, Settings shows no card and no model
for them, the meeting page, **Needs review** and Manage tags show nothing, and
no meeting is read. They are being tried on the maintainer's own server first,
and nothing in the release notes, the docs index, the privacy page, the app's
deploy options or `zirmeto-operator --help` mentions them.

To unlock them, from a shell on the Docker host:

```bash
docker exec nc_app_zirmeto zirmeto-operator topics-preview on
```

Then, in **Settings**, download the **Topic suggestions** model and switch
suggestions on, as in [Switching it on](#switching-it-on). The running
operator notices the change at its next request; no restart is needed.

To lock them again:

```bash
docker exec nc_app_zirmeto zirmeto-operator topics-preview off
```

Locked, they behave as if switched off: nothing is read, queued or suggested,
and Settings hides them. Everything they stored is kept, and so is the
Settings switch, so `topics-preview on` brings them back as they were. The
one exception is the topic data of a meeting deleted meanwhile: Zirmeto
removes it within the hour, as when suggestions are on.
`zirmeto-operator topics-preview status` says whether they are locked and
whether the Settings switch is on. `backfill-topics` refuses while they are
locked. A locked install still has an empty `topics.sqlite3` beside the
operator database, and an idle worker that reads the lock every 30 seconds.
On a server that stored topic data before it was locked, that worker also
lists the recordings folder once an hour, to remove the topic data of
deleted meetings.

## Words used on this page

- **Topic**: a tag with a written definition, described by the people who tag
  meetings, or installed by Zirmeto as a starter.
- **Passage**: a stretch of 25 to 120 words of one transcript, cut at sentence
  ends, pauses and speaker changes. Each passage gets one vector.
- **Vector** (embedding): 768 numbers that place a text by meaning, so similar
  subjects end up close together.

## Reviewing many meetings

**Needs review** in the rooms list opens the queue: every suggestion waiting
on the meetings you can read (in the selected room, when one is), grouped by
topic, each with a short quote. With a room selected, the count on the rail is
that room's; an empty room offers **Show all rooms**. Select a timestamp to
open the quoted passage; closing that meeting brings you back to the queue.

Confirm or reject one meeting at a time (**Not this meeting**), or use
**Select all shown meetings**, uncheck any exceptions, and choose **Confirm
selected** or **Not these meetings** (up to 100 meetings). Each meeting is
decided exactly as it would be on its own page. A status line reports each
decision, with **Undo** (per meeting, also for a batch). After Undo the list
reads the meeting again and puts the row back only if the topic is still
suggested; when a changed definition or transcript withdrew it, the status line
says it is not suggested now. From the keyboard,
the arrows move between meetings, Space selects, C confirms and R says "not
this meeting". C and R do nothing while the key is held down.

The queue opens with the preview line, then one line of coverage, for
example "Checked 112 of the 130 meetings you can see · 12 meetings waiting ·
6 meetings could not be checked (no transcript) · 9 meetings in languages not
yet validated", and its limits: a missing suggestion does not mean the topic
was absent. A meeting whose check failed is counted under "could not be
checked (checking failed)". List rows
carry a dashed "2 suggested" badge. Tag filters and search never match a
suggestion. Like search, the queue lists the meetings your current shares let
you read; opening or deciding one checks your access to that recording again.

## Starter topics

When suggestions are unlocked and switched on in Settings, Zirmeto adds nine
editable topics to the library. Servers already trying the preview get them
too: a server that has the first six receives the three newer ones. They
install once the first build of the tag index ends, within about 30 seconds.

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
missed. On recordings kept apart from choosing the cues, about 9 in 10
suggestions were right; on a later sample of fresh matches, about 7 in 10
(Action items, the widest, about 6 in 10). A starter found well under half of
what a reader would mark. Action items gives about two passages per meeting.
Open **Needs review**, choose a timestamp, then use **Choose passages to tag**
to keep the moments you want.

The cues were chosen on labelled passages from one organisation's English
meetings ([evaluation](./proposals/automatic-tagging/evaluation.md), "Starter
topics, second round"). Blockers, Kudos, Introductions and Recap were measured
and left out. On meetings in other languages starters seldom fire; a team that
does not meet in English can retire them.

An existing topic with the same name takes precedence, and a starter is never
added twice. When recordings already carry a tag with a starter's name, the
starter takes that tag (the one on the most recordings) instead of making a
second one. You can retire a starter or edit its definition. An edited
definition uses the regular topic scorer. Restarting or switching the preview
back on preserves those choices. In **Manage tags → Topics** a starter still on
Zirmeto's wording carries a **Built-in** badge, and its editor says where in
the meeting it looks. Changing the definition shows a warning before you save:
the topic then loses its cues and is matched like a topic you described. The
topic's **History** can bring the built-in wording back.

A starter nobody edited follows Zirmeto's wording: when an update rewords it,
the history shows that revision as "reworded by Zirmeto". This also applies
to a retired starter, which stays retired. New cues apply after each meeting
is read again, which the update starts by itself.

## Describing topics

Once an administrator enables suggestions, any signed-in reader with access to
at least one meeting can create and edit definitions in **Manage tags → Topics**.
The library includes topics that have yet to match a recording. Applying a
manual or suggested tag to a recording requires read access to that recording.

- **New topic**: choose an editable example or start with a name and a definition of up to 1,000 characters, written in
  your own words as you would explain the subject to a new colleague. People who can tag meetings can see the name and definition.
- **Passage preview**, below **Save** and **Cancel**, checks the definition
  you type against up to your 60 most recent checked meetings. It shows the
  number of matching passages, up to three matching excerpts, and up to three
  **Possible missed matches**. Zirmeto picks these last examples from the
  passages it would skip, choosing the ones most similar in meaning to your
  definition. Choose **Browse all matches** to see all matching passages in
  pages of 20, ordered by match strength. Each passage reads "Title · 30 Nov
  2026 · at 0:10", with the meeting's day in your language and time zone.
  Click a timestamp to open the transcript in another tab and keep editing.
  While a changed definition is compared, the last passages stay. The preview
  includes previously reviewed passages. It saves no topics, suggestions or
  tags.
- A new definition needs the model once. While a meeting is recorded or
  transcribed, or while Zirmeto prepares the topics, the preview says so and
  starts by itself when it can. Each person can have about 30 new
  definitions compared in a row, then one more every 5 seconds. After too
  many, the preview says so and starts again by itself once the server's
  wait is over. When the server cannot run the preview at all, it says "The
  passage preview is not available on this server right now."
- **Write the definition in the language the meetings are held in.** A
  definition in another language matches less: on our two Italian meetings,
  English definitions found 3 of the 7 labelled topics.
- **Describe as topic…** on an existing tag keeps that tag, so meetings that
  already carry it count as the topic's. The topic takes the tag's own name.
  When the tag is on meetings from only one room you can read, the editor
  warns that describing it shows its name to everyone.
- **Edit** changes the name, colour or definition. A new name is also written
  into your own meetings, as a rename in the Tags tab is; meetings you cannot
  read keep the old name. If the rename of your meetings did not start, the
  topic is saved and the editor says that your meetings still show the old
  name or colour. A new definition is compared with every checked
  meeting again, from the stored vectors, without reading the meetings again.
- **Retire** stops suggestions for the topic; its tags stay on meetings, and
  **Restore** brings it back. When you create a topic under a retired topic's
  name, Zirmeto offers to restore it or to make a separate topic with a new
  id.
- **History** shows the newest 100 revisions, newest first; **Show earlier
  revisions** reads the rest. Whoever wrote a revision, or an administrator,
  can remove it from the history (for text that should never have been
  saved). Zirmeto asks first, because this cannot be undone. The current
  revision cannot be removed.

Limits: at most 200 active topics. Each person can make at most 30 new
topics, definition changes, restores or retirements per hour, because each one
is compared with the whole archive, and at most 120 library changes of any
kind per hour (a new name or colour included, also from the Tags tab).
Starters that Zirmeto installs do not count. Counts on the tab ("On 4 meetings
· 2 to review") are over the meetings you can read. Each topic row can carry
badges; select one to see what it means:

- **Very common**: the topic is suggested or confirmed on most of the meetings
  you can read, so its definition is probably too general.
- **Built-in**: a starter still on Zirmeto's wording.
- **Preparing**: Zirmeto has not read the definition yet. The topic is
  suggested once it has.
- **Too long**: the definition is longer than the model can read (512
  tokens), so the topic is not suggested until it is shortened. Its editor
  says so beside the definition. A definition within the 1,000 characters
  can still be too long in Chinese, Japanese or Korean.

Typing a topic's name in the tag picker uses the topic's tag, with its
colour, rather than starting a second tag with the same name. Renaming,
recolouring or merging a tag in the Tags tab updates its topic too. If the
rename of your recordings cannot start, the topic keeps its old name. Merging
a topic into another tag retires it into that tag. The target takes its
definition if it has none (a starter stays a starter there), unless a retired
topic already has the target's name. The rejections you made are copied to
the target, as yours. A retired topic's tag merges as a plain tag.

## Reviewing suggestions

On a meeting's page, after its tags, a **Suggested** group shows the topics
Zirmeto suggests for it, with a dashed outline. After ten, the rest are behind
**Show N more**. Opening one shows:

- the topic's definition, cut to four lines with **Show the whole definition**
  when it is long;
- why it was suggested, in words: "Discussed for about 3 minutes across 2
  passages" or "One short, focused discussion" for a described topic, "One
  matching passage" or "3 matching passages" for a starter. For a described
  topic the line can end ", and mentioned briefly in 2 more passages": those
  passages did not count towards the suggestion;
- the passages it rests on, each with a transcript excerpt and a timestamp.
  A passage that did not count is marked **Brief mention**.
  Select a time to open the transcript, scroll to the words, and seek the
  player. Those passages are underlined with dots in the transcript until you
  press Escape, open another suggestion, decide on that topic or leave the
  meeting;
- "Suggested from the transcript. Not saved to the recording until someone
  confirms it.", the preview line, and, until the meeting's language has been
  validated, "Suggestions have not been validated for this meeting's
  language."

**Confirm** writes the topic into the recording as an ordinary tag on the
whole meeting, credited to you, exactly as if you had added it yourself. The
message after it reads "Confirmed “X”.". Where the recording already has a
tag with the same name, that tag is used, so the meeting never shows two chips
with one name. **Not this meeting** records a rejection: the topic is never
suggested for that meeting again, whatever changes later (a rerun, a new
model, a new definition). Both can be undone from the message that follows.
The message stays while the pointer is over it or the focus is in it.
Escape closes only the popover.

"Decided for this meeting" lists the topics decided there. A topic confirmed
in review offers **Undo**, which takes the tag back. A rejection offers
**Reopen**. A topic tagged by hand shows "already tagged" and "Remove the tag
to reopen" until the tag is off the meeting; then it offers **Reopen**. A
suggestion that comes back after Undo or Reopen is scored again: if the
definition or the transcript changed in between, it may not come back.

To tag specific moments, turn on **Choose passages to tag**. All passages start
selected. Uncheck any exceptions, then choose **Tag N passages**. Zirmeto saves
one time-range mark for each selected passage. The selection survives opening
a timestamp and returning to that topic. **Undo** takes back the whole group.

If a refresh of the suggestions fails, the last ones stay, with "Suggestions
could not be refreshed. Retry". A decision that fails is reported inside the
popover.

A meeting with no suggestions to review says why when it is waiting, not
checked yet, or could not be checked (with the reason). A meeting that is
**blocked** in Settings reads "this meeting could not be checked (checking
it failed). An administrator can retry it."

A meeting whose audio changed after it was tagged must have its old tags
sorted out before a topic can be confirmed; rejecting still works.

Scores are never shown, only the rule in words and the number of supporting
words. Suggestions are not in the recording, its copies, search or the public
viewer until someone confirms them.

## Proposed topics

**Manage tags → Proposed topics** lists subjects that keep coming up in a
room's meetings and no topic covers: passages of at least 40 words, from
meetings of the last 90 days, that match no topic and are close in meaning to
each other, on at least three meetings on three different days. At most 12
per room. Each card shows a proposed name and a few words, taken from those
meetings' own transcripts, and quotes from them. Titles of quoted meetings
open in a new tab, so a name and definition you are typing stay.

- A proposed topic is shown only to someone who can read **every** meeting it
  draws on, because its proposed name and words come from all of them. What
  remains is an absence signal, weaker than search's: a passage you can read
  may be missing from a proposed topic because a meeting you cannot read
  pulled it elsewhere.
- Proposed names leave out the words of the names of the room's speakers, as
  their speaker labels spell them. The vectors file keeps a keyed hash of each
  of those words, never the words. Another spelling of a name, or the name of
  someone who never speaks in the room, can still appear.
- Proposed topics that are mostly greetings and wrap-ups, or that come up in
  most of a room's meetings, are listed last and folded.
- **Create topic** asks for a name and a definition written by you; the
  proposed name stays beside the fields. You can reuse one of its words
  directly. If you reuse two or more, the form shows which words, from which
  room, and that everyone who can tag will see them; the button then reads
  **Create topic anyway**. The new topic's suggestions are then reviewed like
  any other; nothing is confirmed automatically. When a retired topic has the
  name you typed, the form offers **Create a separate topic** beside the
  advice to restore it in the Topics tab.
- **Link to topic** says the proposed topic is an existing topic. Nothing is
  scored again until you sharpen that topic's definition, which rescores it.
  The same question about reused words applies to that edit (**Save
  definition anyway**).
- **Dismiss** keeps the proposed topic from being proposed again, even after
  a model change. **Restore** undoes a Dismiss or a Link. A Create is undone
  by retiring the new topic.
- Linked proposed topics are listed last, folded under **Linked**, each with
  the name of its topic and **Restore**, which takes back the link.

Rooms are looked at again at most every six hours after a new meeting, every
room once a night, and only while nobody is recording. A change to the
library also brings this forward: creating, redefining, restoring, retiring
or merging a topic marks every room that holds an open proposed topic, or
one waiting to be rebuilt, so the room is looked at again within six hours.
The mark stays until a pass has seen the change, including the new
definition's vector. A definition that cannot be read by the model therefore
keeps those rooms on the six-hour cycle. A room whose pass
fails is tried again six hours later. When a meeting is deleted, its proposed
topics disappear until they are rebuilt from the meetings that remain; one
left with fewer than three meetings is dropped, and deleted after 90 days.

## Switching it on

Unlock them first: see [Unannounced preview](#unannounced-preview).

1. In **Settings**, download the **Topic suggestions** model (289 MB, 319 MB on
   disk, Apache 2.0). Zirmeto checks it on this server's CPU after the
   download. Offline hosts can use `zirmeto-nc models pack` and `zirmeto-nc models
   import`.
2. Turn on **Suggest topics after each meeting**. The switch stays disabled
   until the model's check passes. The preview line above it says what to
   expect. Switching it on installs the [starter topics](#starter-topics).
3. Optionally, **Check past meetings**. To include only recent meetings,
   fill in **Recorded on or after**. **How many** chooses **The 10 most
   recent meetings not checked yet** (the default) or **All matching
   meetings**. Repeat to check another batch: each batch takes the 10 most
   recent meetings not checked yet, so each repeat goes further back in
   time. Switching suggestions on does not do this by itself: each
   meeting keeps up to 4 CPU threads busy for several seconds (about 25
   CPU-seconds for a 30-minute meeting) on a host shared with Nextcloud and
   Talk.

From then on, every published meeting is read once. A rerun with the same
transcript is not read again, and adding marks never makes a meeting count as
changed. Meetings published while suggestions were off or locked are queued
as past meetings when suggestions come back.

## What runs, and when

- **One meeting at a time, after recordings.** Reading meetings, comparing
  definitions, rescoring, proposing topics and the passage preview all wait
  for recordings and give way to them, whatever `CASSINI_PROCESSING_POLICY`
  says, the default `concurrent` included. A recording that starts stops the reading at once, and a scoring at
  the next topic or, during the last topic, before its results are saved; the meeting goes back to the queue with nothing lost. A past meeting does not start while a
  build is queued; one already running finishes first.
- **Memory.** A reading needs about 1.5 GB free on top of the build headroom.
  When it is not free, the meeting waits five minutes and tries again.
- **The inference lock.** Transcription, model checks and voice separation take
  the same lock. A reading waits for it as long as it takes; that wait is not
  a failure. Once it holds the lock, a reading has 10 minutes.
- **Threads.** Up to 4, within the CPU Zirmeto leaves free for Nextcloud and
  Talk. `CASSINI_TOPICS_THREADS` or the `threads` setting choose 1 to 16; it
  changes only the speed.
- **When Nextcloud or the model does not answer.** If the archive does not
  answer, the model stops loading, or the definitions cannot be compared, the
  whole worker waits: 1 minute, doubling up to 15. No meeting uses an attempt
  meanwhile. **Retry** or a change in Settings ends the wait.
- **After a crash.** Work directories the worker left behind (`topics-*` and
  `topics-texts-*` under the work root) are removed at the next start.

A meeting that fails is tried again after 1 minute, doubling up to 6 hours. After
5 failures it is **blocked**, and Settings lists it with the error and a
**Retry** button. Zirmeto also tries a blocked meeting again by itself, at
the first hourly check a day after it was blocked. A meeting blocked because
the model gave a faulty result is tried again once the model is replaced.
A meeting is recorded as **could not be checked**, with the
reason, when it has no transcript (also a meeting file that lacks its words
transcript), an empty one, or bytes that do not match their checksum (also a
meeting file whose transcript has no audio beside it, or that lacks a
transcript its manifest names). It never counts as a meeting with no topics. A
recording published in one of the format drafts before version 1 is read from
its job's own bundle, as search does; when retention has removed the bundle,
it is recorded as **published in an older file format**.

`zirmeto-operator backfill-topics [--since YYYY-MM-DD] [--limit N]` queues past
meetings from a shell, the most recent first. Without `--limit` it queues all
of them; the Settings button defaults to 10. It only queues; the running
operator does the work. It refuses, and queues nothing, while suggestions are
locked, switched off in Settings, or when the settings cannot be read. It is
safe to run while the operator serves: it writes in batches of 200 meetings.
Each batch can make one write the operator is in the middle of fail; if that
write is a person's action, such as a confirm, they get an error and can try
again.

## Topics that tune themselves

Described topics use the following threshold fitting. The unedited starter
definitions use their speech cues and fixed thresholds.

Every confirm and reject is kept with the scores that led to the suggestion.
Once a topic has at least 20 reviewed suggestions on its current definition, 5
of them rejected, Zirmeto tries a stricter bar for that topic alone.
Tags people added by hand do not count: they say nothing about the meetings
nobody tagged. It keeps the new bar only if, with each meeting left out of its
own fit, it decides those meetings clearly better than the shared bar, than
suggesting every meeting and than suggesting none, and still suggests at least
4 in 5 of the meetings people confirmed. Otherwise the topic stays on the
shared bar. A kept bar stays until it stops doing better or another bar is
clearly better, so it does not change with every decision. A changed bar
rescores the topic from stored vectors, without reading any meeting again.
Editing the definition drops the fitted bar until the new definition has its
own 20 decisions.

`zirmeto-operator topics-export [--out FILE]` writes every decision with its
scores, as JSON lines, for analysis on the server: meeting file names, topic
ids, scores and detected languages, but no transcript text, topic names,
definitions or user ids, and nothing from deleted meetings. No page in Zirmeto
shows these numbers, for the reason in [What Settings shows](#what-settings-shows).

## What is stored

| Where | What | Disposable? |
|---|---|---|
| `topics.sqlite3`, beside the operator database | For each checked meeting: passage times, word counts, starter cue flags and vectors, the detected language, and a keyed hash (HMAC-SHA256) of each word of the speakers' names. No text, titles, rooms or user ids. About 280 KiB per meeting. | Yes. If it is deleted, Zirmeto reads every meeting again. |
| `annotations.sqlite3` | The topic library: names, definitions, colours and every revision with who made it. | No. |
| `annotations.sqlite3` | Review decisions: which topic was confirmed or rejected on which meeting, by whom and when, with the scores behind the suggestion. The answers to review requests, kept 7 days so that a repeated request gets the same answer. | No. |
| `annotations.sqlite3` | Suggestions: which topic was suggested on which meeting, by which rule, with the number of supporting words, the scores and the time ranges of its passages. A suggestion stays, marked decided or withdrawn, after it is decided or no longer holds; its passage times are replaced when the meeting is scored again. | No. |
| `annotations.sqlite3` | Tag links: when a confirm adds the topic to a recording that already has a tag of that name under another id, the pair of tag ids. No meeting names. | No. |
| `annotations.sqlite3` | Proposed topics: the time ranges of their passages, their average vector, and a proposed name and a few words taken from their meetings' transcripts. | No, but rebuilt from the meetings. |
| `annotations.sqlite3` | The work queue: which meetings were checked, when, why one could not be, and which model read it. The vectors of the definitions and of the built-in control texts. The key of the speaker-name hashes. | No: back it up with the rest of the annotations database. |

Settings shows the size of `topics.sqlite3`. At start, a `topics.sqlite3` that
is damaged or is not a database is replaced, and every checked meeting is read
again. A file that cannot be reached is kept, and Settings says that the
vectors file could not be opened.

The operator log, and so the support bundle, records that a meeting was read
(its passage count and how long it took) and when a topic's bar moved. It
records no suggestion or decision counts. A definition too long for the model
is logged with its topic's name.

**Upgrading to this version is one-way.** It moves the annotations database to
schema 9 on every install, locked or not. An older Zirmeto refuses to open it,
and then tagging, deleting a meeting from Zirmeto and retention expiry all
stop. Zirmeto 0.4.x does not start at all after this upgrade, because the job
database moves forward too. Back up `annotations.sqlite3` before upgrading;
the release notes give the commands. This version also cuts transcripts with a new rule (starter cue
flags), so on a server that already tried the preview, every checked meeting
is read again after the upgrade, after new recordings.

## What Settings shows

Settings shows counts of meetings by work state, never what was suggested: an
administrator sees no more meetings than anyone else, and a count of
suggestions across the archive would say something about meetings they cannot
read.

- One line of counts: **checked**, **waiting** and **could not be checked**
  meetings, with the reasons. Blocked meetings are counted there too, with
  the reason "checking failed". The word **blocked** appears only in the
  line above **Retry**, whose list names five blocked meetings with their
  errors and counts the rest.
- Whether meetings from before the switch was turned on are included.
- An estimate of the CPU time checking a meeting takes, and how much storage
  topic suggestions use ("Topic suggestions use N MiB of this server's
  storage"). The card says about 25 seconds per meeting: what a 30-minute
  meeting takes at 4 threads (see [Switching it on](#switching-it-on)).
  Longer meetings take more.
- **Paused** when the model is missing, when its check failed, or when this
  server's Zirmeto build cannot run the model. In the last case the card
  offers no download and says that only the amd64 build can run it. A check
  that fails takes readiness away; a check that only waited for memory or the
  lock leaves it as it was. Zirmeto checks the model again after every restart
  while suggestions are on, once memory and the build queue are free; until
  then it tries every 5 minutes, and the model stays Ready.
- **Paused** also while the whole worker waits because Nextcloud does not
  answer for the recordings folder, or the model cannot read the topic
  definitions. The card says that Zirmeto tries again by itself within 15
  minutes and that no meeting counts as failed meanwhile.
- The problems the worker reports while it goes on checking meetings: a
  failing bar fit, a failing rescore, and definitions too long for the
  model. Each stays until it is fixed; the too-long problem names only the
  definitions that are too long now.

The status route (see [API](#api)) also carries the last 50 library edits with
their authors' user ids. The card does not show them.

## Changing models

A new model, or a change to how transcripts are cut or embedded, makes the
stored vectors stale. Zirmeto queues every checked meeting to be read again,
after new recordings, and never compares vectors from two models.

## When a meeting is deleted

Deleting a meeting in Zirmeto, and retention, delete its vectors and every
topic row and request answer derived from it, in both databases. A recording
deleted in Nextcloud Files, outside Zirmeto, is removed the same way, the last
recording included, once two checks agree that it is gone. Each listing of
the meetings folder (`ZirmetoRecordings/meetings`) records, for every meeting
it names, the folder's file id. A meeting is looked up only when it is missing
from a listing of the same folder it was last listed in. The listing can be up
to five minutes old, so after the lookups the folder is read again, and a "not
there" counts only if the folder still has the same file id. The first check
that counts only notes it; the data goes at a later check, at least ten
minutes later and normally the next hourly one, that finds the recording gone
the same way. A listing or lookup that finds the recording in between starts
over. A folder that is missing, does not answer, or was renamed or replaced (a
wrong owner, unmounted storage, a renamed folder) keeps the topic data of the
meetings last listed in it. A meeting no listing has named since it was
checked (one deleted in Files before any listing, or every meeting after
`topics.sqlite3` is rebuilt) keeps its topic data until a listing names it or
it is deleted in Zirmeto; the operator logs how many there are when the number
changes. The data of meetings Zirmeto itself deleted still goes. That check also
runs while suggestions are switched off or locked, so the data of a deleted
meeting does not wait for them to come back.

## Configuration

| Variable | Meaning |
|---|---|
| `CASSINI_TOPICS_THREADS` | CPU threads the topic suggestions model uses, clamped to 1–16; changes only the speed, never a vector. Read by the `zirmeto` command the operator runs. Without it, and without the `threads` setting, the operator asks for `min(4, its CPU budget)`, the host's cores minus the reserve for Nextcloud and Talk. |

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
vectorsBytes, worker, audit, estimateSecondsPerMeeting}`. `counts` are
meetings by work state (`queued`, `running`, `done`, `unavailable`,
`blocked`), `unavailable` the meetings that could not be checked by reason.
`audit` is the last 50 library edits (`{tagId, revision, kind, actor, at,
redacted}`), where `actor` is a user id. `worker` carries `hold`
(`{reason, cause}`) while the whole worker waits, and `problems`, a list of
what still fails while meetings are checked (always sent, `[]` when nothing
fails). It also keeps `paused`, why the
worker cannot run now, and `lastError`, the latest failure as one text (the
hold, one meeting's error, or the problems joined), for logs and older apps.
It never carries suggestion or verdict counts.

`PUT`, `backfill` and `retry` read their bodies strictly, like the other
topic writes: an unknown field or trailing data answers 400, and a body over
64 KiB answers 413. `PUT` answers 409 when it would switch suggestions on before the topic
suggestions model is installed and its check passed. `threads` is 0 for the
default (4, or fewer on a smaller host) or 1 to 16. `backfill` queues archived
meetings not checked yet, the most recent first, optionally only those
recorded on or after `since`, and at most `limit` of them (0 for all); it
answers `{queued, estimateSeconds}` and needs suggestions on. `retry` queues
blocked meetings again, the named ones or all.

### Topic library

```http
GET  annotations/topics
POST annotations/topics/library                         {requestId, label, definition, color?, icon?, fromTagId?, separate?}
POST annotations/topics/library/<tagId>                 {requestId, expectRevision, label?, definition?, color?, icon?, status?}
GET  annotations/topics/library/<tagId>/history[?before=<revision>]
POST annotations/topics/library/<tagId>/history/<rev>   {requestId, action: "redact"}
GET  annotations/topics/library/<tagId>/rooms
```

USER, beside the tag routes. While the preview is locked they answer as
when suggestions are switched off. They are answered over the caller's visible meetings:
404 when they can read none, 502 when that cannot be worked out. `GET` answers
`{enabled:false}` while topic suggestions are off, and every `POST` 409
`disabled`. Responses carry no user ids. A library topic still on a starter's
wording carries `starter: {position}`. An active topic whose definition has
no vector yet carries `preparing: true`. When the worker last found its
definition over the model's 512-token limit, it also carries
`definitionTooLong: true`, and the topic is not suggested until the
definition is shortened; a client shows the too-long state in place of
preparing. The user id equal to the starter library's author name
("Zirmeto starter library") is refused every write under `library` and
`proposals` (403 `not-allowed`), proposal decisions included, and Tag
manager renames, restyles and merges of a tag that is a library topic. It
can still read the library and review suggestions. Refusals carry an `error` code:
`label-taken` and `topic-retired` (both with the `tagId` that holds the label),
`revision-conflict`, `rate-limited` (429), `library-full`, `current-revision`,
`not-allowed` (403). With `fromTagId`, a `label` other than that tag's own
name (in any case) answers 400. An edit answers `filesUnchanged: true` when
the topic was saved but the job that renames the caller's recordings did not
start. History serves the newest 100 revisions; `earlier` gives the revision
to pass as `?before=` for the previous page. A `requestId` reused with the
same body replays the first answer.

### Topic review

```http
GET  annotations/topics/meetings/<meetingId>
POST annotations/topics/meetings/<meetingId>/<tagId>   {requestId, decision: "confirm" | "confirm-passages" | "reject" | "undo" | "reopen", passages?: [{startMs, endMs}]}
GET  annotations/topics/coverage[?room=<roomId>]
GET  annotations/topics/review[?tag=&room=&cursor=&limit=]
POST annotations/topics/review/batch                    {requestId, tagId, meetingIds[≤100], decision: "confirm" | "reject"}
GET  annotations/topics/proposals[?room=<roomId>]
POST annotations/topics/matches                         {definition, tagId?, page?} → {checked, available, matched, matches, closest, page, pageSize, starter?}
POST annotations/topics/proposals/<id>                  {requestId, action: "approve" | "link" | "dismiss" | "restore", label?, definition?, color?, tagId?, confirmTerms?, separate?}
```

USER. The meeting must be one the caller can read now (404 otherwise). `GET`
answers `{enabled, state, reason?, language, validatedLanguage, confirmable,
blockedReason?, suggestions:[{tagId, label, definition, color, icon, rule,
supportWords, evidence:[{startMs, endMs, wordCount, counted}]}],
decided:[{tagId, label, verdict, source, by, at}]}`; no score is served.
`rule` is `supporting-words`, `short-strong` or `starter-passage`. A
confirm writes a whole-meeting mark credited to the caller and the verdict in
one transaction, and answers `{verdict, annotations}` with the meeting's new
annotations; a retry with the same `requestId` replays the first answer.
For `confirm-passages`, provide 1–200 distinct ranges from the current suggestion.
The server writes the selected time-range marks and the decision atomically.
A stale range returns `evidence-changed`; Undo reverses the group. Undo and
reopen bring a suggestion back as pending only when the definition and the
transcript are unchanged; otherwise it is withdrawn and scored again.
Reopening a rejection on a meeting that now carries the tag records a
confirmation. Refusals: `marks-unresolved`, `not-pending`, `already-decided`,
`confirmed` (reopen of a confirm: remove the tag instead), `topic-retired`.
Coverage counts the caller's visible meetings: `{visible, checked, waiting,
notChecked, unavailable:{reason:n}, blocked, checkedSince,
unvalidatedLanguage, unknownLanguage}`.

The review queue pages pending suggestions over the caller's visible meetings
(at most 50 a page): `{groups:[{tagId, label, color, icon, total,
items:[{meetingId, title, date, recordedAtUtc?, room, rule, supportWords, passages, quote?, quoteStartMs?}]}], next,
total, byMeeting, coverage}`. `recordedAtUtc` is the meeting's start in RFC
3339, so the viewer can name the day in the reader's time zone. A quote comes from the search index, for a
meeting the caller can read. A batch decides each named meeting as a single
decision would and answers `{results:[{meetingId, status, error?}]}`, where
status is `confirmed`, `rejected`, `not-found` or `error`. Topic request
answers are kept 7 days.

`matches` is the passage preview: it scores `definition` against the caller's
60 most recent checked meetings and saves nothing. `matched` counts the
matching passages, `matches` holds a page of 20 (`page`), and `closest` the
three **Possible missed matches**. `starter: true` says the definition is a
starter's own wording, matched by the starter rule. An unsaved definition is
embedded once and kept for 10 minutes. Refusals: 422 `definition-too-long`;
429 `preview-rate-limited` with `Retry-After`, after about 30 new definitions
in a row and then one every 5 seconds (only embeds the model answered count);
503 `preview-waiting` (a recording or a transcription has the machine),
`preview-preparing`, `preview-busy`, `preview-unavailable`, or the model's
pause reason.

Proposals are listed when they are open, dismissed or linked, and only when
every meeting they draw on is in the caller's visible set: `{proposals:[{id,
roomId, room, state, draftName, hints, flags:{edges, routine}, nearest?,
linked?, meetings, days, evidence:[{meetingId, title, date, startMs, endMs,
quote}]}]}`. A linked one carries `linked: {tagId, label}`. They are ordered
by meetings, then passages, with flagged ones last. The evidence is the
nearest passage of each of the five nearest meetings. `approve` needs a
`label` and `definition` and answers 409 `terms-from-meetings` when they reuse
two or more distinct proposed-name words unless `confirmTerms` is set; it
creates the topic with origin `proposal`, and `separate: true` makes it beside
a retired topic of the same label. `link` needs an active topic's `tagId`
(400 without one). `restore` applies to dismissed and linked proposals. An
unknown proposal, or one the caller cannot read, answers 404
`{error: "not-found"}`.
