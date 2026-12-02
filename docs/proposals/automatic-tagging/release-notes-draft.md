# Topic suggestions: release notes draft

Topic suggestions ship as an unannounced preview: locked on every install
until `cassini-operator topics-preview on` (see the README, "Rollout"). Their
changelog fragments were taken out of `changelog.d/` so the release notes do
not announce them. Restore them when the feature is announced: each section
under "Changelog fragments" is one file, named by its heading, with its text
unchanged.

This file is the complete list of what to restore. Each section under "Not in
the release" names a file and the text to put back. Restore them together:

- the changelog fragments below;
- the `CASSINI_TOPICS_THREADS` `<variable>` declaration in `appinfo/info.xml`
  and its row in `docs/reference/configuration.md`;
- the two `appinfo/info.xml` route comments;
- the link to `docs/topic-suggestions.md` in the docs index, and its API
  sections, moved there from `docs/reference/api.md`;
- the topic rows of `docs/privacy.md`;
- the topic commands in `cassini-operator --help` and `cassini --help`.

The schema note in `d-847.topic-suggestions-worker.md` ships meanwhile, without
the word "topics", as `changelog.d/d-847.annotations-schema-9.md`. When you
restore, keep that file (it tells an administrator how to back up and restore
the annotations database) and drop the schema line from the worker fragment.

## Traces while locked

These name the feature or leave a mark on a locked install. They are not
announcements, and they stay after announcing:

- the route URLs in `appinfo/info.xml` (`annotations/topics`,
  `operator/settings/topics/(backfill|retry)`). AppAPI needs them declared;
- the catalogue description of the model in `cassini models list` ("Multilingual
  text embeddings for topic suggestions"). The operator reads its inventory
  from there;
- an empty `topics.sqlite3` (with its `-wal` and `-shm` files) beside the job
  database, and an idle worker that reads the lock every 30 seconds;
- the empty schema 9 tables in `annotations.sqlite3`.

One more trace goes away at the next rebuild of the public embed: the
committed `cassini-microsite/public/embed/v1/viewer.js` and its `.map`, which
the microsite publishes. They were built before
`cassini-viewer/vite.public.config.ts` left out the topic components, so they
still contain the components' strings, such as "Topic suggestions", "Choose
passages" and "Not this meeting". After the rebuild the embed has no topic
components, and nothing there needs restoring. Check the rebuild with
`grep -c "Topic suggestions" cassini-microsite/public/embed/v1/viewer.js`,
which then prints 0.

## Not in the release

### `appinfo/info.xml` route comments

While locked, the comments on the two topic routes give only the issue number.
Restore them:

```xml
      <!-- ADMIN: topic suggestions' two actions, queueing past meetings and
           retrying blocked ones (docs/topic-suggestions.md). The settings
           wildcard below allows only GET and PUT. -->
```

```xml
      <!-- USER: topic suggestions (docs/topic-suggestions.md): the topic
           library anyone who can tag may edit, and review. Every answer is
           limited to the meetings the caller can read. -->
```

And, in `<environment-variables>`, after the crosstalk variable:

```xml
      <variable>
        <name>CASSINI_TOPICS_THREADS</name>
        <display-name>Topic suggestion threads (optional)</display-name>
        <description>How many CPU threads the optional topic suggestions model may use. Leave empty for the default: 4, or fewer on a smaller host. Values are clamped to 1-16. It changes only how fast transcripts are read, never the suggestions.</description>
      </variable>
```

### `docs/privacy.md`

The privacy page is an administrator's reference for vetting a release, and the
source of the microsite's copy, so it says nothing about topic suggestions
while they are locked. That is accurate: locked, nothing is read, and nothing
is stored beyond the empty schema 9 tables and an empty `topics.sqlite3`.
Restore these three pieces when announcing.

In the **Summary** table, before "Publishing the archive":

```markdown
| Topic suggestions (optional, off until an admin switches them on) | Local (EmbeddingGemma 2 on the CPU) | No |
```

Under **What Cassini stores**, after "Room audience":

```markdown
- **Topic suggestion vectors** — only while topic suggestions are switched on:
  for each checked meeting, its transcript cut into passages, stored as passage
  start and end times, word counts, a flag for each built-in topic whose
  English phrases the passage contains, and one embedding vector each (768
  numbers) in `topics.sqlite3` beside the operator database. It also keeps,
  for each meeting, a keyed hash (HMAC-SHA256) of each word of its speakers'
  names, so that those words stay out of proposed topic names. The key is in
  the annotations database. No transcript text, titles, rooms or user ids. The
  file is disposable: deleting it only means every meeting is read again. The
  work queue (which meetings were checked, when, and why one could not be)
  lives in the annotations database. See
  [Topic suggestions](./topic-suggestions.md).
- **Topic review decisions** — who confirmed or rejected which topic on which
  meeting, and when. Shown to the people who can read that meeting; deleted
  with the meeting. A confirm is also an ordinary tag in the recording,
  credited to that person. A topic with enough decisions gets its own
  suggestion bar fitted to them (numbers only, in the annotations database).
  `cassini-operator topics-export` writes the decisions and their scores, by
  meeting file name, with no transcript text, topic names or user ids, for
  someone with shell access on the server. The answers to review requests are
  kept for 7 days, so that a repeated request gets the same answer.
- **Topic suggestions** — for each suggestion: which topic on which meeting,
  the rule that made it, the number of supporting words, its scores and the
  start and end times of its passages. A suggestion stays, marked decided or
  withdrawn, until the meeting is deleted. When a confirm adds a topic to a
  recording that already has a tag of that name under another id, the two
  tag ids are kept as a pair.
- **Topic proposals** — for recurring themes no topic covers: the time ranges
  of the passages they draw on, their average vector, a proposed name and a
  few words from those meetings' transcripts. Shown only to people who can
  read every meeting a proposal draws on; hidden at once and rebuilt when one
  of those meetings is deleted. Proposals left stale for 90 days are deleted.
- **Topic library** — the names and definitions people write for topics, and
  every revision of them with who saved it. Built-in topics, and Cassini's
  later rewording of them, are recorded as made by Cassini. Everyone who can
  read at least one meeting sees the names and definitions; who wrote them is
  shown to administrators only. A past revision can be removed from the
  history by its author or an administrator.
```

Under **Deletion & uninstall**, after "Insight documents are ordinary
Nextcloud files":

```markdown
- **Deleting a meeting removes its topic rows and vectors** from both topic
  stores, and its request answers. This holds for Cassini's delete and for
  retention. A recording deleted in Nextcloud Files is removed the same way at
  the next hourly check, also while topic suggestions are switched off.
```

If the lock stays after announcing, say so in the summary row and the vectors
entry ("unlocked on the server and switched on").

### `cassini-operator --help`

`backfill-topics`, `topics-export`, `topics-eval` and `topics-preview` work
but are not listed in the `Commands:` block of `Run`'s usage or in its
"unknown command" error (`cassini-operator/internal/operator/run.go`), and
`TestTopicCommandsUnlistedButDispatched` checks that. Restore the error's
arguments and these usage lines, dropping the last if the lock goes, and
invert or delete that test:

```text
  `+backfillTopicsCommand+`      queue past meetings for topic suggestions
  `+topicsExportCommand+`        write topic verdicts with their scores, no text
  `+topicsPreviewCommand+`       unlock or lock the topic suggestions preview
```

### `cassini --help` and `cassini models`

`cassini topics embed-texts` works but is not listed in `cassini --help`
(`cassini-go-recorder/internal/cassini/cli.go`), and bare `cassini models` does
not name the topics model (`models.go`). `cassini models list` does list it:
the operator reads its inventory from there. Restore the example and command
lines and the usage sentence:

```text
  cassini topics embed-texts --in ./texts.jsonl --out ./vectors.jsonl
  topics   Embed text for topic suggestions
```

```go
fmt.Fprintln(stderr, "Models are speech models (installed with their VAD), the speaker separation model "+transcribe.DefaultDiarizationModelID+" and the topic suggestions model "+DefaultEmbeddingModelID+".")
```

## Changelog fragments

### `changelog.d/d-847.topic-controls-languages.md`

```markdown
### Changed
- Topic suggestions compare passages with the built-in control texts in seven languages (English, Italian, German, French, Spanish, Portuguese, Dutch), so the bar a passage must clear follows the language it is in. Every checked meeting is rescored once, without being read again.
```

### `changelog.d/d-847.topic-draft-formats.md`

```markdown
### Fixed
- Topic suggestions read a recording published in a pre-version-1 draft of the format from its job's bundle, and record "published in an older file format" when the bundle is gone, instead of retrying it until it is blocked.
```

### `changelog.d/d-847.topic-gates.md`

```markdown
### Added
- Topic suggestions fit a stricter bar per topic once it has 20 reviewed suggestions on its current definition, 5 of them rejected. A fitted bar is kept only when, on meetings left out of the fit, it decides the reviews clearly better than the shared bar, than suggesting every meeting and than suggesting none, and still suggests at least 80% of the meetings people confirmed. Built-in topics keep their own rule.
- `cassini-operator topics-export` writes topic decisions with their scores, without text or user ids, for offline analysis.
- `cassini-operator topics-eval --labels` reports labeller agreement, precision and estimated recall per detected language.
```

### `changelog.d/d-847.topic-library.md`

```markdown
### Added
- Manage tags has a **Topics** tab once topic suggestions are on. Anyone who can tag describes topics there, from scratch or from an existing tag, edits, retires and restores them, and sees each topic's history; a definition change is scored again against checked meetings without reading them again. Typing a topic's name in the tag picker reuses the topic's tag.
- While you write a definition, **Passage preview** shows how many passages of your 60 most recent checked meetings it matches, the strongest three, and three **Possible missed matches**. **Browse all matches** pages through every matching passage. The preview saves nothing.
```

### `changelog.d/d-847.topic-starters.md`

```markdown
### Added
- Switching topic suggestions on adds nine built-in topics to the library: Agenda, Chitchat, Tech check, Decisions, Action items, Scheduling, Open questions, Concerns and Wrapping up. Nobody has to describe them first: they are suggested as soon as meetings are read. Each looks for typical English phrases, some only near the start or the end of a meeting, and one matching passage is enough. They carry a **Built-in** badge in Manage tags → **Topics**. Anyone who can tag can edit or retire them; an edited definition is then matched like any described topic. They are English only: on meetings in other languages they rarely fire, and a server can retire them.
```

### `changelog.d/d-847.topic-preview.md`

```markdown
### Added
- Topic suggestions are marked **Preview** in Settings, on the meeting page, in **Needs review** and in Manage tags → **Topics** and **Proposed topics**, with one line saying they can be wrong or miss topics and have been tested on English meetings only. Their quality was measured with model labellers, not people, and arm64 and the CUDA image are untested.
```

### `changelog.d/d-847.topic-proposals.md`

```markdown
### Added
- Manage tags → **Proposed topics** lists subjects that recur in a room's meetings and no topic covers, with a proposed name from those meetings' own words. People create a topic from one in their own words, link it to an existing topic, or dismiss it. A proposal is shown only to people who can read every meeting it comes from.
```

### `changelog.d/d-847.topic-review-queue.md`

```markdown
### Added
- **Needs review** in the rooms list gathers topic suggestions across the meetings a person can read, grouped by topic, with a coverage line. Several meetings can be confirmed or rejected at once, and from the keyboard, and each decision can be undone. List rows show how many suggestions wait on each meeting.
```

### `changelog.d/d-847.topic-review.md`

```markdown
### Added
- Meetings show **Suggested** topics after their tags, with the passages each rests on. **Confirm** adds it as an ordinary tag on the whole meeting, credited to the person; "Not this meeting" keeps it from being suggested there again. Both can be undone, and a rejection can be reopened.
- **Choose passages to tag** tags only the passages you keep, as time-range marks, instead of the whole meeting.
```

### `changelog.d/d-847.topic-suggestions-model.md`

```markdown
### Added
- Settings offers an optional Topic suggestions model (EmbeddingGemma 2, int8, about 275 MiB, Apache-2.0). It installs and is checked like Voice separation, through Settings or `cassini models install|pack|import`, and always runs on the CPU. Installing it switches nothing on yet.
- `CASSINI_TOPICS_THREADS` sets how many CPU threads the topic suggestions model uses. Without it, Cassini uses up to 4 threads, within the CPU it leaves free for Nextcloud and Talk.
```

### `changelog.d/d-847.topic-suggestions-worker.md`

```markdown
### Added
- Settings can switch topic suggestions on once their model is installed. Cassini then reads each newly published meeting's transcript on the CPU and stores passage vectors in `topics.sqlite3`. **Check past meetings** queues older meetings, 10 at a time by default or all of them, the most recent first, and blocked meetings can be retried. `cassini-operator backfill-topics [--since DATE] [--limit N]` does the same from a shell, and refuses while suggestions are switched off. Reading always waits for recordings and stops when one starts.

### Changed
- The annotations database moves to schema 9. Back up `annotations.sqlite3` before upgrading: an older Cassini refuses the upgraded database, which takes tagging, meeting deletion and retention expiry down.
```

### `changelog.d/d-847.topic-tuning.md`

```markdown
### Changed
- Topic suggestions were tuned on 800 labelled meeting–topic pairs: passages and definitions are embedded with EmbeddingGemma's retrieval prompts, and a passage supports a topic at a similarity of 0.68 with a margin of 0.06 over the control texts, counting every supporting word. On English meetings this finds about 60% of the topics a meeting is about, where it found 45%, with about 3 suggestions in 4 right. English is now a validated language. Proposals cluster at 0.83 on the new vectors. These numbers are for described topics; the built-in topics were measured on their own.
```
