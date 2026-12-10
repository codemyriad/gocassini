<script lang="ts">
  // The Import sheet (D-828): a side sheet over the meeting list, opened from
  // the Import button beside search. It stays mounted while closed, so uploads,
  // the jobs poll and the button's status keep going.
  //
  // Dropped files parse LOCALLY (viewer/imports.ts) and list below the drop
  // zone with per-meeting sharing; "Import" stages each file into the caller's
  // own Files and hands the operator only the staged paths. "Recent imports"
  // shows the durable server-side jobs — they survive navigation and reload,
  // and "Clear finished" is a display action only (the rows are retention
  // provenance and never leave the operator's database).
  import { createEventDispatcher, onDestroy, onMount } from "svelte";
  import { Check, ChevronDown, ChevronUp, CircleAlert, CloudUpload, FileAudio, FileText, Lock, Users, X } from "@lucide/svelte";

  import { LL } from "../../i18n";
  import type { DataProvider, ImportAccessState } from "../../viewer/dataProvider";
  import {
    ImportFileError,
    formatImportFileLimit,
    maxImportFileBytes,
    describeImportSharing,
    formatImportDate,
    formatImportDuration,
    importJobTerminal,
    importRunningStage,
    parseImportPreview,
    audioTitleProblem,
    cleanAudioTitle,
    audioRecordedAtUTC,
    importAcceptTypes,
    localDateTimeValue,
    type ImportFileProblem,
    type ImportJobRecord,
    type ImportPreview,
    type ImportSharee,
  } from "../../viewer/imports";
  import ShareePicker from "./ShareePicker.svelte";
  import type { ImportStatus } from "./importStatus";

  export let dataProvider: DataProvider;
  // Whether the sheet is showing. Opening it refreshes the jobs and counts
  // every failure on screen as seen, which is what clears the button's alert.
  export let open = false;
  // Meeting ids the catalog lists, so a finished row offers Open only when the
  // meeting is actually there to open.
  export let openableIds: ReadonlySet<string> = new Set();

  const dispatch = createEventDispatcher<{
    status: ImportStatus;
    imported: void;
    close: void;
    openMeeting: string;
  }>();

  type PendingStatus = "parsing" | "ready" | "invalid" | "staging" | "failed";
  interface PendingItem {
    key: string;
    file: File;
    status: PendingStatus;
    reason?: string;
    // Set on an invalid file: why it was skipped, and the parser's own words.
    problem?: ImportFileProblem;
    detail?: string;
    // For "too_large": the limit it was over, which the sentence names.
    limitBytes?: number;
    preview?: ImportPreview;
    audience: ImportSharee[];
    sentBytes: number;
    // An audio upload's meeting, as the person edits it before uploading
    // (#505): its title, and when it started as a datetime-local value.
    audioTitle?: string;
    audioStart?: string;
  }

  let pending: PendingItem[] = [];
  let jobs: ImportJobRecord[] = [];
  let jobsError = "";
  let submitError = "";
  let submitErrorSeq = 0;
  // How many follow-up 2.5 s polls to run after a timed-out start request
  // still reads "staged", catching a late server commit without polling forever.
  const PENDING_START_POLLS = 6;
  let pendingStartCheck: {
    errorSeq: number;
    paths: string[];
    fallbackError: string;
    pollsLeft: number;
    afterRefreshSeq: number;
  } | null = null;
  function setSubmitError(message: string): number {
    submitError = message;
    const seq = ++submitErrorSeq;
    if (pendingStartCheck !== null && pendingStartCheck.errorSeq !== seq) {
      pendingStartCheck = null;
    }
    return seq;
  }
  let jobsLoaded = false;
  let submitting = false;
  let dragOver = false;
  // The one row whose sharing list is unfolded.
  let expandedKey = "";
  let fileInput: HTMLInputElement;
  let keySequence = 0;

  // "Clear finished" hides done/canceled rows in THIS browser only, and the
  // failures already seen stop alerting. Plain per-viewer conveniences: absent
  // or blocked storage simply shows them again.
  const CLEARED_KEY = "cassini.imports.cleared.v1";
  const SEEN_KEY = "cassini.imports.seenFailures.v1";
  let cleared: Set<string> = readSet(CLEARED_KEY);
  let seenFailures: Set<string> = readSet(SEEN_KEY);

  function readSet(key: string): Set<string> {
    try {
      const raw = localStorage.getItem(key);
      return new Set(raw ? (JSON.parse(raw) as string[]) : []);
    } catch {
      return new Set();
    }
  }

  function persistSet(key: string, values: Set<string>) {
    try {
      localStorage.setItem(key, JSON.stringify([...values]));
    } catch {
      // A private window or blocked storage: this lasts for this page only.
    }
  }

  // --- the jobs poll -------------------------------------------------------

  let pollTimer: ReturnType<typeof setInterval> | null = null;
  let refreshSeq = 0;
  let appliedDataSeq = 0;
  let latestRefreshSeq = 0;
  // The largest file this server imports (#508), from the last list.
  let maxFileBytes = maxImportFileBytes;
  let previousStates = new Map<string, string>();
  // How many imports finished since the last "N imported" went quiet.
  let justImported = 0;
  let justImportedTimer: ReturnType<typeof setTimeout> | null = null;
  const JUST_IMPORTED_MS = 6000;

  async function refreshJobs() {
    if (!dataProvider.listImports) return;
    const seq = ++refreshSeq;
    try {
      const listed = await dataProvider.listImports();
      if (seq >= appliedDataSeq) {
        appliedDataSeq = seq;
        const limit = dataProvider.importMaxFileBytes?.() ?? maxImportFileBytes;
        if (limit !== maxFileBytes) {
          maxFileBytes = limit;
          recheckSizes();
        }
        let landed = 0;
        for (const job of listed) {
          const before = previousStates.get(job.id);
          if (before && before !== "done" && job.state === "done") landed++;
        }
        if (landed > 0) {
          // A meeting just landed: the list should not wait a minute for its
          // poll to notice, and the button says so for a few seconds.
          dispatch("imported");
          justImported += landed;
          if (justImportedTimer !== null) clearTimeout(justImportedTimer);
          justImportedTimer = setTimeout(() => {
            justImported = 0;
            justImportedTimer = null;
          }, JUST_IMPORTED_MS);
        }
        previousStates = new Map(listed.map((job) => [job.id, job.state]));
        jobs = listed;
        reconcilePendingStartCheck(listed, seq);
      }
      if (seq >= latestRefreshSeq) {
        latestRefreshSeq = seq;
        jobsError = "";
      }
    } catch (error) {
      if (seq >= latestRefreshSeq) {
        latestRefreshSeq = seq;
        jobsError = error instanceof Error ? error.message : String(error);
        if (pendingStartCheck !== null) {
          if (pendingStartCheck.errorSeq !== submitErrorSeq) pendingStartCheck = null;
          else if (seq > pendingStartCheck.afterRefreshSeq && pendingStartCheck.pollsLeft > 0) pendingStartCheck.pollsLeft -= 1;
        }
      }
    } finally {
      jobsLoaded = true;
    }
    syncPolling();
  }

  function syncPolling() {
    // refreshJobs calls this before Svelte recomputes activeJobs. Read the
    // fresh jobs directly so retrying an idle job immediately restarts polling.
    const wanted =
      jobs.some((job) => !importJobTerminal(job.state)) ||
      submitting ||
      (pendingStartCheck !== null && pendingStartCheck.pollsLeft > 0);
    if (wanted && pollTimer === null) {
      // A hidden tab skips the poll: the server counts a recent poll as the
      // person watching, and does not send them a notification (#523).
      pollTimer = setInterval(() => {
        if (typeof document === "undefined" || !document.hidden) void refreshJobs();
      }, 2500);
    } else if (!wanted && pollTimer !== null) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  $: if (open) {
    // Opening refreshes once; the interval only runs while work is live.
    void refreshJobs();
  }

  // Coming back to the tab catches up at once.
  function onVisibility() {
    if (!document.hidden && pollTimer !== null) void refreshJobs();
  }

  onMount(() => {
    void refreshJobs();
    document.addEventListener("visibilitychange", onVisibility);
  });
  onDestroy(() => {
    if (typeof document !== "undefined") document.removeEventListener("visibilitychange", onVisibility);
    if (pollTimer !== null) clearInterval(pollTimer);
    if (justImportedTimer !== null) clearTimeout(justImportedTimer);
  });

  // --- what the Import button says ------------------------------------------

  // A failure is keyed by its last update, so the same attempt failing again
  // after a Retry alerts again.
  const failureKey = (job: ImportJobRecord) => `${job.id}@${job.updatedAt}`;
  const isFailure = (job: ImportJobRecord) => job.state === "failed" || job.state === "upload_failed";

  $: if (open) markFailuresSeen(jobs);

  function markFailuresSeen(list: ImportJobRecord[]) {
    let changed = false;
    for (const job of list) {
      if (isFailure(job) && !seenFailures.has(failureKey(job))) {
        seenFailures.add(failureKey(job));
        changed = true;
      }
    }
    if (changed) {
      seenFailures = seenFailures;
      persistSet(SEEN_KEY, seenFailures);
    }
  }

  $: activeJobs = jobs.filter((job) => !importJobTerminal(job.state));
  $: stagingCount = pending.filter((item) => item.status === "staging").length;
  $: unseenFailureCount = jobs.filter((job) => isFailure(job) && !seenFailures.has(failureKey(job))).length;
  $: runningCount = activeJobs.length + stagingCount;
  $: status = (
    unseenFailureCount > 0
      ? { kind: "failed", count: unseenFailureCount }
      : runningCount > 0 || submitting
        ? { kind: "running", count: Math.max(runningCount, 1) }
        : justImported > 0
          ? { kind: "done", count: justImported }
          : { kind: "idle", count: 0 }
  ) satisfies ImportStatus;
  $: dispatch("status", status);

  // --- drop & parse --------------------------------------------------------

  function acceptFiles(files: FileList | File[] | null) {
    if (!files || files.length === 0) return;
    setSubmitError("");
    for (const file of Array.from(files)) {
      const item: PendingItem = {
        key: `pf_${++keySequence}`,
        file,
        status: "parsing",
        audience: [],
        sentBytes: 0,
      };
      pending = [...pending, item];
      void parseOne(item);
    }
    // The size limit may have changed since the last list: ask again, and a
    // change rechecks these files.
    void refreshJobs();
  }

  // An administrator changed the size limit (#508): files waiting here are
  // checked against the new one, either way.
  function recheckSizes() {
    for (const item of pending) {
      if (item.status === "ready" && item.file.size > maxFileBytes) {
        patch(item.key, { status: "invalid", problem: "too_large", detail: "", limitBytes: maxFileBytes, preview: undefined });
      } else if (item.status === "invalid" && item.problem === "too_large" && item.file.size <= maxFileBytes) {
        patch(item.key, { status: "parsing", problem: undefined, limitBytes: undefined });
        void parseOne(item);
      }
    }
  }

  async function parseOne(item: PendingItem) {
    try {
      const preview = await parseImportPreview(item.file, maxFileBytes);
      // A recording Cassini already holds is not uploaded only to be refused
      // (#475). The row stays "reading" until the check answers.
      const duplicate = await duplicateProblem(preview.contentId);
      if (duplicate) {
        patch(item.key, { status: "invalid", problem: duplicate, detail: "", preview });
        return;
      }
      // An audio file starts with its name for a title and its last change
      // for a date, both editable before it is uploaded.
      const audio = preview.format === "audio"
        ? { audioTitle: preview.title, audioStart: localDateTimeValue(new Date(item.file.lastModified || Date.now())) }
        : {};
      patch(item.key, { status: "ready", preview, ...audio });
    } catch (error) {
      patch(item.key, {
        status: "invalid",
        limitBytes: maxFileBytes,
        problem: error instanceof ImportFileError ? error.problem : "unreadable",
        detail: error instanceof ImportFileError ? error.detail : error instanceof Error ? error.message : String(error),
      });
    }
  }

  // duplicateProblem says whether Cassini already holds this recording: in a
  // meeting this person can open (the catalog lists it, or the server says
  // so), or in one they cannot. A check that fails lets the file through: the
  // import checks again before it adds anything.
  async function duplicateProblem(contentId: string | undefined): Promise<"duplicate" | "duplicate_hidden" | undefined> {
    if (!contentId) return undefined;
    if (openableIds.has(contentId)) return "duplicate";
    if (!dataProvider.findImportDuplicates) return undefined;
    try {
      const found = (await dataProvider.findImportDuplicates([contentId])).find((dup) => dup.contentId === contentId);
      if (!found) return undefined;
      return found.visible ? "duplicate" : "duplicate_hidden";
    } catch (error) {
      console.warn("import: could not check whether Cassini already has this recording; the import will check", error);
      return undefined;
    }
  }

  // Asking for access to a duplicate in someone else's meeting (#475), by
  // content id: what the last ask answered, "asking" while one is out, or
  // "error" when it could not be decided.
  let accessAsks = new Map<string, ImportAccessState | "asking" | "error">();

  async function askAccess(contentId: string) {
    if (!dataProvider.askImportAccess || accessAsks.get(contentId) === "asking") return;
    accessAsks = new Map(accessAsks).set(contentId, "asking");
    let outcome: ImportAccessState | "error";
    try {
      outcome = await dataProvider.askImportAccess(contentId);
    } catch (error) {
      console.warn("import: could not ask for access to the meeting holding this recording", error);
      outcome = "error";
    }
    accessAsks = new Map(accessAsks).set(contentId, outcome);
  }

  // canAskAccess: a recording in a meeting this person cannot open, which
  // nobody has answered for yet, or whose last ask failed.
  function canAskAccess(contentId: string | undefined, asks: Map<string, string>): boolean {
    if (!contentId || !dataProvider.askImportAccess) return false;
    const state = asks.get(contentId);
    return state === undefined || state === "asking" || state === "error";
  }

  function accessLine(contentId: string | undefined, asks: Map<string, string>): string {
    switch (contentId ? asks.get(contentId) : undefined) {
      case "asked":
        return text.access_asked();
      case "already_asked":
        return text.access_already_asked();
      case "visible":
        return text.access_visible();
      case "gone":
        return text.access_gone();
      case "no_one":
        return text.access_no_one();
      case "limited":
        return text.access_limited();
      case "unavailable":
        return text.access_unavailable();
      case "error":
        return text.access_error();
    }
    return "";
  }

  function patch(key: string, changes: Partial<PendingItem>) {
    pending = pending.map((item) => (item.key === key ? { ...item, ...changes } : item));
  }

  function removePending(key: string) {
    pending = pending.filter((item) => item.key !== key);
    if (expandedKey === key) expandedKey = "";
  }

  function handleDrop(event: DragEvent) {
    event.preventDefault();
    dragOver = false;
    acceptFiles(event.dataTransfer?.files ?? null);
  }

  // --- sharing selection ----------------------------------------------------

  // A meeting is shared exactly when someone besides the importer is on it:
  // removing the last person makes it private again.
  function addSharee(key: string, sharee: ImportSharee) {
    const item = pending.find((candidate) => candidate.key === key);
    if (!item || item.audience.some((have) => have.type === sharee.type && have.id === sharee.id)) return;
    patch(key, { audience: [...item.audience, sharee] });
  }

  function removeSharee(key: string, sharee: ImportSharee) {
    const item = pending.find((candidate) => candidate.key === key);
    if (!item) return;
    patch(key, { audience: item.audience.filter((have) => !(have.type === sharee.type && have.id === sharee.id)) });
  }

  // Adds one person to every meeting still waiting to be imported.
  function addShareeToAll(sharee: ImportSharee) {
    pending = pending.map((item) =>
      item.status === "ready" && !item.audience.some((have) => have.type === sharee.type && have.id === sharee.id)
        ? { ...item, audience: [...item.audience, sharee] }
        : item,
    );
  }

  $: text = $LL.viewer.browse.import;
  $: fileProblemText = {
    empty: text.file_empty,
    too_large: (limitBytes = maxFileBytes) => text.file_too_large({ limit: formatImportFileLimit(limitBytes) }),
    unreadable: text.file_unreadable,
    not_cassini: text.not_a_meeting,
    newer: text.file_newer,
    damaged: text.file_damaged,
    duplicate: text.file_duplicate,
    duplicate_hidden: text.file_duplicate_hidden,
  } satisfies Record<ImportFileProblem, (limitBytes?: number) => string>;

  $: shareeGroups = [
    { type: "user", heading: text.group_people() },
    { type: "group", heading: text.group_groups() },
    { type: "circle", heading: text.group_teams() },
  ] satisfies Array<{ type: ImportSharee["type"]; heading: string }>;

  // --- submit ---------------------------------------------------------------

  $: readyCount = pending.filter((item) => item.status === "ready").length;
  // What is wrong with an audio row's title or date, if anything; such a row
  // holds the import back until it is fixed.
  function audioProblem(item: PendingItem): string {
    if (item.preview?.format !== "audio") return "";
    const title = audioTitleProblem(item.audioTitle ?? "");
    if (title === "empty") return text.audio_title_empty();
    if (title === "too_long") return text.audio_title_too_long();
    if (audioRecordedAtUTC(item.audioStart ?? "") === null) return text.audio_start_invalid();
    return "";
  }
  $: blocked = pending.some((item) => item.status === "ready" && audioProblem(item) !== "");
  $: skippedCount = pending.filter((item) => item.status === "invalid").length;

  const DEFINITIVE_START_REFUSAL_CODES = new Set([
    "import_busy",
    "import_too_large",
    "import_add_again",
    "import_uploading",
    "import_cancel_too_late",
  ]);

  // Only timeouts, uncoded 5xx gateway errors, and transport failures leave it
  // uncertain whether the server queued the staged file; explicit refusals
  // (409, 400, coded 503 import_busy before taking the lock, etc.) never commit late.
  function isUncertainStartFailure(error: unknown): boolean {
    if (typeof error === "object" && error !== null) {
      const code = (error as { errorCode?: unknown }).errorCode;
      if (typeof code === "string") {
        if (DEFINITIVE_START_REFUSAL_CODES.has(code)) return false;
        if (code === "import_timed_out") return true;
      }
      const status = (error as { status?: unknown }).status;
      if (typeof status === "number" && status > 0) {
        return status === 408 || status >= 500;
      }
    }
    return true;
  }

  async function submit() {
    if (submitting || readyCount === 0 || blocked) return;
    if (!dataProvider.stageImportUpload || !dataProvider.startImports) return;
    submitting = true;
    expandedKey = "";
    syncPolling();
    let ownErrorSeq = setSubmitError("");
    // The batch can outlive the sheet. Guard the work this tab still owns,
    // not the server jobs we continue to poll after the last handoff.
    const warnBeforeLeaving = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = true; // Older browsers use this to request their native prompt.
    };
    window.addEventListener("beforeunload", warnBeforeLeaving);
    const uncertainStarts = new Set<string>();
    let definitiveError = "";
    try {
      for (const item of pending.filter((candidate) => candidate.status === "ready")) {
        patch(item.key, { status: "staging", sentBytes: 0 });
        let stagedPath = "";
        try {
          // Sharing travels with the registration, so a retry of this attempt
          // reuses it; the submit below names the staged path only.
          const sharing = {
            share: item.audience.length > 0,
            audience: item.audience.map(({ type, id, label }) => ({ type, id, label })),
          };
          // An audio file is built into a meeting with the title and start
          // entered above; the server checks them again.
          const audio = item.preview?.format === "audio"
            ? { title: cleanAudioTitle(item.audioTitle ?? ""), recordedAt: audioRecordedAtUTC(item.audioStart ?? "") || undefined }
            : undefined;
          stagedPath = await dataProvider.stageImportUpload(item.file, (sent) => {
            patch(item.key, { sentBytes: sent });
          }, sharing, audio);
          // This upload is already durable. Queue it independently so a large
          // selection cannot upload fully and then hit the 50-file batch cap.
          removePending(item.key);
          await dataProvider.startImports([{ stagedPath }]);
        } catch (error) {
          const message = error instanceof Error ? error.message : String(error);
          ownErrorSeq = setSubmitError(message);
          if (stagedPath !== "" && isUncertainStartFailure(error)) {
            uncertainStarts.add(stagedPath);
          } else {
            definitiveError = message;
            if (stagedPath === "") {
              if (error instanceof Error && "importJobId" in error) removePending(item.key);
              else patch(item.key, {
                status: "failed",
                reason: message,
              });
            }
          }
        }
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      definitiveError = message;
      ownErrorSeq = setSubmitError(message);
    } finally {
      window.removeEventListener("beforeunload", warnBeforeLeaving);
      submitting = false;
      syncPolling();
    }
    if (uncertainStarts.size > 0 && submitErrorSeq === ownErrorSeq) {
      pendingStartCheck = {
        errorSeq: ownErrorSeq,
        paths: [...uncertainStarts],
        fallbackError: definitiveError,
        pollsLeft: PENDING_START_POLLS + 1,
        afterRefreshSeq: refreshSeq,
      };
    }
    await refreshJobs();
  }

  // If startImports timed out after the server already queued or ran the upload,
  // a subsequent list refresh sees it past "staged" and clears that submission's
  // warning (or preserves/restores a definitive refusal from the same batch).
  // A "staged" snapshot keeps polling briefly (pollsLeft) in case the server
  // commits shortly after the client timed out, then stops polling while still
  // allowing any later refresh to clear the warning if it moves forward.
  function reconcilePendingStartCheck(listed: ImportJobRecord[], seq: number) {
    if (pendingStartCheck === null) return;
    if (pendingStartCheck.errorSeq !== submitErrorSeq) {
      pendingStartCheck = null;
      return;
    }
    const allStarted = pendingStartCheck.paths.every((path) =>
      listed.some((job) => job.stagedPath === path && job.state !== "staged" && job.state !== "uploading" && job.state !== "upload_failed"),
    );
    if (allStarted) {
      const fallback = pendingStartCheck.fallbackError;
      pendingStartCheck = null;
      setSubmitError(fallback);
      return;
    }
    const stillWaiting = pendingStartCheck.paths.some((path) => {
      const match = listed.find((job) => job.stagedPath === path);
      if (!match) return seq <= pendingStartCheck!.afterRefreshSeq;
      return match.state === "uploading" || (match.state === "staged" && match.stagingState !== "removed");
    });
    if (!stillWaiting) {
      pendingStartCheck.pollsLeft = 0;
      return;
    }
    if (seq > pendingStartCheck.afterRefreshSeq && pendingStartCheck.pollsLeft > 0) {
      pendingStartCheck.pollsLeft -= 1;
    }
  }

  // --- recent imports -------------------------------------------------------

  // "Finished" is everything settled that needs nothing more from you: done,
  // canceled, and failures nothing can be done about.
  const finished = (job: ImportJobRecord) => job.state === "done" || job.state === "canceled" || dismissable(job);
  $: shownJobs = jobs.filter((job) => !(finished(job) && cleared.has(job.id)));
  $: clearableCount = jobs.filter((job) => finished(job) && !cleared.has(job.id)).length;
  // Before anything is dropped or imported, the sheet explains itself and the
  // drop zone is large; after, both step back for the lists.
  $: compact = pending.length > 0 || shownJobs.length > 0;

  function clearFinished() {
    for (const job of jobs) {
      if (finished(job)) cleared.add(job.id);
    }
    cleared = cleared;
    persistSet(CLEARED_KEY, cleared);
  }

  type RowAction = "retrying" | "removing" | "canceling";
  let busyActions = new Map<string, RowAction>();

  function setBusyAction(id: string, action: RowAction | null) {
    if (action === null) busyActions.delete(id);
    else busyActions.set(id, action);
    busyActions = new Map(busyActions);
  }

  function busyActionLabel(action: RowAction): string {
    switch (action) {
      case "removing":
        return text.removing();
      case "canceling":
        return text.canceling();
      default:
        return $LL.common.action.retrying();
    }
  }

  async function cancelJob(job: ImportJobRecord) {
    if (!dataProvider.cancelImport || busyActions.has(job.id)) return;
    setBusyAction(job.id, "canceling");
    try {
      await dataProvider.cancelImport(job.id);
      setSubmitError("");
    } catch (error) {
      setSubmitError(error instanceof Error ? error.message : String(error));
    } finally {
      await refreshJobs();
      setBusyAction(job.id, null);
    }
  }

  async function retryJob(job: ImportJobRecord) {
    if (!dataProvider.retryImport || busyActions.has(job.id)) return;
    setBusyAction(job.id, "retrying");
    try {
      await dataProvider.retryImport(job.id);
      setSubmitError("");
      cleared.delete(job.id);
      persistSet(CLEARED_KEY, cleared);
    } catch (error) {
      setSubmitError(error instanceof Error ? error.message : String(error));
    } finally {
      await refreshJobs();
      setBusyAction(job.id, null);
    }
  }

  async function removeJob(job: ImportJobRecord) {
    if (!dataProvider.removeImport || busyActions.has(job.id)) return;
    setBusyAction(job.id, "removing");
    try {
      await dataProvider.removeImport(job.id);
      setSubmitError("");
    } catch (error) {
      setSubmitError(error instanceof Error ? error.message : String(error));
    } finally {
      await refreshJobs();
      setBusyAction(job.id, null);
    }
  }

  interface DuplicateCandidate {
    id: string;
    contentId?: string;
    expectedBytes?: number;
    done: boolean;
  }

  interface DuplicateCandidateIndex {
    byContentId: Map<string, DuplicateCandidate[]>;
    bySource: Map<string, DuplicateCandidate[]>;
    byTitle: Map<string, DuplicateCandidate[]>;
  }

  function pushCandidate(map: Map<string, DuplicateCandidate[]>, key: string, entry: DuplicateCandidate) {
    if (!key) return;
    const list = map.get(key);
    if (list) list.push(entry);
    else map.set(key, [entry]);
  }

  function buildDuplicateIndex(allJobs: ImportJobRecord[]): DuplicateCandidateIndex {
    const index: DuplicateCandidateIndex = {
      byContentId: new Map(),
      bySource: new Map(),
      byTitle: new Map(),
    };
    for (const candidate of allJobs) {
      const done = candidate.state === "done";
      const active = !importJobTerminal(candidate.state) && candidate.state !== "uploading";
      if (!done && !active) continue;
      const entry: DuplicateCandidate = {
        id: candidate.id,
        contentId: candidate.contentId,
        expectedBytes: candidate.expectedBytes,
        done,
      };
      if (candidate.contentId) pushCandidate(index.byContentId, candidate.contentId, entry);
      pushCandidate(index.bySource, candidate.sourceName.trim().toLowerCase(), entry);
      pushCandidate(index.byTitle, (candidate.audioTitle ?? "").trim().toLowerCase(), entry);
    }
    return index;
  }

  $: duplicateIndex = buildDuplicateIndex(jobs);

  // Explains what Retry and Remove will do on an "Uploaded, not started" row,
  // calling out when the staged upload was swept or when a matching import ran.
  function stagedHint(job: ImportJobRecord, index: DuplicateCandidateIndex): string {
    if (job.state !== "staged") return "";
    if (job.stagingState === "removed") return text.staged_removed_hint();
    let sawDone = false;
    let sawActive = false;
    const consider = (entries: DuplicateCandidate[] | undefined, matchedByContentId: boolean) => {
      if (!entries) return;
      for (const entry of entries) {
        if (entry.id === job.id) continue;
        if (!matchedByContentId) {
          if (job.contentId && entry.contentId) continue;
          if (job.expectedBytes && entry.expectedBytes && job.expectedBytes !== entry.expectedBytes) continue;
        }
        if (entry.done) sawDone = true;
        else sawActive = true;
      }
    };
    if (job.contentId) {
      consider(index.byContentId.get(job.contentId), true);
    }
    consider(index.bySource.get(job.sourceName.trim().toLowerCase()), false);
    consider(index.byTitle.get((job.audioTitle ?? "").trim().toLowerCase()), false);
    if (sawDone) return text.staged_duplicate_hint();
    if (sawActive) return text.staged_active_hint();
    return text.staged_hint();
  }

  const isCLI = (job: ImportJobRecord) => job.origin === "cli" || job.stagedPath.startsWith("local:");
  // A file the server found invalid, or already holds, would fail the same
  // way again.
  const refusedForGood = new Set(["invalid_file", "duplicate", "duplicate_hidden"]);
  const canRetry = (job: ImportJobRecord) =>
    !isCLI(job) && (job.state === "failed" || job.state === "canceled" || job.state === "staged") && job.stagingState !== "removed" &&
    !(job.state === "failed" && refusedForGood.has(job.errorCode ?? ""));
  const canRemove = (job: ImportJobRecord) =>
    !!dataProvider.removeImport &&
    (job.state === "upload_failed" || job.state === "failed" || job.state === "canceled" || job.state === "staged") &&
    job.stagedPath.startsWith(".CassiniImports/");
  // A settled row with nothing to do on it (a server-side import, or one whose
  // upload was swept) can only be dismissed, which hides it in this browser.
  const dismissable = (job: ImportJobRecord) =>
    importJobTerminal(job.state) && job.state !== "done" && !canRetry(job) && !canRemove(job);

  // Rows whose Details are open.
  let detailsOpen = new Set<string>();
  function toggleDetails(id: string) {
    if (detailsOpen.has(id)) detailsOpen.delete(id);
    else detailsOpen.add(id);
    detailsOpen = detailsOpen;
  }

  function dismiss(job: ImportJobRecord) {
    cleared.add(job.id);
    cleared = cleared;
    persistSet(CLEARED_KEY, cleared);
  }

  // What a running row says: where it waits, then fetching and checking, and
  // the operator's later stages as one step, the meeting being added.
  function runningLabel(job: ImportJobRecord): string {
    switch (importRunningStage(job)) {
      case "uploading":
        return text.running_uploading();
      case "waiting":
        return text.running_waiting();
      case "queued":
        return text.running_queued({ count: job.queuePosition ?? 0 });
      case "fetching":
        return text.running_fetching();
      case "checking":
        return text.running_checking();
      case "preparing":
        return text.running_preparing_audio();
      case "waiting_for_recording":
        return text.running_waiting_for_recording();
      case "waiting_for_transcription":
        return text.running_waiting_for_transcription();
      case "transcribing":
        return text.running_transcribing();
      default:
        return text.running_adding();
    }
  }

  // One plain line per settled row. The operator's own error text is for
  // diagnosis, so it sits behind Details rather than in the row.
  function settledLine(job: ImportJobRecord): string {
    switch (job.state) {
      case "upload_failed":
        return text.settled_upload_failed();
      case "failed":
        switch (job.errorCode) {
          case "disk_short":
            return text.failed_disk_short();
          case "stalled":
            return text.failed_stalled();
          case "timed_out":
            return text.failed_timed_out();
          case "invalid_file":
            return job.kind === "audio" ? text.failed_invalid_audio() : text.failed_invalid_file();
          case "duplicate":
            return text.failed_duplicate();
          case "duplicate_hidden":
            return text.failed_duplicate_hidden();
        }
        return isCLI(job) ? text.settled_server_failed() : text.settled_failed();
      case "staged":
        return text.settled_staged();
      case "canceled":
        return text.settled_canceled();
      default:
        return job.kind === "audio" ? text.settled_created() : text.settled_imported();
    }
  }

  function stagingPercent(item: PendingItem): number {
    if (item.file.size <= 0) return 0;
    return Math.min(100, Math.round((item.sentBytes / item.file.size) * 100));
  }

  function previewLine(preview: ImportPreview): string {
    if (preview.format === "audio") return text.preview_audio();
    const parts = [
      preview.hasAudio ? "" : text.preview_transcript_only(),
      formatImportDate(preview.dateLabel),
      formatImportDuration(preview.durationMs),
    ];
    const speakers = preview.speakerCount;
    if (speakers > 0) parts.push(text.preview_speakers({ count: speakers }));
    const tags = preview.tagCount;
    if (tags > 0) parts.push(text.preview_tags({ count: tags }));
    if (preview.hasSummary) parts.push(text.preview_summary());
    return parts.filter(Boolean).join(" · ");
  }

  const canSearchSharees = typeof dataProvider.searchImportSharees === "function";
  const searchSharees = (query: string) =>
    dataProvider.searchImportSharees ? dataProvider.searchImportSharees(query) : Promise.resolve([]);
</script>

<div class="import-panel">
  <header class="import-head">
    <h2 class="text-[17px] font-semibold">{text.title()}</h2>
    <button type="button" class="btn btn-ghost btn-square btn-sm" aria-label={text.close()} on:click={() => dispatch("close")}>
      <X size={18} aria-hidden="true" />
    </button>
  </header>

  {#if !compact}
    <p class="import-intro">
      {text.intro()}
    </p>
  {/if}

  <div
    class="import-drop"
    class:import-drop-compact={compact}
    class:drag-over={dragOver}
    role="region"
    aria-label={text.drop_label()}
    on:dragover|preventDefault={() => (dragOver = true)}
    on:dragleave={() => (dragOver = false)}
    on:drop={handleDrop}
  >
    <CloudUpload size={compact ? 20 : 32} aria-hidden="true" />
    <span class="import-drop-label">{compact ? text.drop_more() : text.drop_here()}</span>
    <button type="button" class="btn btn-sm" on:click={() => fileInput.click()}>{text.choose_files()}</button>
    <input
      bind:this={fileInput}
      id="import-file-input"
      type="file"
      multiple
      accept={importAcceptTypes}
      class="hidden"
      on:change={(event) => {
        acceptFiles(event.currentTarget.files);
        event.currentTarget.value = "";
      }}
    />
  </div>

  {#if !compact}
    <p class="import-note">
      {text.note()}
    </p>
  {/if}

  <div class="import-body">
    {#if pending.length > 0}
      {#if readyCount > 1 && canSearchSharees}
        <div class="import-bulk">
          <span>{text.share_all_with()}</span>
          <ShareePicker search={searchSharees} wide on:pick={(event) => addShareeToAll(event.detail)} placeholder={text.share_all_placeholder()} />
        </div>
      {/if}

      <ul class="import-list" aria-label={text.files_label()}>
        {#each pending as item (item.key)}
          {@const bad = item.status === "invalid" || item.status === "failed"}
          {@const expanded = expandedKey === item.key && item.status === "ready"}
          <li class="import-item" class:import-item-error={bad}>
            <div class="import-row">
              {#if bad}
                <CircleAlert size={16} class="text-error flex-none" aria-hidden="true" />
              {:else if item.preview?.format === "json"}
                <FileText size={16} class="opacity-60 flex-none" aria-hidden="true" />
              {:else}
                <FileAudio size={16} class="opacity-60 flex-none" aria-hidden="true" />
              {/if}
              <div class="import-text">
                <span class="import-title">{item.preview?.title ?? item.file.name}</span>
                {#if item.status === "invalid"}
                  <!-- The parser's sentence is precise but technical; it stays
                       on hover for whoever needs it. -->
                  <span class="import-meta import-meta-error" title={item.detail || undefined}>{fileProblemText[item.problem ?? "damaged"](item.limitBytes)}</span>
                {:else if bad}
                  <span class="import-meta import-meta-error">{item.reason}</span>
                {:else if item.status === "parsing"}
                  <span class="import-meta">{text.reading()}</span>
                {:else if item.status === "staging"}
                  <span class="import-meta">{text.uploading_percent({ percent: stagingPercent(item) })}</span>
                  <progress class="progress progress-primary import-bar" value={stagingPercent(item)} max="100"></progress>
                {:else if item.preview}
                  <span class="import-meta">{previewLine(item.preview)}</span>
                {/if}
                {#if item.status === "ready" && item.preview?.format === "audio"}
                  {@const problem = audioProblem(item)}
                  <div class="import-audio">
                    <label class="import-audio-field">
                      <span>{text.audio_title_label()}</span>
                      <input
                        class="input input-bordered input-sm"
                        type="text"
                        value={item.audioTitle ?? ""}
                        aria-invalid={problem !== "" && audioTitleProblem(item.audioTitle ?? "") !== ""}
                        on:input={(event) => patch(item.key, { audioTitle: event.currentTarget.value })}
                      />
                    </label>
                    <label class="import-audio-field">
                      <span>{text.audio_start_label()}</span>
                      <input
                        class="input input-bordered input-sm"
                        type="datetime-local"
                        value={item.audioStart ?? ""}
                        max={localDateTimeValue(new Date())}
                        on:input={(event) => patch(item.key, { audioStart: event.currentTarget.value })}
                      />
                    </label>
                    {#if problem}<span class="import-meta import-meta-error" role="alert">{problem}</span>{/if}
                  </div>
                {/if}
              </div>
              {#if item.status === "ready"}
                <button
                  type="button"
                  class="import-pill"
                  class:import-pill-on={item.audience.length > 0}
                  aria-expanded={expanded}
                  on:click={() => (expandedKey = expanded ? "" : item.key)}
                >
                  {#if item.audience.length > 0}
                    <Users size={12} aria-hidden="true" /> {text.shared()}
                  {:else}
                    <Lock size={12} aria-hidden="true" /> {text.only_me()}
                  {/if}
                  {#if expanded}<ChevronUp size={12} aria-hidden="true" />{:else}<ChevronDown size={12} aria-hidden="true" />{/if}
                </button>
              {/if}
              {#if item.status === "invalid" && item.problem === "duplicate" && item.preview?.contentId && openableIds.has(item.preview.contentId)}
                <button type="button" class="import-link" on:click={() => dispatch("openMeeting", item.preview?.contentId ?? "")}>{text.open()}</button>
              {/if}
              {#if item.status === "invalid" && item.problem === "duplicate_hidden" && item.preview?.contentId}
                {@const contentId = item.preview.contentId}
                {#if accessLine(contentId, accessAsks)}<span class="import-meta" role="status">{accessLine(contentId, accessAsks)}</span>{/if}
                {#if canAskAccess(contentId, accessAsks)}
                  <button type="button" class="import-link" disabled={accessAsks.get(contentId) === "asking"} on:click={() => void askAccess(contentId)}>{text.ask_access()}</button>
                {/if}
              {/if}
              {#if item.status !== "staging"}
                <button type="button" class="btn btn-ghost btn-square btn-xs" aria-label={text.remove_named({ name: item.file.name })} on:click={() => removePending(item.key)}>
                  <X size={14} aria-hidden="true" />
                </button>
              {/if}
            </div>

            {#if expanded}
              <div class="import-share">
                {#if canSearchSharees}
                  <ShareePicker search={searchSharees} wide on:pick={(event) => addSharee(item.key, event.detail)} placeholder={text.add_sharee_placeholder()} />
                {/if}
                {#each shareeGroups as group (group.type)}
                  {@const members = item.audience.filter((sharee) => sharee.type === group.type)}
                  {#if group.type === "user" || members.length > 0}
                    <div class="import-share-heading">{group.heading}</div>
                    {#if group.type === "user"}
                      <div class="import-share-row"><span>{text.you()}</span><span class="opacity-60 text-xs">{text.importer()}</span></div>
                    {/if}
                    {#each members as sharee (sharee.type + sharee.id)}
                      <div class="import-share-row">
                        <span class="truncate">{sharee.label}</span>
                        <button type="button" class="btn btn-ghost btn-square btn-xs" aria-label={text.remove_named({ name: sharee.label })} on:click={() => removeSharee(item.key, sharee)}>
                          <X size={12} aria-hidden="true" />
                        </button>
                      </div>
                    {/each}
                  {/if}
                {/each}
              </div>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}

    {#if submitError}
      <div role="alert" class="alert alert-warning alert-soft py-2 text-sm import-alert">
        <span>{submitError}</span>
        <button type="button" class="btn btn-ghost btn-square btn-xs" aria-label={$LL.common.action.dismiss()} on:click={() => setSubmitError("")}>
          <X size={14} aria-hidden="true" />
        </button>
      </div>
    {/if}
    {#if jobsError}
      <div role="alert" class="alert alert-warning alert-soft py-2 text-sm import-alert">
        <span>{jobsError}</span>
        <button type="button" class="import-link" on:click={() => void refreshJobs()}>{$LL.common.action.try_again()}</button>
      </div>
    {/if}

    {#if jobsLoaded && shownJobs.length > 0}
      <section aria-label={text.recent_heading()} class="import-recent">
        <div class="import-recent-head">
          <h3>{text.recent_heading()}</h3>
          {#if clearableCount > 0}
            <button type="button" class="import-link import-link-quiet" on:click={clearFinished}>{text.clear_finished()}</button>
          {/if}
        </div>
        <ul class="import-list">
          {#each shownJobs as job (job.id)}
            {@const fromCLI = isCLI(job)}
            {@const running = !importJobTerminal(job.state)}
            <!-- A duplicate opens the meeting that already holds its recording. -->
            {@const canOpen = (job.state === "done" || (job.state === "failed" && job.errorCode === "duplicate")) && !!job.contentId && openableIds.has(job.contentId)}
            {@const busy = busyActions.get(job.id)}
            {@const hint = stagedHint(job, duplicateIndex)}
            <li class="import-item" class:import-item-error={isFailure(job)}>
              <div class="import-row">
                {#if isFailure(job)}
                  <CircleAlert size={15} class="text-error flex-none" aria-hidden="true" />
                {:else if job.state === "done"}
                  <Check size={15} class="text-success flex-none" aria-hidden="true" />
                {/if}
                <div class="import-text">
                  <span class="import-title">{job.audioTitle || job.sourceName}</span>
                  {#if running}
                    <span class="import-meta">{runningLabel(job)}</span>
                    <!-- Only work in progress gets a bar: a queued row is waiting. -->
                    {#if job.state !== "queued"}
                      <progress class="progress progress-primary import-bar"></progress>
                    {/if}
                  {:else if isFailure(job)}
                    <span class="import-meta">
                      <span class="text-error">{settledLine(job)}</span>
                      {#if job.error}
                        ·
                        <button type="button" class="import-link import-link-quiet" aria-expanded={detailsOpen.has(job.id)} on:click={() => toggleDetails(job.id)}>{text.details()}</button>
                      {/if}
                    </span>
                  {:else}
                    <!-- A settled row says how it is (or would be) shared, and
                         who that means on hover — a retry imports with exactly this. -->
                    {@const sharing = describeImportSharing(job)}
                    <span class="import-meta">
                      {settledLine(job)}{job.format === "json" ? ` · ${text.transcript_only_suffix()}` : ""} ·
                      <span class="import-sharing" title={sharing.title}>{sharing.line}</span>
                    </span>
                    {#if hint && !busy}
                      <span class="import-hint">{hint}</span>
                    {/if}
                  {/if}
                </div>
                <span class="import-actions">
                  {#if busy}
                    <span class="import-busy" role="status">{busyActionLabel(busy)}</span>
                  {:else}
                    <!-- Indexing comes after the meeting is added and shared: too late to cancel. -->
                    {#if running && !fromCLI && job.state !== "uploading" && job.state !== "indexing"}
                      <button type="button" class="btn btn-ghost btn-square btn-xs" aria-label={text.cancel_named({ name: job.sourceName })} on:click={() => void cancelJob(job)}>
                        <X size={14} aria-hidden="true" />
                      </button>
                    {/if}
                    {#if canRetry(job)}
                      <button type="button" class="import-link" on:click={() => void retryJob(job)}>{$LL.common.action.retry()}</button>
                    {/if}
                    {#if canRemove(job)}
                      <button type="button" class="import-link import-link-quiet" title={text.remove_title()} on:click={() => void removeJob(job)}>{$LL.common.action.remove()}</button>
                    {/if}
                    {#if canOpen}
                      <button type="button" class="import-link" on:click={() => dispatch("openMeeting", job.contentId ?? "")}>{text.open()}</button>
                    {/if}
                    {#if job.state === "failed" && job.errorCode === "duplicate_hidden" && job.contentId}
                      {@const contentId = job.contentId}
                      {#if accessLine(contentId, accessAsks)}<span class="import-meta" role="status">{accessLine(contentId, accessAsks)}</span>{/if}
                      {#if canAskAccess(contentId, accessAsks)}
                        <button type="button" class="import-link" disabled={accessAsks.get(contentId) === "asking"} on:click={() => void askAccess(contentId)}>{text.ask_access()}</button>
                      {/if}
                    {/if}
                    {#if dismissable(job)}
                      <button type="button" class="import-link import-link-quiet" title={text.dismiss_title()} on:click={() => dismiss(job)}>{$LL.common.action.dismiss()}</button>
                    {/if}
                  {/if}
                </span>
              </div>
              {#if detailsOpen.has(job.id) && job.error}
                <p class="import-details">{job.error}</p>
              {/if}
            </li>
          {/each}
        </ul>
      </section>
    {/if}
  </div>

  {#if readyCount > 0}
    <footer class="import-foot">
      <span>{skippedCount > 0 ? text.ready_skipped({ count: readyCount, skipped: skippedCount }) : text.ready({ count: readyCount })}</span>
      <button type="button" class="btn btn-primary" disabled={submitting || blocked} on:click={() => void submit()}>
        {submitting ? text.importing() : text.import_meetings({ count: readyCount })}
      </button>
    </footer>
  {/if}
</div>

<style>
  .import-panel {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 0;
  }
  .import-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 14px 12px 4px 20px;
  }
  .import-intro {
    padding: 0 20px 16px;
    font-size: 0.875rem;
    line-height: 1.5;
    color: color-mix(in oklch, var(--color-base-content) 68%, transparent);
  }
  .import-note {
    padding: 14px 20px 0;
    font-size: 0.75rem;
    line-height: 1.5;
    color: color-mix(in oklch, var(--color-base-content) 60%, transparent);
  }
  .import-drop {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 12px;
    margin: 0 20px;
    padding: 32px 16px;
    border: 2px dashed color-mix(in oklch, var(--color-primary) 55%, transparent);
    border-radius: var(--radius-box, 12px);
    color: var(--color-primary);
    background: color-mix(in oklch, var(--color-primary) 6%, transparent);
    text-align: center;
  }
  .import-drop-compact {
    flex-direction: row;
    gap: 10px;
    margin-top: 8px;
    padding: 8px 8px 8px 14px;
    text-align: left;
  }
  .import-drop-label {
    font-weight: 600;
    color: var(--color-base-content);
  }
  .import-drop-compact .import-drop-label {
    flex: 1;
    font-weight: 500;
    font-size: 0.8125rem;
  }
  .import-drop.drag-over {
    border-color: var(--color-primary);
    background: color-mix(in oklch, var(--color-primary) 14%, transparent);
  }
  .import-body {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    overscroll-behavior: contain;
    padding: 16px 20px 24px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .import-bulk {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 0.8125rem;
    color: color-mix(in oklch, var(--color-base-content) 68%, transparent);
  }
  .import-bulk :global(.sharee-picker) {
    flex: 1;
  }
  .import-list {
    border: 1px solid var(--color-base-300);
    border-radius: calc(var(--radius-box, 12px) - 2px);
    background: var(--color-base-200);
  }
  .import-item + .import-item {
    border-top: 1px solid var(--color-base-300);
  }
  .import-row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 9px 8px 9px 12px;
  }
  .import-audio {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 12px;
    margin-top: 6px;
  }
  .import-audio-field {
    display: flex;
    flex-direction: column;
    gap: 2px;
    font-size: 0.75rem;
    min-width: 0;
    flex: 1 1 12rem;
  }
  .import-audio-field input {
    width: 100%;
  }
  .import-text {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .import-title {
    font-weight: 600;
    font-size: 0.84375rem;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .import-meta {
    font-size: 0.75rem;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .import-meta-error {
    white-space: normal;
  }
  .import-meta-error {
    color: var(--color-error);
  }
  .import-hint {
    margin-top: 2px;
    font-size: 0.75rem;
    line-height: 1.4;
    color: color-mix(in oklch, var(--color-base-content) 72%, transparent);
    white-space: normal;
  }
  .import-alert {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 8px;
  }
  .import-alert span {
    flex: 1;
    min-width: 0;
  }
  .import-busy {
    font-size: 0.75rem;
    font-weight: 500;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
  }
  .import-bar {
    height: 3px;
    margin-top: 5px;
  }
  .import-pill {
    flex: none;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    height: 26px;
    padding: 0 6px 0 8px;
    border: 1px solid var(--color-base-300);
    border-radius: var(--radius-field, 0.5rem);
    background: var(--color-base-100);
    font-size: 0.75rem;
    cursor: pointer;
  }
  .import-pill-on {
    border-color: color-mix(in oklch, var(--color-primary) 50%, transparent);
    background: color-mix(in oklch, var(--color-primary) 10%, var(--color-base-100));
  }
  .import-share {
    margin: 0 8px 10px 38px;
    padding: 8px;
    border: 1px solid var(--color-base-300);
    border-radius: var(--radius-field, 0.5rem);
    background: var(--color-base-100);
  }
  .import-share-heading {
    padding: 8px 4px 2px;
    font-size: 0.6875rem;
    font-weight: 600;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    color: color-mix(in oklch, var(--color-base-content) 60%, transparent);
  }
  .import-share-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 26px;
    padding: 0 0 0 4px;
    font-size: 0.8125rem;
  }
  .import-recent {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .import-recent-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 0 2px;
  }
  .import-recent-head h3 {
    font-size: 0.75rem;
    font-weight: 600;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
  }
  .import-actions {
    flex: none;
    display: flex;
    align-items: center;
    gap: 12px;
    padding-right: 4px;
  }
  .import-link {
    padding: 0;
    border: 0;
    background: transparent;
    font-size: 0.75rem;
    font-weight: 600;
    color: var(--color-primary);
    cursor: pointer;
  }
  .import-link-quiet {
    font-weight: 500;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
  }
  .import-details {
    margin: 0 12px 10px 37px;
    padding: 6px 8px;
    border-radius: 6px;
    background: var(--color-base-100);
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 0.6875rem;
    line-height: 1.5;
    overflow-wrap: anywhere;
    color: color-mix(in oklch, var(--color-base-content) 70%, transparent);
  }
  .import-sharing {
    text-decoration: underline dotted;
    text-underline-offset: 3px;
    cursor: help;
  }
  .import-foot {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 14px 20px;
    border-top: 1px solid var(--color-base-300);
    font-size: 0.75rem;
    color: color-mix(in oklch, var(--color-base-content) 65%, transparent);
  }
  .import-foot span {
    flex: 1;
  }
</style>
