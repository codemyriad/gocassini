// Operator settings: the publish pipeline, AI providers and models, retention and recording access.
//
// Keys are grouped by component or module, in snake_case. See docs/translations.md.
const settings = {
  // Operator › Publish pipeline: every step between a call ending and the meeting being published.
  pipeline: {
    heading: "Publish pipeline",
    intro: "Every step between the call ending and the meeting being published. These apply to every room.",
    loading: "Loading settings…",
    unavailable: "Settings aren't available.",
    after_meeting: "After each meeting",
    // Small uppercase label over the strip of saved settings.
    current: "Current",
    current_title: "The saved settings new recordings get",
    strip_label: "Current settings",
    // The four steps, as named on the strip's boxes. Short.
    chip_transcribe: "Transcribe",
    chip_summarise: "Summarise",
    chip_publish: "Publish",
    chip_retention: "Media retention",
    // Step 1: transcription.
    transcription_label: "Transcription settings",
    transcript_heading: "Transcript",
    tiers_label: "What transcribes recordings",
    off: "Off",
    off_description: "Recordings are published without a transcript.",
    // Quality tiers (their names are app.quality). The names also fill {tier}
    // in the sentences below.
    quality_fast_description: "Fastest transcription, lower accuracy.",
    quality_balanced_description: "Default — good accuracy at reasonable speed.",
    // fp32 is a model precision; keep it.
    quality_best_description: "Highest accuracy (fp32), slowest.",
    // The line under the step heading. {tier} is a quality tier's name (Fast, Balanced, Best).
    lead_downloading: "Downloading the {tier} model. Transcription turns on when it finishes.",
    lead_off: "Nothing is transcribed. Install and pick a model to turn transcription on.",
    lead_on_unsaved: "Transcription is on. Save to apply it to new recordings.",
    lead_switched: "Now transcribing with the {tier} model. Save to apply it.",
    lead_switched_unnamed: "Now transcribing with the chosen model. Save to apply it.",
    lead_tier: "Transcribing every recording with the {tier} model.",
    lead_on: "Transcription is on.",
    gpu_same_model: "On the GPU, every quality setting uses the same full-precision model, so this only changes transcription on the CPU.",
    // {error} is why, a sentence of its own.
    inventory_refresh_failed: "Cannot refresh model status: {error}",
    loading_inventory: "Loading model inventory…",
    // {pack} and {import} are the commands "zirmeto-nc models pack" and "zirmeto-nc models import", drawn as code.
    downloads_disabled: "Downloads are disabled. Prepare a package with {pack} on a connected machine, copy it here, and run {import} inside this server's Zirmeto runtime. Imported models appear here automatically.",
    transcript_only_without: "Saved settings publish transcript-only meetings with no transcript. Save to publish the audio instead.",
    // Where transcription runs, used as {where} in the sentences below
    // ("Transcription runs on the CPU."). Include the preposition your
    // language needs.
    runs_on_gpu: "on the GPU (CUDA)",
    runs_on_cpu: "on the CPU",
    runs_on_cpu_no_gpu: "on the CPU (no GPU found)",
    // The step's footer. {model} is a speech model's name, in bold; {where} is one of the runs_on_* phrases; {percent} is 0–100.
    in_use_missing: "{model} isn't installed, so recordings get no transcript.",
    in_use_stand_in_downloading: "Downloading {model}; the previous model transcribes recordings {where} meanwhile.",
    in_use_stand_in_downloading_percent: "Downloading {model} ({percent}%); the previous model transcribes recordings {where} meanwhile.",
    in_use_stand_in_failed_check: "{model} is installed but failed its runtime check; the previous model transcribes recordings {where} meanwhile.",
    in_use_stand_in_missing: "{model} isn't installed; the previous model transcribes recordings {where} meanwhile.",
    in_use_downloading: "Downloading {model}; recordings wait for it.",
    in_use_downloading_percent: "Downloading {model} ({percent}%); recordings wait for it.",
    in_use_transcribing: "Transcribing with {model} {where}.",
    in_use_runs_on: "Transcription runs {where}.",
    // Toggle that opens the hardware details.
    hardware: "Hardware",
    hw_gpu: "GPU",
    hw_gpu_found: "Found",
    hw_gpu_none: "None found",
    hw_cores: "CPU cores",
    hw_memory: "Memory",
    // {size} is an amount of memory such as "4.0 GB".
    hw_memory_wait: "Each recording waits for {size} free",
    // {size} is a number formatted for the reader.
    memory_gb: "{size} GB",
    memory_mb: "{size} MB",
    hw_device: "Device",
    // The automatic choice in the device select (the others are CPU and GPU (CUDA)).
    hw_device_auto: "Auto",
    hw_device_help: "Auto uses the GPU when there is one. Change it only if the hardware above is wrong.",
    hw_no_gpu_forced: "No GPU was found, so recordings won't be processed on this setting.",
    hw_cuda_tip: "For faster transcription, run Zirmeto's CUDA image on a server with a GPU.",
    // Step 2: the summary.
    summary_heading: "Summary",
    // Small pill beside the heading when transcription is off.
    needs_transcript: "needs a transcript",
    summarise_switch: "Summarise every meeting",
    // {error} is why, a sentence of its own.
    llm_load_failed: "Couldn't load the AI provider settings, so this step can't be shown or changed: {error}",
    needs_provider: "Needs a provider.",
    // Each kind's heading is its name in app.file_kind.
    // Link-style button after needs_provider.
    add_provider: "Add one",
    field_provider: "Provider",
    field_template: "Insight template",
    template_shipped: "The workflow Zirmeto ships",
    templates_unlisted: "Templates could not be listed.",
    template_help: "Meetings published from now on are summarised with this template.",
    edit_templates: "Edit templates",
    // A saved template that cannot run. {id} is the template's id; {error} is the server's reason.
    template_cannot_run: "{id} cannot run: {error}",
    template_asks_question: "{id} cannot run: it asks for a question, and a summary has nobody to ask",
    template_not_in_build: "{id} — not in this build",
    // Placeholder of the model field. {model} is a model ID.
    provider_default_model: "{model} (the provider's default)",
    no_provider_default: "no default model set on this provider",
    // Step 3: what participants receive.
    publication_heading: "What participants receive",
    no_video_published: "Camera video is never published.",
    // Step 4: what media stays on the server.
    keep_heading: "What media stays on the server",
    // The options' names are app.keep.
    keep_nothing_help: "The recording is deleted after publishing and cannot be reprocessed.",
    keep_nothing_unavailable: "Unavailable while audio is published (step 3).",
    keep_video_help: "Uses the most space.",
    // An option and how long it is kept. {media} is one of app.keep, in bold.
    kept_plain: "{media}.",
    kept_forever: "{media}, kept forever.",
    // Plural; see the translator guide. {count}: days.
    kept_days: "{media}, for {count:number|num} {{count:day|days}}.",
    // Where the retention comes from. {storage} is a link to the Storage page (storage_link).
    source_forever: "Kept forever: change this in {storage}.",
    // Plural; see the translator guide. {count}: days.
    source_days: "The {count:number|num} {{count:day comes|days come}} from {storage}.",
    source_unset: "How long kept media stays is set in {storage}.",
    storage_link: "Storage",
    must_transcribe: "Transcription must be on to keep nothing.",
    set_up_transcription: "Set up transcription",
    applies_to_new: "Applies to new recordings after saving.",
    // Search spellings: other spellings of names, for search.
    search_heading: "Search spellings",
    search_intro: "Common mishearings of a name, so searching for the name finds them too.",
    search_field: "One name per line, then its spellings, separated by commas",
    search_limit: "(up to 100 names, 25 spellings each)",
    // Example text in the empty field: two lines, each a name followed by ways
    // a transcriber mishears it. Keep the format (one name per line, then
    // commas); you may use your own examples of names misheard in your language.
    search_placeholder: "Zirmeto, casino, casini\nEisbuk, ice book, icebook",
    search_note_transcripts: "Doesn't change any transcript, only what search finds.",
    search_note_results: "Results say when they matched one of these spellings.",
    search_note_when: "Use these spellings when the transcriber mishears a name.",
    // The bar at the bottom while there are unsaved changes.
    unsaved_region: "Unsaved changes",
    unsaved: "You have unsaved changes",
    saving_changes: "Saving changes…",
  },
  // Operator › Retention: how long each kind of file is kept.
  retention: {
    heading: "Retention",
    intro: "How long Zirmeto keeps each kind of file. Saving never deletes anything immediately.",
    recordings_description: "Audio and video captured on this server. Deleting them means the meeting cannot be reprocessed.",
    current_description: "The published meeting stays in Nextcloud Files after this copy is removed.",
    history_description: "Failed recordings, failed processing, replaced output and failed publishing.",
    // Link-style button: switch from one policy for every kind of previous attempt to one each.
    split_kinds: "Set each kind separately",
    join_kinds: "Use one setting for all kinds",
    logs_description: "Logs from each recording attempt.",
    nextcloud_heading: "Published meetings in Nextcloud",
    nextcloud_description: "Deletes the published meeting, including its transcript and notes.",
    schedule_heading: "Daily cleanup",
    // Followed by a time input and a timezone select: "Run at [03:00] [Europe/Paris]".
    run_at: "Run at",
    cleanup_time_label: "Cleanup time",
    timezone_label: "Timezone",
    loading: "Loading retention settings…",
    saved: "Retention settings saved.",
    operator_unavailable: "Operator unavailable",
    // Shown when a second save starts while one is still running.
    save_in_progress: "Retention settings are being saved. Try again.",
  },
  // Operator › Storage: how many meeting imports the server runs at once.
  imports: {
    heading: "Imports",
    intro: "How many meeting imports run at the same time, across everyone, and how large an imported file may be. Each person's own imports still run one at a time.",
    limit_label: "Imports at once",
    // Next to the field. {max}: the highest value the server accepts, 10.
    range: "1 to {max}",
    // Accessible name of the Save button, which shares the Storage page with
    // the retention settings' own Save.
    save_label: "Save import settings",
    // Under the field. The sizes are fixed by the server.
    help: "Each running import keeps its file and a working copy on this server's disk, which recordings also use. An import starts only when it fits while 5 GiB stay free for recordings.",
    // Under the field. {value}: the default, 3.
    default_hint: "The default is {value}. A value saved here applies at once and is kept when the app is redeployed.",
    saved: "Saved. Running imports finish; new ones start within the new limits.",
    size_label: "Largest file (MiB)",
    // Next to the field. {max}: the highest value the server accepts, 4096.
    size_range: "1 to {max}",
    // Under the field. {max}: 4096, the default and the highest value.
    size_help: "A larger file is refused before it is uploaded. The default and the most allowed is {max} MiB (4 GiB). Imports already accepted are not affected by a lower value.",
    size_out_of_range: "Choose a whole number of MiB from 1 to {max}. {max} is the most the server allows.",
    loading: "Loading import settings…",
    load_failed: "Import settings couldn't be loaded: {detail}",
    out_of_range: "Choose a whole number from 1 to {max}. {max} is the most the server allows.",
  },
  // One retention policy: keep forever, a preset number of days, or a custom number.
  retention_policy: {
    keep_forever: "Keep forever",
    // A preset button.
    // Plural; see the translator guide. {count}: days, 7, 30, 60 or 90.
    preset_days: "{count:number|num} {{day|days}}",
    custom: "Custom",
    // {days} is where a number input goes: "Keep for [ 45 ] days".
    // Plural; see the translator guide. {count}: the number typed in that input; it is not shown again.
    keep_for: "Keep for {days} {{count:day|days}}",
    // Screen-reader label of the number input. {label} is the kind of file, e.g. "Recordings".
    custom_days_label: "Days to keep: {label}",
  },
  // The footer under the retention editor.
  retention_actions: {
    takes_effect: "Changes take effect at the next cleanup. Saving never deletes files immediately.",
  },
  // Leaving a settings page with unsaved changes: Publish pipeline and Retention.
  unsaved: {
    discard: "Discard changes",
    leave_title: "Leave without saving?",
    leave_prompt: "You have unsaved changes. Leave without saving?",
    stay: "Stay",
    leave: "Leave",
  },
  // The strip that asks an administrator to choose a retention policy.
  retention_reminder: {
    region_label: "Retention reminder",
    title: "Choose how long Zirmeto keeps recordings",
    keeps_forever: "Recordings and published meetings are kept indefinitely until you set a limit.",
    unsaved_first: "Save or discard your changes before dismissing.",
    review: "Review",
    dismissing: "Dismissing…",
  },
  // Speech and voice separation model downloads.
  speech_models: {
    // {size} is a number already formatted for the reader, e.g. "61.9".
    size_mib: "{size} MiB",
    size_gib: "{size} GiB",
    // What a model download is doing right now.
    job_step: {
      queued: "Waiting to start",
      downloading: "Downloading",
      // {percent} is 0–100.
      downloading_percent: "Downloading · {percent}%",
      verifying: "Verifying the download",
      unpacking: "Unpacking",
      installed: "Downloaded · checks once no meeting is being processed",
      checking: "Checking it runs on this server",
    },
  },
  // The optional voice separation model's card in Settings.
  voice_separation: {
    heading: "Voice separation",
    description: "For Zirmeto to tell apart several people talking on one device in a call, download this model. Anyone who can read the meeting can then split that device's audio into separate voices from its participant list. It runs on this server's CPU, only when someone asks.",
    progress_label: "Voice separation download progress",
  },
  // A downloadable model's state and buttons: the speech models and the
  // optional models (voice separation, topic suggestions).
  model_download: {
    ready: "Ready",
    cancelled: "Download cancelled. Retry resumes it.",
    not_installed: "Not installed",
    // Small buttons.
    check: "Check",
    download: "Download",
    // The optional models' cards: next to the card's heading.
    optional: "(optional)",
    // The optional models' cards: the model's state.
    state_unsupported: "Not available in this server's Zirmeto build",
    state_installed: "Installed — runtime check needed",
  },
  // The optional topic suggestions model's card in Settings: the model, the
  // switch that runs it after each meeting, checking past meetings, and what
  // could not be checked. "Topic", "proposed topic" and "Needs review" are
  // product terms (see the glossary).
  topic_suggestions: {
    heading: "Topic suggestions",
    progress_label: "Topic suggestions download progress",
    description: "For Zirmeto to suggest topics for meetings from their transcripts, download this model. It reads transcripts on this server's CPU; no text leaves the server. Downloading it does not switch suggestions on.",
    // The same, when this server cannot run the model, so there is nothing to download.
    description_unsupported: "Zirmeto suggests topics for meetings from their transcripts with this model. It reads transcripts on the server's CPU; no text leaves the server.",
    preview_note: "Topic suggestions are a preview. They can be wrong or miss topics, and have been tested on English meetings only.",
    needs_nextcloud: "Topic suggestions need Zirmeto running as a Nextcloud app.",
    // Label of the on/off switch.
    switch_label: "Suggest topics after each meeting",
    unsupported: "This server's Zirmeto build cannot run this model, so topic suggestions cannot work here. Only Zirmeto's amd64 (x86-64) build can run it.",
    not_ready: "Download the model and let its check pass first.",
    // Why no meeting is checked now. The last two are waits of the whole
    // worker: no meeting counts as failed while one lasts.
    paused_unsupported: "Paused: this server's Zirmeto build cannot run the model.",
    paused_model_fault: "Paused: the model's check failed. Check it again above.",
    paused_model_unavailable: "Paused until the model is installed and checked.",
    paused_archive_unavailable: "Paused: Nextcloud does not answer for the recordings folder. Zirmeto tries again on its own within 15 minutes; no meeting counts as failed meanwhile.",
    paused_definitions_failed: "Paused: the model could not read the topic definitions. Zirmeto tries again on its own within 15 minutes; no meeting counts as failed meanwhile.",
    // Under a Paused line. {cause} is the error as the server wrote it, in English.
    hold_cause: "What failed: {cause}",
    // Plural; see the translator guide. {count}: problems, listed below it one per line, in English.
    problems: "{{count:A problem|?? problems}} while checking meetings:",
    // Shown when an older server sends only its last error. {error} is that error, in English.
    last_error: "Last error while checking meetings: {error}",
    // The work counts, joined by " · " into counts_line.
    // Plural; see the translator guide. {count}: meetings.
    count_checked: "Checked {count:number|num} {{meeting|meetings}}",
    // Plural; see the translator guide. {count}: meetings.
    count_waiting: "{count:number|num} {{meeting|meetings}} waiting",
    // Plural; see the translator guide. {count}: meetings.
    count_not_checked: "{count:number|num} {{meeting|meetings}} could not be checked",
    // Plural; see the translator guide. {count}: meetings; {reasons}: the reasons below, joined by commas.
    count_not_checked_why: "{count:number|num} {{meeting|meetings}} could not be checked ({reasons})",
    // {parts}: the counts above, joined by " · ".
    counts_line: "{parts}.",
    // Why a meeting could not be checked, inside count_not_checked_why.
    reason: {
      no_transcript: "no transcript",
      transcript_has_no_words: "the transcript is empty",
      transcript_integrity: "the transcript is damaged",
      unsupported_format: "it was published in an older file format",
      recording_missing: "the recording is missing",
      transcription_disabled: "transcription was off",
      // A reason this app does not know (a newer server).
      other: "it could not be read",
      checking_failed: "checking failed",
    },
    // After the counts: which past meetings are included.
    past_all: "Past meetings are included.",
    // {date} is a date such as "1 Jun 2026".
    past_since: "Meetings recorded since {date} are included.",
    past_none: "Use Check past meetings to include earlier meetings.",
    // The fields and button that check past meetings.
    since_label: "Recorded on or after",
    limit_label: "How many",
    // Plural; see the translator guide. {count}: meetings, 10.
    limit_recent: "The {count:number|num} most recent {{meeting|meetings}} not checked yet",
    limit_all: "All matching meetings",
    check_past: "Check past meetings",
    queued_none: "No additional meetings in this range were queued.",
    // Plural; see the translator guide. {count}: meetings just queued; {seconds}, {minutes}, {hours}: the
    // CPU time of every meeting waiting, these included. One of the three is shown, by how long it is. CPU
    // time adds up the time of every thread.
    queued_seconds: "Queued {count:number|num} past {{meeting|meetings}}. The meetings waiting now take about {seconds:number|num} {{second|seconds}} of this server's CPU time.",
    queued_minutes: "Queued {count:number|num} past {{meeting|meetings}}. The meetings waiting now take about {minutes:number|num} {{minute|minutes}} of this server's CPU time.",
    queued_hours: "Queued {count:number|num} past {{meeting|meetings}}. The meetings waiting now take about {hours:number|num} {{hour|hours}} of this server's CPU time.",
    // Plural; see the translator guide. {seconds}, {minutes}, {hours}: the CPU time in that unit, such as
    // 25. One of the three is shown, by how long it is. CPU time adds up the time of every thread.
    cost_seconds: "Checking a 30-minute meeting uses about {seconds:number|num} {{second|seconds}} of this server's CPU time.",
    cost_minutes: "Checking a 30-minute meeting uses about {minutes:number|num} {{minute|minutes}} of this server's CPU time.",
    cost_hours: "Checking a 30-minute meeting uses about {hours:number|num} {{hour|hours}} of this server's CPU time.",
    // "Needs review" and "Manage tags › Topics" are names in the meetings view.
    where_to_review: "Open Needs review to find decisions, follow-ups, open questions and meeting phases. You can edit or retire the built-in topics in Manage tags › Topics.",
    // {size} is a size such as "3.0 MiB".
    storage: "Topic suggestions use {size} of this server's storage.",
    // Plural; see the translator guide. {count}: meetings, listed below it.
    blocked: "{count:number|num} {{meeting|meetings}} could not be checked after several tries:",
    // Plural; see the translator guide. {count}: meetings the list above leaves out.
    blocked_more: "and {count:number|num} more {{meeting|meetings}}",
    // Plural; see the translator guide. {count}: meetings, 2 or more. With one, the button is common Retry.
    retry_all: "Retry all {count:number|num} {{meeting|meetings}}",
    loading: "Loading the topic suggestions status…",
    // {error} is the server's error, in English.
    cannot_read: "Cannot read the topic suggestions status: {error}",
    // {status} is an HTTP status such as "502" or "502 Bad Gateway".
    cannot_read_http: "Cannot read the topic suggestions status: the server answered {status}.",
    // {error} is the server's error, in English. The card still shows what it read before.
    cannot_refresh: "Cannot refresh the topic suggestions status: {error}",
    // {status} is an HTTP status such as "502" or "502 Bad Gateway".
    cannot_refresh_http: "Cannot refresh the topic suggestions status: the server answered {status}.",
    request_failed: "The request failed.",
  },
  // One speech model inside a quality row of the Transcript step.
  speech_model_cell: {
    state_installed_selected: "Installed · checked before the next recording",
    state_installed: "Installed · not checked on this build yet",
    // Badge on the model new recordings use.
    in_use: "In use",
    progress_label: "Model download progress",
    // {done} and {total} are sizes such as "120.5 MiB".
    progress: "{done} / {total}",
    // Part of the download progress line. {size} is a size such as "40.0 MiB" already on disk.
    reused: "{size} reused",
    carries_on: "You can close this page; it carries on.",
  },
  // The one time the service account's generated password is on screen.
  password_reveal: {
    dialog_label: "The Zirmeto service account's password",
    // {user} is the account name, drawn as code.
    save_now: "Save the password for the {user} account now.",
    // {user} is the account name, drawn as code.
    only_time: "This is the only time it's shown. Zirmeto doesn't store it and can't show it again. You only need it to sign in as {user} yourself; Zirmeto connects another way. If you lose it, set a new one here.",
    field_label: "Generated password",
    copy: "Copy",
    copy_blocked: "Your browser blocked copying. The password is selected above, so copy it with your keyboard.",
    // Disclosure over the occ command that sets a password on the server.
    set_on_server: "Or set one on the server instead",
    acknowledge: "I have saved it",
  },
  // Operator › Publish pipeline: the "Who can see recordings" card.
  direct_share: {
    heading: "Who can see recordings",
    audience_choose: "Choose who receives each recording, along with its transcript and summary.",
    // Screen-reader name for the audience radio group.
    audience_group_label: "Share recordings with",
    audience_room_label: "Everyone in the Talk room",
    audience_room_description: "Every member of the room, including people who were not on the call.",
    audience_attendees_label: "Only people who were in the call",
    audience_attendees_description:
      "People with a Nextcloud account who joined the call while it was being recorded. Useful for a standing channel.",
    audience_moderators_label: "Only the room's moderators",
    audience_moderators_description:
      "The room's owner and moderators, whether or not they were on the call. Other members of the room do not receive it.",
    // In the list of what the setting does, whatever the audience, while
    // the checkbox below (starter_label) is on.
    audience_moderators_starter: "The person who started the recording always receives it.",
    // A checkbox under the audience choices (#505).
    starter_label: "Always include the person who started the recording",
    starter_description:
      "On by default. Turn it off so that someone who starts a recording, or owns a room that records automatically, receives it only if they are in the audience chosen above.",
    // In the list of what the setting does, while that checkbox is off.
    starter_left_out:
      "The person who started the recording receives it only if they are in this audience, or if nobody else can receive it.",
    audience_moderators_one_to_one: "In a one-to-one conversation, both people receive it.",
    // Heading above the list of what the selected choice does.
    audience_effects_heading: "With this setting",
    audience_late_joiners: "People who join late or leave early are included.",
    audience_chat_skipped:
      "No message is posted in the Talk room's chat, because the whole room would see the recording's title and link.",
    audience_applies:
      "Applies to recordings that start after you save. Recordings in progress or already published keep the audience they had.",
    checking: "Checking recordings setup…",
    needs_account: "Zirmeto needs its recordings account before it can publish.",
    needs_attention: "Recordings setup needs attention.",
    create_account: "Create recordings account",
    creating: "Creating…",
    check_again: "Check again",
    account_created: "Recordings account created. Sharing is ready.",
    check_failed: "Could not check Nextcloud recordings setup.",
    create_failed: "Could not create the recordings account.",
  },
  // The model field: a text box that suggests the endpoint's models.
  model_combobox: {
    label: "Model",
    // Shown in the empty field: leaving it empty uses the endpoint's own default model.
    placeholder: "endpoint default",
    loading: "Loading models…",
    // {error} is why the list could not be read, a sentence of its own.
    list_failed: "{error} You can still type a model ID.",
    no_models: "This endpoint listed no models. Type a model ID.",
    // {text} is what was typed.
    no_match: "No match for “{text}”. It will be used as typed.",
    // Under a filtered list.
    // Plural; see the translator guide. {count}: models, 2 or more; {shown}: how many of them the list shows.
    match_count: "{shown:number|num} of {count:number|num} {{count:model|models}}",
  },
  // What participants receive after a meeting: audio and transcript, or the transcript alone.
  published_format: {
    // Screen-reader label of the select.
    field_label: "Published meeting",
    // .opus and .json are file extensions; keep them.
    opus_label: "Audio and transcript (.opus)",
    json_label: "Transcript only (.json)",
    opus_description: "One portable file: the recording with its transcript.",
    opus_description_no_transcript: "The recording as one portable file. No transcript while transcription is off.",
    json_description: "The transcript alone, no audio.",
    // Why the transcript-only option cannot be chosen. Step 1 is the Transcript step above.
    json_needs_transcript: "Needs transcription on in step 1.",
  },
  // Operator › AI providers: the endpoints summaries and insights are sent to.
  llm: {
    heading: "AI providers",
    // Badge beside the heading: recording and transcription need none of this.
    optional_badge: "Optional",
    subtitle: "Where Zirmeto sends transcripts for summaries and insights.",
    reload: "Reload AI providers",
    add_provider: "Add a provider",
    loading: "Loading AI providers…",
    unavailable: "No AI provider settings available.",
    no_client: "No operator client is available.",
    // The empty page explains what a provider is for.
    feature_summaries: "Summaries",
    feature_summaries_description: "Shown at the top of every meeting.",
    feature_insights: "Insights",
    feature_insights_description: "Answers drawn from meetings you choose.",
    only_for_ai: "Recording and transcription run on your own servers. A provider is only needed for summaries and insights.",
    // {place} is the path to the settings page, "Operator › Publish pipeline", drawn in bold.
    first_save_turns_on: "Saving your first provider turns on summaries for every meeting. You can turn them off in {place}.",
    // Form headings. {name} is the provider's name or address.
    new_provider: "New provider",
    editing: "Editing {name}",
    field_provider: "Provider",
    // Example provider names.
    provider_placeholder: "OpenRouter, local Qwen…",
    field_base_url: "Base URL",
    // Example addresses; keep the URLs.
    base_url_placeholder: "https://openrouter.ai/api/v1 or http://your-host:8000/v1",
    field_api_key: "API key",
    // Small tags beside "API key".
    key_stored: "stored",
    key_will_be_removed: "will be removed",
    key_placeholder_keep: "Leave blank to keep the saved key",
    // sk-or-v1- is the literal start of an OpenRouter key; keep it.
    key_placeholder_new: "Paste the full API key (sk-or-v1-… for OpenRouter). Self-hosted servers usually don't need one.",
    openrouter_key_prefix: "OpenRouter keys start with sk-or-v1-. Check you pasted the whole key.",
    keep_saved_key: "Keep the saved key",
    remove_saved_key: "Remove the saved key",
    default_model: "Default model",
    // Example model IDs; keep them.
    model_placeholder: "e.g. openai/gpt-4o-mini or qwen3-30b",
    save_first_for_models: "Save the provider first to list its models.",
    // {detail} is why the list could not be read, without its final full stop.
    model_list_unavailable: "Model list unavailable: {detail}.",
    // {reason} is a whole model_list_unavailable sentence.
    probe_failed_hint: "{reason} You can still type a model ID.",
    request_limits: "Request limits",
    request_timeout: "Request timeout (s)",
    // {seconds} is the default timeout.
    timeout_placeholder: "{seconds} (default)",
    token_limit_field: "Response token limit",
    // {tokens} is the default limit.
    token_limit_placeholder: "{tokens} (default)",
    save_provider: "Save provider",
    // A provider's card.
    probe_ok: "This endpoint answered with its model list",
    probe_failed: "This endpoint did not list its models",
    key_saved: "Key saved",
    no_key: "No key",
    // {model} is a model ID.
    model_named: "Model {model}",
    no_default_model: "No default model",
    // Plural; see the translator guide. {count}: models.
    model_count: "{count:number|num} {{model|models}}",
    loading_models: "Loading models…",
    // {seconds} is a number of seconds.
    timeout_fact: "{seconds}s timeout",
    // {tokens} is a number of tokens.
    token_limit_fact: "{tokens} token limit",
    // The confirmation before a provider is removed.
    remove_confirm_label: "Confirm removing this endpoint",
    // {name} is the provider's name or address.
    remove_confirm_title: "Remove {name}?",
    remove_deletes_key: "The saved API key is deleted and can't be recovered.",
    // {place} is the path to the settings page, "Operator › Publish pipeline", drawn in bold.
    remove_stops_summaries: "This stops meeting summaries until you choose another provider in {place}.",
    remove_stops_insights: "This stops insights until you choose another provider in {place}.",
    remove_stops_both: "This stops meeting summaries and insights until you choose another provider in {place}.",
    remove_keeps_summaries: "Meetings already published keep their summaries.",
    remove_confirm: "Yes, remove it",
    // Under the list. {provider} is a provider's name (medium weight), {model} a model ID (code).
    summary_uses: "Summaries use {provider}.",
    summary_uses_with_model: "Summaries use {provider} with {model}.",
    summaries_off: "Summaries are off.",
    // {place} is the path to the settings page, "Operator › Publish pipeline", drawn in bold.
    change_in_pipeline: "Change this in {place}.",
    insight_default: "Whoever creates an insight picks which provider it uses. If they don't pick one, it uses {provider}.",
    insight_default_with_model: "Whoever creates an insight picks which provider it uses. If they don't pick one, it uses {provider} with {model}.",
    remove_all_turns_off: "Remove all providers to turn off both summaries and insights.",
  },
  // Operator › Webhooks: the one receiver Zirmeto sends recording and summary events to.
  webhook: {
    heading: "Webhooks",
    // Windmill and n8n are automation tools; keep the names.
    intro: "Send recording and summary events to Windmill, n8n or your own service. Use them to act when a meeting is recorded, published or summarised. Every message is signed, so your service can check it came from Zirmeto. Events come from every recorded meeting on this Nextcloud, in every room, including one-to-one calls.",
    // Link to the developer documentation of the events and their contents.
    reference: "Event reference",
    loading: "Loading webhook settings…",
    no_client: "No operator client is available.",
    // Empty state, when no receiver is set.
    empty_title: "No receiver yet",
    // {post} is the HTTP method POST, drawn as code.
    empty_text: "Configure the address of a service that accepts a {post}, and a secret to sign each message with.",
    set_up: "Set up a receiver",
    // Empty state, when the saved settings were rejected when Zirmeto started.
    load_failed_title: "Your receiver could not be loaded",
    load_failed_text: "Zirmeto could not use its saved webhook settings when it started. It is not sending events until you set up the receiver again.",
    // {reason} is the technical reason, in English, drawn as code.
    load_failed_reason: "Reason: {reason}",
    // Small uppercase section titles.
    section_receiver: "Receiver",
    section_delivery: "Delivery",
    address: "Address",
    secret: "Signing secret",
    // Pill beside "Signing secret" when one is saved.
    secret_set: "Set",
    secret_hidden: "Hidden once saved. Your receiver uses it to check that each message came from Zirmeto.",
    replace: "Replace",
    new_secret_placeholder: "New secret",
    save_secret: "Save secret",
    events: "Events",
    // Beside the event list. {seconds} is a number.
    timeout_fact: "timeout {seconds} s",
    // Delivery status pills.
    status_delivering: "Delivering",
    status_failing: "Receiver is not accepting messages",
    // No event from a meeting was sent in the last 7 days. Test events do not count.
    status_idle: "No meeting events yet",
    // {when} is a relative time, such as "4 minutes ago".
    last_delivered: "Last message delivered {when}",
    // Test events are not counted: this is about events from meetings.
    never_delivered: "No meeting event delivered yet",
    fact_delivered: "Delivered",
    fact_waiting: "Waiting to be sent",
    fact_failed: "Gave up after 24 hours",
    // Small text beside a count: the counts cover the last week.
    last_7_days: "last 7 days",
    // Small text beside the waiting count while the receiver is failing.
    retrying: "retrying, at most 5 min apart",
    // {when} is a relative time, such as "2 hours ago". {error} is the technical error, in English, drawn as code.
    latest_error: "Latest error, {when}: {error}",
    // The same, for an error whose time was not recorded. {error} is the technical error, in English, drawn as code.
    latest_error_untimed: "Latest error: {error}",
    auth_hint: "A 401 or 403 usually means the receiver is checking with a different secret. Replace the secret here or on the receiver. Messages still waiting are sent once it accepts them.",
    send_test: "Send test event",
    sending_test: "Sending…",
    saved_hint: "Saved. Send a test event to check that your receiver accepts it.",
    // {status} is an HTTP status code, {ms} a number of milliseconds.
    test_answered: "Receiver answered HTTP {status} in {ms} ms.",
    test_auth_refused: "It did not accept the signature.",
    // {error} is the technical error, in English.
    test_no_answer: "No answer from the receiver: {error}",
    // The receiver's address, or the address its name resolves to, is link-local or a cloud provider's metadata service. Zirmeto refuses to connect there, so nothing was sent.
    test_address_not_allowed: "Not sent. This address is link-local or a cloud metadata service, and Zirmeto never connects to those. Use your receiver's address on your network or the internet.",
    // The test was refused because no receiver is saved (for example, it was removed in another tab).
    test_not_configured: "No receiver is saved. Set one up before sending a test event.",
    // The test got no answer in time: a proxy between the browser and Zirmeto answered 502 or 504 instead. Either the receiver was slow or Zirmeto itself could not be reached.
    test_gateway_timeout: "No answer in time. Either the receiver is slow or Zirmeto could not be reached.",
    remove: "Remove receiver",
    remove_confirm_text: "Stop sending events and delete the address and secret?",
    remove_confirm: "Remove",
    keep: "Keep it",
    // Form.
    form_new: "Set up a receiver",
    form_edit: "Edit receiver",
    field_url: "Receiver address",
    url_placeholder: "https://…",
    // {post} is the HTTP method POST, drawn as code.
    url_help: "Zirmeto sends a {post} with a JSON body. Redirects are not followed.",
    field_timeout: "Wait for an answer",
    // After the number field.
    seconds: "seconds",
    field_secret: "Signing secret",
    secret_placeholder_new: "Paste or generate",
    secret_placeholder_keep: "Leave empty to keep the saved secret",
    generate: "Generate",
    generated_new: "Copy it now and give it to your receiver; it is not shown after saving.",
    // Accessible name of the field that shows a generated secret.
    generated_label: "Generated secret",
    copy: "Copy",
    copy_blocked: "Your browser blocked copying. The secret is selected, so copy it with your keyboard.",
    field_events: "Events to send",
    select_all: "Select all",
    events_help: "Zirmeto sends only the events you tick. Events added in later versions stay off until you tick them here.",
    // Above Save, when the address was changed and events are still waiting to be sent to the old one. They are never sent to the new address.
    address_change_drops_waiting: "{count:number|num} {{event|events}} waiting for the old address will be deleted when you save.",
    // Inline errors under the fields.
    error_url: "Enter the receiver's plain address, starting with https:// or http:// (an international name in its xn-- form).",
    // The address is link-local or a cloud provider's metadata service (as in test_address_not_allowed).
    error_address_not_allowed: "This address is link-local or a cloud metadata service, and Zirmeto never connects to those. Use your receiver's address on your network or the internet.",
    error_timeout: "Enter a whole number of seconds, from 1 to 60.",
    error_secret: "A receiver needs a signing secret. Generate one, or paste the one your receiver expects.",
    // The address was changed and the secret field was left empty.
    error_secret_new_url: "A new address needs its own secret. Generate one, or paste the one the new receiver expects.",
    error_secret_short: "Use at least 32 characters. Generate one to get a strong secret.",
    error_events: "Pick at least one event.",
    error_event_unknown: "This version of Zirmeto does not know one of these events. Tick them again.",
    // The optional reason, nested under summary.completed and shown while it is ticked.
    field_summary_notice: "Why summaries are sent (optional)",
    // An impersonal example: the reason is posted in Talk from the account of whoever started the recording.
    summary_notice_placeholder: "e.g. Summaries are kept in the project wiki.",
    // Under the reason. {notice} is the sentence a meeting shows once its summary was sent (viewer.meeting.summary_sent.notice), followed by the reason as typed.
    summary_notice_preview: "Shown on each meeting, and in the room's chat when the whole room gets the recording: “{notice}”",
    // Under the saved receiver's events while summary.completed is ticked. {notice} is the same sentence as in summary_notice_preview.
    saved_notice: "Notice: “{notice}”",
    // Under the saved receiver's events when summaries are sent to an address saved by an earlier version that meetings cannot name (an international name not in its xn-- form, an unusual IP spelling).
    summary_notice_unnamed: "Summaries are being sent, but meetings can't show where to, because of how this address is written. Edit the receiver and save its plain address (an international name in its xn-- form).",
    error_summary_notice_invalid: "Write the reason as plain text on one line, without line breaks, invisible characters or Markdown links.",
    // The reason is posted in Talk, where a word starting with @ mentions someone.
    error_summary_notice_mention: "Don't start a word with @: in Talk it would mention someone.",
    // {max} is the longest reason allowed, in characters.
    error_summary_notice_too_long: "Use at most {max:number|num} characters.",
    // Under each event's name in the form. Keys are the event names with "_" for ".".
    event: {
      recording_started: "The recorder started",
      recording_stopped: "The recording was stored",
      recording_published: "The meeting was delivered to the room",
      recording_failed: "Recording, transcription or publishing failed",
      // {emphasis} is summary_completed_emphasis, drawn in bold.
      summary_completed: "A summary was written; {emphasis}",
      summary_completed_emphasis: "includes its full text, for every recorded meeting",
      summary_failed: "A summary could not be written",
    },
  },
};

export default settings;
