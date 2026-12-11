// The meeting list, rooms, search, selection, import, tags and the agent-connect panel.
//
// Keys are grouped by component or module, in snake_case. See docs/translations.md.
//
// A count is one key with typesafe-i18n's plural syntax ({{meeting|meetings}});
// the code passes the raw number (docs/translations.md).
const browse = {
  // The viewer's frame (App.svelte): the page title, sheets and dialogs around the list.
  app: {
    // The browser tab's title while a meeting is open. {title} is the meeting's title.
    document_title_meeting: "{title} | Cassini Viewer",
    // The browser tab's title on the meeting list.
    document_title_list: "Cassini Meetings",
    // The browser tab's title before anything has loaded.
    document_title_default: "Cassini Viewer",
    meta_description: "Static audio and transcript viewer for transcript.words.v1 meeting artifacts.",
    // A link or the address named a meeting the list does not have. {id} is the meeting's id.
    meeting_not_found: "Meeting not found in catalog: {id}",
    no_context_bundle: "This build cannot assemble a context bundle.",
    search_failed: "Could not search the meetings.",
    // One meeting failed. {title} is the meeting's title.
    delete_failed_named: "“{title}” could not be deleted.",
    // Plural; see the translator guide. {count}: meetings, 2 or more.
    delete_failed: "{count:number|num} {{meeting|meetings}} could not be deleted.",
    insight_rename_busy: "Another rename is still saving. Try again in a moment.",
    // Labels of the dimmed area beside a sheet; clicking it closes the sheet.
    close_room_list: "Close the room list",
    close_insight: "Close the insight",
    close_meeting: "Close the meeting",
    close_prepare: "Close Prepare",
    close_connect_agent: "Close Connect an agent",
    close_help: "Close Help",
    // The Help sheet, opened from the rail's footer.
    help_sheet_label: "Help",
    import_sheet_label: "Import meetings",
    // Deleting one meeting. {title} is the meeting's title.
    delete_confirm_title_named: "Delete “{title}”?",
    // Plural; see the translator guide. {count}: meetings, 2 or more.
    delete_confirm_title: "Delete {count:number|num} {{meeting|meetings}}?",
    delete_confirm_body:
      "Deleting removes the recording, transcript and tags for everyone who can see it. This cannot be undone.",
    // Plural; see the translator guide. {count}: meetings.
    delete_confirm_button: "Delete {count:number|num} {{meeting|meetings}}",
  },

  // The list of meetings and insights, with the search field above it.
  meeting_list: {
    list_label: "Meeting list",
    // Tooltip on a row's Imported badge. {name} is who imported it, {date} the day, written in the reader's locale ("14 Oct 2026").
    imported_by_on: "Imported by {name} on {date}",
    imported_by: "Imported by {name}",
    imported_on: "Imported on {date}",
    imported_here: "Imported into this archive",
    imported_badge: "Imported",
    // Tooltip on a row's Uploaded badge: the meeting was built here from an
    // uploaded audio recording. {name} is who uploaded it, {date} the day.
    uploaded_by_on: "Uploaded by {name} on {date}",
    uploaded_by: "Uploaded by {name}",
    uploaded_on: "Uploaded on {date}",
    uploaded_here: "Uploaded into this archive",
    uploaded_badge: "Uploaded",
    // The search field's placeholder, by what the list is showing and what search can find.
    search_label: {
      meetings: {
        said_and_tags: "Search meetings, their tags and what was said in them",
        said: "Search meetings and what was said in them",
        name_date_tag: "Search meetings by name, date or tag",
        name_date: "Search meetings by name or date",
      },
      insights: {
        said_and_tags: "Search insights, their tags and what was said in them",
        said: "Search insights and what was said in them",
        name_date_tag: "Search insights by name, date or tag",
        name_date: "Search insights by name or date",
      },
      both: {
        said_and_tags: "Search meetings or insights, their tags and what was said in them",
        said: "Search meetings or insights and what was said in them",
        name_date_tag: "Search meetings or insights by name, date or tag",
        name_date: "Search meetings or insights by name or date",
      },
    },
    search_unavailable: "Search is unavailable right now.",
    choose_room: "Choose a room",
    // On the narrow-screen rooms button when no room is chosen.
    all_rooms_short: "All",
    // On the narrow-screen rooms button, after the room's name.
    // Plural; see the translator guide. {count}: tags filtering the list.
    room_button_tags: "{room} · {count:number|num} {{count:tag|tags}}",
    searching: "Searching…",
    clear_search: "Clear search",
    toggle_theme: "Toggle light or dark theme",
    finding_meetings: "Finding matching meetings…",
    // The result line while something narrows the list.
    // Plural; see the translator guide. {total}: meetings; {shown}: how many of them the list shows.
    meetings_shown: "{shown:number|num} of {total:number|num} {{total:meeting|meetings}}",
    // Plural; see the translator guide. {count}: meetings.
    meetings_count: "{count:number|num} {{meeting|meetings}}",
    // Plural; see the translator guide. {total}: insights; {shown}: how many of them the list shows.
    insights_shown: "{shown:number|num} of {total:number|num} {{total:insight|insights}}",
    // Plural; see the translator guide. {count}: insights.
    insights_count: "{count:number|num} {{insight|insights}}",
    insights_failed: "Insights could not be listed.",
    show_every_room: "Show every room",
    // Plural; see the translator guide. {count}: tags filtering the list.
    tag_filter_count: "{count:number|num} {{tag|tags}}",
    clear_tag_filters: "Clear tag filters",
    clear_filters: "Clear filters",
    retry_tag_update: "Retry tag update",
    retry_delete: "Retry delete",
    empty_title: "No meetings yet",
    empty_body: "Recordings you publish from Talk show up here.",
    // Followed by the "Import meetings" link.
    empty_import_lead: "Moving from another Cassini?",
    empty_import_link: "Import meetings",
    no_insights_title: "No insights yet",
    no_insights_body: "Pick some meetings, ask one question of them, and the answer is kept here beside them.",
    loading_insights: "Loading insights…",
    searching_meetings: "Searching meetings…",
    // {query} is what the person typed.
    searching_said: "Looking for “{query}” in what was said.",
    search_not_finished: "Search could not finish",
    nothing_matches: "Nothing matches",
    insights_have_no_tags: "Insights carry no tags, so a tag filter hides them.",
    // The search of what was said failed; only names and dates were checked.
    // `here`: a room or tag filter is also narrowing the list.
    names_dates_no_match: {
      meetings: "Names and dates match no meeting, and what was said could not be searched.",
      insights: "Names and dates match no insight, and what was said could not be searched.",
      both: "Names and dates match no meeting or insight, and what was said could not be searched.",
    },
    names_dates_no_match_here: {
      meetings: "Names and dates match no meeting here, and what was said could not be searched.",
      insights: "Names and dates match no insight here, and what was said could not be searched.",
      both: "Names and dates match no meeting or insight here, and what was said could not be searched.",
    },
    no_meeting_has_tag: "No meeting here has that tag.",
    no_meeting_has_tags: "No meeting here has those tags.",
    no_meeting_has_tag_and_search: "No meeting here has that tag and matches that search.",
    no_meeting_has_tags_and_search: "No meeting here has those tags and matches that search.",
    // {room} is the room's name.
    no_match_in_room: {
      meetings: "No meeting in {room} matches that search.",
      insights: "No insight in {room} matches that search.",
      both: "No meeting or insight in {room} matches that search.",
    },
    room_has_none: {
      meetings: "{room} has no meetings.",
      insights: "{room} has no insights.",
      both: "{room} has no meetings or insights.",
    },
    // {searched} of {total} meetings could be searched for their words.
    no_match_partial: {
      meetings: "No meeting matches that search — but only {searched} of {total} could be searched for what was said in them.",
      insights: "No insight matches that search — but only {searched} of {total} could be searched for what was said in them.",
      both: "No meeting or insight matches that search — but only {searched} of {total} could be searched for what was said in them.",
    },
    no_match: {
      meetings: "No meeting matches that search.",
      insights: "No insight matches that search.",
      both: "No meeting or insight matches that search.",
    },
    nothing_to_show: {
      meetings: "There are no meetings to show.",
      insights: "There are no insights to show.",
      both: "There are no meetings or insights to show.",
    },
    clear_tag_filter: "Clear tag filter",
    // {title} is the meeting's title.
    select_meeting: "Select {title}",
    // A badge on a row: the meeting has a transcript but no recording.
    transcription_only: "Transcription only",
    audio_included: "Audio included",
    // Plural; see the translator guide. {count}: speakers in the meeting.
    speakers: "{count:number|num} {{speaker|speakers}}",
    tag_meeting: "Tag {title}",
    tag_this_meeting: "Tag this meeting",
    delete_meeting: "Delete {title}",
    delete_this_meeting: "Delete this meeting",
    // A search hit with no text to quote.
    matched_here: "matched here",
    matched_alias: "Matched a known mistranscription",
    // Plural; see the translator guide. {count}: meetings or insights not shown yet.
    show_more: "Show more ({count:number|num} {{item|items}} left)",
    load_note: "Load note",
    // Under "Load note" when the list could not be loaded or refreshed. The
    // technical reason follows underneath, in English.
    load_failed: "Couldn't load the meetings.",
  },

  // The rooms, tags and kinds down the side of the list.
  rooms_rail: {
    nav_label: "Rooms",
    rooms_heading: "Rooms",
    audience_participants: "Shared with participants",
    audience_attendees: "Shared with call attendees",
    audience_moderators: "Shared with moderators",
    audience_mixed: "Shared with each recording's audience",
    all_meetings: "All meetings",
    // {name} is the room's name.
    rename_room_named: "Rename room {name}",
    rename_room: "Rename room",
    tags_heading: "Tags",
    manage_tags: "Manage tags",
    filter_by_tag: "Filter by tag",
    no_tags: "No tags yet.",
    // Before the Any / All switch, shown once two or more tags are ticked; it
    // reads "Match any / all" of the ticked tags. match_any and match_all are
    // the switch's two words (mid-sentence; use your language's capitalisation),
    // and the *_label keys are their accessible names.
    match: "Match",
    match_group: "Show meetings with",
    match_any: "any",
    match_all: "all",
    match_any_label: "any of the ticked tags",
    match_all_label: "all of the ticked tags",
    tags_unavailable: "Tags are unavailable right now.",
    show_heading: "Show",
    show_meetings: "Meetings",
    show_insights: "Insights",
    connect_agent: "Connect an agent",
    // Opens Help (getting help, the support bundle). In the rail's footer.
    help: "Help",
  },

  // The bar that floats over the list once meetings are picked.
  selection_bar: {
    region_label: "Selected meetings",
    hide_selected: "Hide the selected meetings",
    show_selected: "Show the selected meetings",
    // Plural; see the translator guide. {count}: meetings picked.
    selected: "{count:number|num} {{meeting|meetings}} selected",
    clear_selection: "Clear selection",
    // Plural; see the translator guide. {count}: picked meetings outside the current room or search.
    not_shown_count: "{count:number|num} {{meeting|meetings}} not shown here.",
    what_next: "Tag, download or get insights from them.",
    // Over the cap, the bar says selection.over_cap_*.
    retry_tag_update: "Retry tag update",
    tag: "Tag",
    prepare: "Prepare",
    item_not_shown: "Not shown here",
    unpick: "Unpick {title}",
    // Plural; see the translator guide. {count}: meetings picked.
    tag_meetings: "Tag {count:number|num} {{meeting|meetings}}",
    // Plural; see the translator guide. {count}: picked meetings that were deleted meanwhile.
    dropped: "{count:number|num} selected {{meeting is|meetings are}} no longer in the archive and {{was|were}} removed.",
    dismiss_dropped: "Dismiss the removal notice",
  },

  // What the Prepare panel says about the picked meetings (selectionModel.ts).
  selection: {
    length_not_recorded: "Length not recorded",
    // Plural; see the translator guide. {count}: words in the picked transcripts.
    words: "{count:number|num} {{word|words}}",
    // Plural; see the translator guide. {count}: words; some meetings did not record theirs.
    at_least_words: "At least {count:number|num} {{word|words}}",
    // In the selection bar and the Prepare panel.
    // Plural; see the translator guide. {max}: the most meetings one bundle can hold; {count}: how many to unpick.
    over_cap: "You can work with up to {max:number|num} {{max:meeting|meetings}} at once. Unpick {count:number|num} {{count:meeting|meetings}}.",
    // Plural; see the translator guide. {count}: picked meetings without a single meeting file.
    no_portable_audio: "{count:number|num} {{meeting predates|meetings predate}} the single-file format (marked in the list). Unpick {{it|them}} to prepare.",
  },

  // Renaming a room.
  room_name: {
    title: "Rename room",
    field: "Room name",
    // {name} is the name the room has when nobody has renamed it.
    default_name: "Default: {name}",
    current_saved: "Current saved name: {name}",
    current_saved_review: "Current saved name: {name}. Review it, then save again.",
    // Added after the server's own message about a conflicting change.
    current_saved_draft_kept: "Current saved name: {name}. Your draft is unchanged.",
    checking: "Checking room details…",
    scope: "This name is shared with everyone who can access this room in Cassini.",
    use_default: "Use default",
    invalid_characters: "Use a name without control characters.",
    // Plural; see the translator guide. {max}: the longest a name can be.
    invalid_length: "Use a name between 1 and {max:number|num} {{character|characters}}.",
  },

  // "Connect an agent": how to give an AI agent read access over MCP.
  connect_agent: {
    title: "Connect an agent",
    intro:
      "Claude Code, Codex or any MCP client can read the meetings you see here. It reads as you, and it can only read: it cannot mark, rename or delete anything.",
    close: "Close Connect an agent",
    address_heading: "Server address",
    copy_address: "Copy address",
    // Step 1. {title} is step_password_title in bold, {link} is step_password_link as a link.
    step_password: "{title} in {link}. Revoking it disconnects the agent.",
    step_password_title: "Create an app password",
    // Nextcloud's own menu path; use the words Nextcloud uses in this language.
    step_password_link: "Personal settings › Security",
    // Step 2. {title} is step_add_title in bold, {placeholder} is the text to replace in the command.
    step_add: "{title}. For Claude Code, with your app password in place of {placeholder}:",
    // A phrase put into step_add; the sentence carries the punctuation.
    step_add_title: "Add Cassini to your agent",
    // Shown inside the command; the reader replaces it with their password.
    password_placeholder: "<app password>",
    // Step 3. {title} is step_ask_title in bold, {example} is step_ask_example in italics.
    step_ask: "{title}, like {example}",
    // A phrase put into step_ask; the sentence carries the punctuation.
    step_ask_title: "Ask it something",
    step_ask_example: "“What was decided in yesterday's standup?”",
    more: "Other agents and the command line",
  },

  // The Help sheet's header (SupportPanel.svelte). Its body, the support
  // bundle download, comes from the Nextcloud app.
  support_panel: {
    title: "A recording missing, or something not working?",
    intro: "Download a support bundle and send it to whoever runs Cassini for you.",
    close: "Close Help",
  },

  // Importing meeting files.
  import: {
    // The Import button beside search, and what it says while imports run.
    button: "Import",
    // Plural; see the translator guide. {count}: files being imported.
    button_running: "Importing {count:number|num} {{file|files}}",
    // Plural; see the translator guide. {count}: files imported.
    button_done: "{count:number|num} {{file|files}} imported",
    // Plural; see the translator guide. {count}: imports that failed.
    button_failed: "{count:number|num} {{import|imports}} failed",
    title: "Import meetings",
    close: "Close import",
    intro:
      "Add meetings downloaded from Cassini, here or on another Nextcloud: the recording (.opus), or just its transcript (.json). Or add an audio recording made anywhere, and Cassini makes it a meeting.",
    drop_label: "Drop files to import",
    drop_here: "Drop files here",
    drop_more: "Drop more files",
    choose_files: "Choose files",
    note: "Speaker names, tags and the summary come with a Cassini file. An audio recording is transcribed and summarised here, with one speaker for the whole recording. You choose who can see each meeting before it is added.",
    share_all_with: "Share all with",
    share_all_placeholder: "A person, group or team",
    files_label: "Files to import",
    // Why a dropped file was skipped: it is not a meeting file from Cassini.
    // The other reasons are the file_* strings below.
    not_a_meeting: "Not a meeting file from Cassini or an audio recording, so it was skipped.",
    // An audio recording, before it is uploaded: the meeting's title and
    // when it started, both editable (#505).
    audio_title_label: "Title",
    audio_start_label: "Started",
    audio_title_empty: "Give the meeting a title.",
    audio_title_too_long: "This title is too long.",
    audio_start_invalid: "Choose a date and time that is not in the future.",
    reading: "Reading…",
    // {percent} is a number from 0 to 100.
    uploading_percent: "Uploading {percent}%",
    shared: "Shared",
    only_me: "Only me",
    // {name} is a file's or a person's name.
    remove_named: "Remove {name}",
    add_sharee_placeholder: "Add a person, group or team",
    group_people: "People",
    group_groups: "Groups",
    // Nextcloud Teams (formerly Circles).
    group_teams: "Teams",
    you: "You",
    // Beside "You" in the sharing list: the person importing the meeting.
    // Mid-sentence; use your language's capitalisation.
    importer: "importer",
    recent_heading: "Recent imports",
    clear_finished: "Clear finished",
    details: "Details",
    // After the row's status, for a meeting with no recording.
    transcript_only_suffix: "transcript only",
    cancel_named: "Cancel {name}",
    remove_title: "Delete the temporary upload and remove this attempt.",
    open: "Open",
    dismiss_title: "Hide this row. It stays in the server's import history.",
    // Plural; see the translator guide. {count}: files ready to import.
    ready: "{count:number|num} {{file|files}} ready",
    // Plural; see the translator guide. {count}: files ready to import; {skipped}: files skipped.
    ready_skipped: "{count:number|num} {{count:file|files}} ready · {skipped:number|num} skipped",
    importing: "Importing…",
    // Plural; see the translator guide. {count}: meetings to import.
    import_meetings: "Import {count:number|num} {{meeting|meetings}}",
    // What a running import says.
    running_uploading: "Uploading…",
    // Queued and next in the person's own queue. It starts when the server has
    // room: the server runs a few imports at a time, across everyone.
    running_waiting: "Waiting for the server…",
    // Plural; see the translator guide. {count}: the person's own imports that run before this one.
    running_queued: "Queued · {count:number|num} {{import|imports}} ahead",
    // The server is reading the uploaded file from the person's Files.
    running_fetching: "Fetching…",
    // The server is checking the file is a meeting it can import.
    running_checking: "Checking…",
    running_adding: "Adding…",
    // An audio recording's own steps (#505): converted, waiting while a call
    // is being recorded (recordings come first), then transcribed and
    // summarised. Transcribing can take a while.
    running_preparing_audio: "Preparing the audio…",
    running_waiting_for_recording: "Waiting for a recording to finish…",
    // Transcription cannot run yet: the speech model is being installed, or
    // the memory it needs is in use.
    running_waiting_for_transcription: "Waiting until it can be transcribed…",
    running_transcribing: "Transcribing…",
    // What a finished import says.
    settled_upload_failed: "Upload didn't finish",
    settled_server_failed: "Import on the server didn't finish",
    settled_failed: "Couldn't import this file",
    // Why the server could not import a file, when it knows (#510). Shown on
    // the row, beside Retry where retrying can help.
    failed_disk_short: "Too big to import right now. Ask your administrator.",
    failed_stalled: "The download from your Files stopped. Try again.",
    failed_timed_out: "The import took too long. Try again.",
    failed_invalid_file: "Not a valid meeting file from Cassini",
    // An import of a recording Cassini already holds (#475), which is not
    // imported twice. The person can already open that meeting.
    failed_duplicate: "You already have this recording",
    // The same, but the meeting is someone else's: nothing more is said of it.
    failed_duplicate_hidden: "This recording is already in Cassini, in a meeting you can't open",
    // The same for an audio recording: unreadable, or longer than allowed.
    failed_invalid_audio: "This audio can't be used: it can't be read, or it is longer than 12 hours",
    settled_staged: "Uploaded, not started",
    // Shown while Remove or Cancel is waiting for the server.
    removing: "Removing…",
    canceling: "Canceling…",
    // Shown under "Uploaded, not started" so the person knows what happened and what Retry and Remove do.
    staged_hint: "Upload finished, import didn't start. Retry starts it without uploading again; Remove deletes the temporary upload.",
    staged_duplicate_hint: "An import with this name already finished. If it was the same file, Remove deletes this extra upload; Retry starts another import attempt.",
    staged_active_hint: "An import with this name is already running. If it is the same file, Remove deletes this extra upload; Retry starts another import attempt.",
    staged_removed_hint: "The temporary upload was cleaned up before the import started. Add the file again to import it.",
    settled_canceled: "Canceled",
    settled_imported: "Imported",
    // An audio recording that has become a meeting.
    settled_created: "Meeting created",
    // Parts of a dropped file's summary line, joined with " · ".
    preview_transcript_only: "Transcript only",
    // A dropped audio recording, to be transcribed here.
    preview_audio: "Audio recording · transcribed here",
    // Plural; see the translator guide. {count}: speakers in the file.
    preview_speakers: "{count:number|num} {{speaker|speakers}}",
    // Plural; see the translator guide. {count}: tags in the file.
    preview_tags: "{count:number|num} {{tag|tags}}",
    preview_summary: "summary",
    duration_under_minute: "under a minute",
    // Who can open an imported meeting.
    sharing_only_you: "Only you",
    sharing_only_you_title: "Only you can open this meeting.",
    // Plural; see the translator guide. {count}: people or groups, the importer included.
    sharing_shared_with: "Shared with {count:number|num} {{recipient|recipients}}",
    // Nobody can open it yet: Cassini is still waiting to share it.
    sharing_not_yet: "Not shared yet",
    // After the sharing line, when Nextcloud's limit on new shares held some
    // recipients back (#484). Plural; see the translator guide.
    sharing_waiting: "{count:number|num} waiting",
    // On hover. {names} is a list of people and groups.
    sharing_waiting_title: "Nextcloud lets Cassini create only 20 shares every 10 minutes. Cassini will share this meeting with {names} as soon as it can; nobody needs to do anything.",
    // After the sharing line, when Nextcloud refused some recipients. Plural; see the translator guide.
    sharing_not_shared: "{count:number|num} not shared",
    // On hover. {names}: people or groups, each with Nextcloud's reason in brackets.
    sharing_not_shared_title: "Nextcloud refused to share it with {names}.",
    // The first name in the list of who can open it.
    sharing_you: "you",
    // {name} is a Nextcloud group's name.
    sharee_group: "{name} (group)",
    sharee_team: "{name} (team)",
    // The badge beside a search result.
    kind_group: "group",
    kind_team: "team",
    sharee_placeholder: "Add a person or group…",
    sharee_search_failed: "Could not search people right now.",
    sharee_searching: "Searching…",
    sharee_none: "Nobody matches that.",
    // Why a dropped file was skipped, on its row in the list.
    file_empty: "This file is empty, so it was skipped.",
    // {limit}: the largest file this server imports, such as "4 GiB" or "500 MiB".
    file_too_large: "This file is larger than {limit}, so it was skipped.",
    file_unreadable: "This file couldn't be read, so it was skipped. Try adding it again.",
    file_damaged: "This file is damaged or incomplete, so it was skipped. If it came from Cassini, download it again and retry.",
    file_newer: "This file was made by a newer version of Cassini, so it was skipped. Ask your administrator to update Cassini.",
    // A picked file whose recording Cassini already holds (#475): it is not
    // uploaded. The person can already open that meeting.
    file_duplicate: "You already have this recording, so it was skipped.",
    // The same, but the meeting is someone else's: nothing more is said of it.
    file_duplicate_hidden: "This recording is already in Cassini, in a meeting you can't open, so it was skipped.",
    untitled: "Untitled meeting",
    // Asking the owner of the meeting that holds a recording the person can't
    // open to share it (#475). The owner gets a notification and decides;
    // the person is never told who that is.
    ask_access: "Ask for access",
    access_asked: "Asked. You'll see the meeting if they share it with you.",
    access_already_asked: "You already asked this week.",
    access_visible: "You can open this meeting now.",
    access_gone: "Cassini no longer has this recording. You can import it again.",
    access_no_one: "Cassini can't tell who has this meeting. Ask your administrator.",
    access_limited: "You've asked for access many times today. Try again tomorrow.",
    access_unavailable: "Cassini can't send notifications here. Ask your administrator.",
    access_error: "Couldn't ask for access. Try again.",
  },

  // Tags: picking, the chip, and the Manage tags sheet.
  tags: {
    picker_label: "Tag",
    find_or_create: "Find or create a tag",
    find: "Find a tag",
    list_label: "Tags",
    // Plural; see the translator guide. {count}: meetings with the tag.
    meetings: "{count:number|num} {{meeting|meetings}}",
    // {name} is the new tag's name, shown in bold.
    create: "Create {name}",
    // {name} is a colour from `colors`.
    colour_named: "Colour: {name}",
    colour_for: "Colour for “{name}”",
    none_yet_create: "No tags yet. Type a name to create one.",
    remove_named: "Remove {name}",
    colour_picker: "Tag colour",
    icon_picker: "Tag icon",
    no_icon: "No icon",
    name_field: "Tag name",
    colour: "Colour",
    icon: "Icon",
    // {name} is an icon from `icons`.
    icon_named: "Icon: {name}",
    add_icon: "Add an icon",
    // {name} is the other tag's name.
    already_exists: "“{name}” already exists.",
    merge_instead: "Merge into “{name}” instead",
    // The Manage tags sheet.
    manager_title: "Manage tags",
    // Plural; see the translator guide. {count}: tags.
    manager_count: "{count:number|num} {{tag|tags}}",
    manager_close_scrim: "Close Manage tags",
    none_yet: "No tags yet.",
    menu_rename: "Rename",
    menu_colour: "Change colour",
    menu_merge: "Merge into…",
    menu_delete: "Delete…",
    delete_title: "Delete “{name}”?",
    merge_title: "Merge “{name}” into “{into}”?",
    merge: "Merge",
    merge_into: "Merge “{name}” into",
    edit_named: "Edit {name}",
    last_change: "Last change to {name}",
    actions_for: "Actions for {name}",
    run_again: "Run again",
    // How much of the archive a tag is on.
    counts_unused: "Not used yet",
    // Plural; see the translator guide. {count}: meetings with the tag.
    counts_in: "Used in {count:number|num} {{meeting|meetings}}",
    // Plural; see the translator guide. {times}: places the tag is on, across {count} meetings.
    counts_times: "Used {times:number|num} {{times:time|times}} in {count:number|num} {{count:meeting|meetings}}",
    confirm_none: "None of your meetings use it.",
    // Plural; see the translator guide. {count}: your meetings the change updates. English
    // says "meetings" in both forms ("1 of your meetings"); use your language's forms.
    confirm: "Updates {count:number|num} of your {{meetings|meetings}}. Meetings that are in rooms you can't access will keep the old tag.",
    // {name} is a person, {when} how long ago ("2 days ago").
    changed_by: "Changed by {name}",
    changed_by_when: "Changed by {name} · {when}",
    job_updating: "Updating {done} of {total}…",
    job_stopped: "Stopped before it finished.",
    // Plural; see the translator guide. {count}: meetings the change failed on.
    job_failed: "{count:number|num} {{meeting|meetings}} couldn't be updated",
    busy: "You already have a change running.",
    change_failed: "That change didn't go through. Try again.",
    // Errors from the server about tags and marks.
    error_unresolved: "Remove the marks that can't be placed first.",
    error_busy: "Tags are being changed elsewhere. Try again in a moment.",
    colors: {
      slate: "Slate",
      red: "Red",
      orange: "Orange",
      amber: "Amber",
      green: "Green",
      teal: "Teal",
      cyan: "Cyan",
      blue: "Blue",
      indigo: "Indigo",
      violet: "Violet",
      purple: "Purple",
      pink: "Pink",
    },
    // A tag icon's name, on hover and for screen readers.
    icons: {
      star: "Star",
      flag: "Flag",
      bolt: "Bolt",
      bookmark: "Bookmark",
      check: "Check",
      alert: "Alert",
      bug: "Bug",
      heart: "Heart",
      question: "Question",
      lightbulb: "Lightbulb",
      target: "Target",
      users: "Users",
      calendar: "Calendar",
      money: "Money",
      lock: "Lock",
      chat: "Chat",
    },
  },

  // Tagging from the list and the selection bar (listTags.ts).
  list_tags: {
    // Plural; see the translator guide. {count}: tag updates.
    saving: "Saving {count:number|num} tag {{update|updates}}…",
    // {title} is a meeting's title; {reason} is why it failed.
    confirm_failed_meeting: "Could not confirm the tag update for “{title}”: {reason}",
    // Plural; see the translator guide. {count}: meetings.
    confirm_failed_meetings: "Could not confirm the tag update for {count:number|num} {{count:meeting|meetings}}: {reason}",
    tag_failed_meeting: "Could not tag “{title}”: {reason}",
    // Plural; see the translator guide. {count}: meetings.
    tag_failed_meetings: "Could not tag {count:number|num} {{count:meeting|meetings}}: {reason}",
    untag_failed_meeting: "Could not untag “{title}”: {reason}",
    // Plural; see the translator guide. {count}: meetings.
    untag_failed_meetings: "Could not untag {count:number|num} {{count:meeting|meetings}}: {reason}",
    // Plural; see the translator guide. {count}: meetings.
    tagged: "Tagged {count:number|num} {{meeting|meetings}}",
    // Plural; see the translator guide. {count}: meetings.
    untagged: "Untagged {count:number|num} {{meeting|meetings}}",
    tagged_partial: "Tagged {done} of {total} — {failed} failed",
    untagged_partial: "Untagged {done} of {total} — {failed} failed",
    // Plural; see the translator guide. {max}: the most meetings one change can tag.
    too_many: "Tag at most {max:number|num} {{meeting|meetings}} at once.",
  },

  // Loading and searching the list.
  catalog: {
    // {status} is an HTTP status code.
    load_failed: "Could not load the meeting list (HTTP {status}).",
  },
  search: {
    unreachable: "Could not reach the search index.",
    rate_limited: "Too many searches just now — try again in a moment.",
    not_ready: "The search index is not ready yet.",
    failed: "Could not search the meetings (HTTP {status}).",
    unreadable: "The search index answered something this viewer cannot read.",
  },
  // Grouping the list.
  rooms: {
    // The group for meetings that were not recorded in a Talk room.
    no_room: "No room",
    // The month heading for meetings with no date.
    undated: "Undated",
  },
  // Downloading meeting files.
  export_transfer: {
    // {title} is the meeting's title.
    no_file: "{title} has no meeting file to download.",
    download_failed: "Couldn't download the meeting file for {title} ({status}).",
    no_files: "No meeting files to download.",
    too_large: "The selected meeting files are too large for one download.",
  },

  // Small shared controls.
  ui: {
    copy_command: "Copy command",
    copy_blocked: "Copying is blocked here. It is selected: press ⌘C or Ctrl+C.",
    confirm_delete: "Delete",
    confirm_cancel: "Cancel",
  },
};

export default browse;
