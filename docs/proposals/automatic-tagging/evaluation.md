# Automatic topic suggestions: evaluation

Date: 2026-10-14 · Parent: [README](README.md), "Evaluation plan"

This page holds aggregate numbers only. The corpus, its transcripts and every per-meeting output stay off the repository.

## Gate 1: int8 re-validation

**Result: passed.** At the prototype's gate (`T` = 0.85, `M` = 0.05), the Go scorer on int8 vectors agrees with the fp32 prototype on 657 of 660 (meeting, topic) decisions: 99.55%, against a target of 97%. `ScorerVersion = 1` keeps `T` = 0.85 and `M` = 0.05.

### Corpus

- 60 recordings of one recurring internal meeting, all English: 33.1 hours (8 to 75 minutes, median 33) and 254,876 words.
- 12 topics with written definitions (T1..T12), plus the two built-in controls.
- As in the prototype, the first 5 meetings drafted the vocabulary and are not counted. That leaves 55 meetings × 12 topics = 660 decisions.
- The reference is the prototype's 163 fp32 assignments at 0.85/0.05.

### Method

1. Each transcript was written as a `--words` file, in the prototype's word order (see "Equal times" in the README's Chunking section).
2. `zirmeto-nc topics embed --words <file> --threads 4` embedded each meeting with the shipped int8 model on ONNX Runtime 1.27.1, the version the image shipped at the time (it now ships 1.28.2).
3. `zirmeto-nc topics embed-texts` embedded the 12 definitions and the 2 controls.
4. `zirmeto-operator topics-eval --vectors <dir> --definitions <file> --reference <file> --sweep` scored them.
5. The same command, run on the prototype's own fp32 vectors converted to the same file format, checks the Go scorer port separately from the model.

### Passages

- Go passages equal the Python passages in all 60 meetings: 5,461 passages, the same start, end, word count and boundary rule for each.
- Boundary rules: 3,118 sentence end, 1,258 pause, 976 speaker change, 49 word cap, 60 end.
- The token cap never fired: the longest passage is 155 tokens (median 62, 99th percentile 133).

### Scorer port

On the prototype's fp32 vectors, the Go scorer reproduces it exactly:

- 163 assignments, 6 of them through the short-strong rule;
- 660 of 660 decisions agree;
- the sweep matches too: 345, 163, 65 and 20 assignments at the four gates below.

### Vectors

| Measure | Value |
|---|---|
| Passage cosine, int8 vs fp32 | min 0.99967 · 1st percentile 0.99993 · median 0.99996 |
| Definition cosine, int8 vs fp32 | min 0.99996 |
| Score delta, int8 − fp32 (5,461 passages × 12 topics) | mean +0.0001 · sd 0.0004 · 1st/99th percentile −0.0007/+0.0011 · max \|Δ\| 0.0021 |
| Score delta where the fp32 score is ≥ 0.80 (13,490 pairs) | mean +0.0002 · sd 0.0004 · 1st/99th percentile −0.0007/+0.0011 |
| Margin delta (score minus best control) | mean +0.0001 · sd 0.0004 · 1st/99th percentile −0.0008/+0.0013 |

### Decisions at each gate

| Gate (`T`/`M`) | fp32 | int8 | Both | int8 only | fp32 only | Agreement |
|---|---|---|---|---|---|---|
| 0.83 / 0.04 | 345 | 343 | 342 | 1 | 3 | 99.39% |
| **0.85 / 0.05** | **163** | **164** | **162** | **2** | **1** | **99.55%** |
| 0.87 / 0.06 | 65 | 65 | 65 | 0 | 0 | 100% |
| 0.89 / 0.08 | 20 | 21 | 20 | 1 | 0 | 99.85% |

The gate is still the dominant choice: moving from 0.83/0.04 to 0.85/0.05 halves the assignments. Quantization moves a handful of decisions.

### The three flips at 0.85 / 0.05

Each one is a single passage scoring within about 0.001 of the 0.85 threshold, on opposite sides in fp32 and int8. That passage joins or splits a span, and so moves the meeting across the 80-word rule.

| Flip | fp32 | int8 |
|---|---|---|
| 1 | not suggested: one span of 65 words (min score 0.8551) | suggested: 154 words in two spans (min score 0.8501) |
| 2 | suggested: 104 words in two spans (min score 0.8500) | not suggested: one span of 49 words (min score 0.8517) |
| 3 | not suggested: 53 words in two spans | suggested: 109 words in three spans (min score 0.8506) |

None comes from a systematic shift: the score delta is centred on zero with a standard deviation of 0.0004. These are threshold-edge cases, and fp32 would flip them just as easily on a slightly different transcript. No threshold was changed.

### Cost

- 340 s of wall time for the 60 meetings at 4 threads: 5.7 s per meeting, model load included.
- The host was shared and busy (load average 4 to 6 on 8 CPUs).
- Batching is on: at most 16 rows and 1,024 padded tokens per batch (README, "Embedding runtime").

### Not covered

- One room and one language: language validation and precision belong to Gate 2.
- Gate 1 fed the chunker words in the prototype's order. In production, words with equal times keep their transcript order, which differs in 3 of the 60 meetings; those three were not scored that way.
- The language detector reported English for all 60 meetings. That is not a test of the detector on other languages: its tests use public multilingual text.
- Gate 1 says int8 decides like fp32. It does not say the decisions are right.

## Gate 2: labelled review set

**Result: English measured and validated; Italian too thin to validate.** The labels led to three changes:

- **Prompts:** recipe r2 embeds passages as documents and definitions as queries, with EmbeddingGemma's retrieval prompts.
- **Scorer:** `T` = 0.68 and `M` = 0.06, with every supporting word counting.
- **Controls:** the control texts are now in seven languages.

On English meetings, suggestions are right about 3 times in 4 (precision 0.75) and find about 3 in 5 of the topics a meeting is about (recall 0.60). The scorer before Gate 2 had precision 0.82 and recall 0.45.

### Corpus and labels

- **Meetings:** 50 meetings from 5 rooms (37, 5, 3, 3 and 2 meetings), 199,196 words in all. Of these, 48 are in English and 2 in Italian. They are the 13 meetings with transcripts outside the largest room, plus 37 drawn at random from it.
- **Topics:** 16 written definitions. These are Gate 1's 12 and 4 more for subjects the smaller rooms discuss. Every topic was labelled on every meeting: 800 (meeting, topic) pairs, so no band weighting is needed.
- **Labellers:** two independent model labellers of different model families read each transcript in full. Neither saw a score, and each answered whether the meeting has a real discussion of the topic (roughly a minute or more, a decision, or work assigned), not a passing mention.
  - They agreed on 709 of 800 pairs (88.6%, Cohen's kappa 0.76), with near-identical positive rates (0.378 and 0.379).
  - A third model reader settled the 91 disagreements, for tuning only. The precision and recall below count undisputed pairs, as `topics-eval --labels` does.
  - The labels are not people's labels. A spot check by people is the obvious next step.
- **Positives:** 310 of the 800 pairs are about their topic.

### What was tried

All numbers are for English meetings. Settings were chosen by 5-fold cross-validation grouped by meeting, and the held-out numbers are what the choice achieved on meetings it never saw. A Python port of the scorer, checked to decide exactly like the Go one on all 1,840 pairs of a larger 115-meeting corpus (the 50 labelled meetings and 65 more from the largest room), made the sweeps fast.

| Change | Result |
|---|---|
| `T` and `M` alone, recipe r1 | A trade-off, not a gain. At a precision floor of 0.75, held out: precision 0.74, recall 0.52. |
| Control texts of everyday talk (greetings, status rounds, scheduling, small talk) | No better than the two prototype controls. |
| Per-topic offsets from each topic's own score distribution (z-scores, percentiles) | No better. Topics do differ in level, but only labels can tell where to cut. |
| Margin over the other library topics instead of the controls | Slightly better at most; within noise. |
| Prompts: retrieval (passages as documents, definitions as queries) | Best at every precision level; held-out recall 0.60 against 0.52 at precision 0.74. |
| Prompts: classification | Much worse (recall 0.22 at precision 0.75). |
| Prompts: sentence similarity | Close to retrieval at precision 0.75, worse at 0.8. |
| Joining spans by passage cosine, and counting only spans of 25 words or more | Both lose topics; every fold turned both off. |
| The short-strong rule, rescaled to r2 | Fires rarely and moves nothing. It is kept at 0.76 / 0.10 / 40 words for short, unmistakable discussions. |
| S8's per-topic gates, simulated on review verdicts from the training meetings | No topic reached 20 reviewed suggestions with 5 rejections in 50 meetings. They matter only after months of use. |

### Final settings (recipe r2, `ScorerVersion` 2), measured by `topics-eval --labels`

| Gate (`T`/`M`) | English precision | English recall | Italian found |
|---|---|---|---|
| 0.64 / 0.04 | 0.52 | 0.92 | 3 of 7 |
| 0.66 / 0.05 | 0.64 | 0.82 | 3 of 7 |
| **0.68 / 0.06** | **0.75** | **0.60** | **3 of 7, none wrong** |
| 0.70 / 0.07 | 0.82 | 0.42 | 2 of 7 |
| 0.72 / 0.08 | 0.89 | 0.22 | 1 of 7 |

Before Gate 2 (recipe r1, 0.85 / 0.05): English precision 0.82, recall 0.45; Italian 0 of 7.

The gate chosen is a judgement. Every suggestion is reviewed by a person, so we chose one wrong suggestion in four in exchange for finding a third more of the topics. 0.70 / 0.07 keeps the old precision with the old recall.

### Languages

Text scores higher against text in its own language. With English definitions, Italian meetings got nothing before Gate 2. Italian definitions with only English controls matched almost any Italian talk: 7 of 8 found, but 15 wrong. Italian controls brought that to 6 found and 2 wrong. These two counts use the settled labels (8 Italian positives); the gate table counts undisputed pairs only (7).

The controls are therefore shipped in seven languages, and the margin takes the best of all of them. That left every English decision unchanged.

The docs ask for definitions in the language the meetings are held in. Two Italian meetings cannot validate Italian, so only English is in `topicsValidatedLanguages`.

### Proposals

The clustering join was set on the largest room's meetings by looking at the groups it formed:
- at 0.80 the room collapsed into three groups;
- at 0.84 a theme that recurred over fifteen meetings split apart;
- 0.83 keeps it.

The nearest-topic hint (0.78) and the identity test (0.90) were mapped from r1 by percentile.

### Not covered

- The labels come from models, not people.
- Gate 1 compared int8 with fp32 on recipe r1, and it was not re-run on r2. Gate 1 was needed because the prototype's thresholds were set on fp32 vectors. The r2 thresholds were set directly on the int8 vectors the product computes.
- One organisation, and nearly all of it in English.

### Re-running it

1. On the server, embed the meetings with `zirmeto-nc topics embed` into a folder, and the library's definitions with every control in `topicControls` with `zirmeto-nc topics embed-texts`.
2. Label every topic on every sampled meeting, two labellers each, as JSON lines: `{"meeting": "<file stem>", "topic": "<id>", "labeller": "<name>", "inTopic": true}`.
3. Run `zirmeto-operator topics-eval --vectors <dir> --definitions <file> --labels <file> --sweep --out <report>` and copy the aggregates here. Per-meeting rows stay off the repository.

### Per-topic gates

In production, a topic with at least 20 review verdicts on its current definition, 5 of them rejections, all from meetings with vectors in the current space, gets `T` and `M` fitted from a grid (0.68 to 0.80 and 0.06 to 0.12, in steps of 0.01). Starting with scorer version 3, review-based fits can only tighten either cutoff. A lower cutoff would admit unseen cases whose error rate the review queue cannot measure. The fit is kept only when its leave-one-meeting-out accuracy beats, by a margin, the best of three answers that ignore the fit: the global gate, suggesting every meeting and suggesting none. The margin is at least 4 verdicts and grows with their number. The fit must also still suggest at least 80% of the meetings people confirmed, because a gate that decides more verdicts right by hiding what people wanted switches the topic off. A kept fit stays until it no longer beats the global gate or loses that recall, or until another fit is clearly better, so the gate does not flip with every new verdict. Unedited starter topics are not fitted: they keep their own rule (see "Starter topics, second round"). Direct confirms (a meeting that already carried the tag) are left out: rejections exist only where a suggestion was made, so direct confirms below the gate would pull every fit looser. Rejections copied by a merge are left out for the opposite reason: the merged topic's confirms are not copied. A fit is tied to the definition, the vector space and the global scorer key; a change to any of them voids it. `zirmeto-operator topics-export` gives the verdict rows for checking this offline.


### November standup excerpt review

An exploratory review used one three-minute request window from each of eight later English standups. The requested start rotated between minutes 0, 3 and 6. The transcript service returned whole segments at the edges. One model reader labelled four topics on each excerpt before scoring, counting substantive discussion as positive. Of the 32 excerpt–topic pairs, 10 were positive. These are excerpt decisions from one room. Gate 2 remains the meeting-level evaluation.

The replay used local fp32 EmbeddingGemma with the retrieval prompts, segment timestamps for pauses, and the production word-count and score gates. It approximates the shipped int8 scorer and word-level boundaries. The variants below each changed one part of that replay.

| Variant | Correct suggestions | False suggestions | Missed positives |
|---|---:|---:|---:|
| Single written definition | 2 | 2 | 8 |
| Best of the definition and two shorter descriptions | 7 | 10 | 3 |
| Attach immediate neighbours at 0.62 score and 0.03 margin | 2 | 3 | 8 |
| Allow a six-second pause to close a passage after 12 words | 2 | 2 | 8 |
| Smooth adjacent scores with weights 0.15 / 0.70 / 0.15 | 1 | 0 | 9 |
| Use the mean of the two closest controls | 2 | 2 | 8 |

Multiple descriptions recovered discussions the original definition missed, at the cost of more review work. A brief mention of a related subject could also trigger a suggestion. The results support keeping the default recipe while evaluating multiple descriptions at matched precision on full meetings. They do not measure the effect of per-topic calibration.

### Hidden-release trial on recent recordings

On 1 December 2026 the release branch's amd64 CLI installed the catalogue int8
model into an empty cache and passed its CPU probe. The operator's offline
scorer ran recipe r2, scorer 3 and all 14 production controls over six complete
recent Nextcloud transcripts from two rooms. The connector returned timed
speaker segments. For replay, words were spaced evenly within each segment, so
the passage boundaries approximate those from the original files.

Three topics were described for the trial (A, B and C). Across 943 passages,
topic A was suggested on six meetings, B on five and C on five. These counts
measure review workload. For a separate check, one model reader marked
substantive discussions in the opening three-minute window of each meeting
before scoring those windows. Across 18 window/topic pairs, the scorer found
the two labelled discussions of A and B. It missed both labelled discussions
of C, which were short checks of the call's audio. Neither suggested window
was a false positive. The topics were chosen after reading the excerpts, so
this is a first-use smoke check on familiar material. Short call checks still
need their own passage-level evaluation. The trial leaves the meeting scorer
at its existing gates.

## Starter topics on the local Nextcloud trial

The six English starter definitions were tried on ten recordings from one
organization, eight standups and two conversations. Each suggestion below is
one meeting and topic pair. Each passage opens at its scored timestamp.

| Starter | Meetings suggested | Passages |
| --- | ---: | ---: |
| Action items | 6 | 11 |
| Decisions | 2 | 2 |
| Tech check | 6 | 10 |
| Chitchat | 1 | 1 |
| Agenda | 0 | 0 |
| Wrapping up | 7 | 10 |

Reviewing the excerpts exposed an offer of help withdrawn in the same exchange
and a goodbye followed by several more minutes of discussion. The latter
informed the two-minute closing window. An explicit assignment and audio
troubleshooting gave useful time anchors. Agenda found no qualifying passage.
These counts describe the development trial. Measuring recall requires
independently labelled recordings. Measuring usefulness across users requires
testing with other organizations and types of meeting.

## Starter topics, second round

The first six starters were checked against labelled passages, their cues
were rewritten, and candidate new starters were measured the same way.

**Recordings.** 148 English recordings from one organization: 128 daily
standups, 4 one-to-one conversations, 3 three-person meetings and 13 recorded
conference talks, 12,074 passages. The cues were drafted on 116 standups. The
12 most recent standups and the 20 other recordings were held out.

**Labels.** One model labeller judged 2,237 passages against a written guide,
without knowing which passages a cue had matched. Each topic's pool mixed cue
matches, the highest-scoring unmatched passages and random passages. The
author read a sample of the labels and agreed with nearly all. The cues were
then pruned phrase by phrase on these labels, so the first two precision
columns below are optimistic. For an unbiased check, the same labeller judged
170 matches of the final catalogue that it had not seen, mixed with 54 random
passages ("fresh sample"). The fresh sample showed a few more weak cues, which
were removed afterwards; its column is from before that removal.

Precision is the share of suggested passages the labeller marked as the topic.
A suggestion is a passage that has a cue, lies in the starter's part of the
meeting and passes the similarity checks.

| Starter | Meetings suggested, before | Meetings suggested, now | Passages now | Right, design standups | Right, held out | Right, fresh sample |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Agenda | 0 | 15 | 16 | 5 of 6 | 8 of 9 | |
| Chitchat | 10 | 15 | 17 | 10 of 12 | 4 of 5 | |
| Tech check | 42 | 54 | 86 | 62 of 69 | 17 of 17 | |
| Decisions | 23 | 49 | 71 | 41 of 49 | 11 of 13 | 8 of 9 |
| Action items | 45 | 111 | 310 | 39 of 47 | 18 of 24 | 44 of 70 |
| Wrapping up | 60 | 83 | 107 | 64 of 64 | 23 of 25 | 17 of 18 |
| Scheduling | | 51 | 80 | 28 of 28 | 11 of 11 | 27 of 36 |
| Open questions | | 52 | 69 | 26 of 28 | 11 of 12 | 24 of 35 |
| Concerns | | 40 | 61 | 43 of 50 | 10 of 11 | |

For Action items, 13 more of the 70 fresh passages were a speaker's own plan
for the day ("I'll open the pull request"), which the guide counts apart from
a follow-up promised to someone.

**What changed and why.**

- The first Agenda cues matched nothing in 148 recordings: these meetings
  rarely state an agenda. Starting the meeting ("let's get started", "who
  wants to go first", waiting for someone) is common and was labelled right
  for 10 of 12 matches, so Agenda now covers it and its definition says so.
- Speech recognition writes hesitations and stutters inside a cue ("I'll, uh,
  send"). Cues now run on text without filler sounds and without a word
  repeated in a row.
- For topics that are a kind of statement (decisions, action items), the
  similarity to the definition does not separate right from wrong: ranking
  labelled passages by similarity gave an average precision of 0.35 to 0.40,
  no better than chance. The cue carries these starters. For topics with a
  subject (scheduling 0.78, tech check 0.74), similarity helps. Wrapping up,
  Scheduling and Concerns therefore ask for a higher similarity (0.64, 0.66,
  0.64) than the default 0.61.
- Each definition was compared with two rewordings by how well it ranks the
  labelled passages. Agenda, Chitchat, Tech check and Wrapping up were
  reworded. Decisions and Action items kept their text. The Pricing example in
  the editor was reworded the same way.
- Wide cues were measured and left out: "can you" plus any verb, "we agreed"
  without an object, "to summarize", "that's it", announcing a shared
  screen.

**Candidates left out.**

| Candidate | Matches labelled right | Reason |
| --- | ---: | --- |
| Blockers | 36 of 42 on design standups, 4 of 10 held out | "Waiting for" and "blocked" appear in denials and in other senses; the held-out result did not hold. |
| Kudos | 27 of 114 | Thanks and praise are mostly polite filler. |
| Introductions | 11 of 130 | Found only in conference talks. |
| Recap, Ideas | not labelled | No cue separated them from ordinary talk when reading matches. |

Skipping a cue that follows a negation within three words removed about four
right suggestions for each wrong one. It was not adopted.

**Limits.** One organization and mostly one meeting type. In the 20 other
recordings the starters fire rarely, and Scheduling never did. One model
labelled everything. Recall was not measured for every starter: among random
passages from the right part of the meeting, Wrapping up found about half of
the closings and Chitchat about one in ten social passages. Most decisions and
commitments in these meetings are never put into words a cue can catch.

**Several definition texts per topic.** For five starter-like topics and the
two editor examples, the labelled passages were ranked with one definition,
three positive texts, and one or three texts plus hand-written negative
texts. Mean average precision over the seven topics:

| Variant | Mean average precision |
| --- | ---: |
| One definition | 0.57 |
| Three positive texts, best match | 0.60 |
| Three positive texts, averaged into one vector | 0.61 |
| One definition minus the best negative text | 0.54 |
| One definition, negative text as a veto at margin 0.03 or 0.06 | 0.57 |
| Confirmed and rejected passages as examples (five-fold) | 0.62 |

Extra positive texts help a little and cost nothing when averaged. Negative
texts written in advance did not help on average: they helped Pricing (0.44 to
0.48) and hurt Product naming (0.88 to 0.76) and Scheduling (0.78 to 0.69).
Passages a reviewer already confirmed or rejected did as well as any written
text. The pools are small and were built around one wording of each
definition, so these are directions, not thresholds.
