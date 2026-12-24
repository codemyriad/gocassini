// Topic suggestions (docs/topic-suggestions.md): the topic library, the
// suggestions on a meeting, Needs review, proposed topics, and the topic parts
// of Manage tags and the rail.
//
// Keys are grouped by component or module, in snake_case. See docs/translations.md.
//
// Words used for one thing everywhere (keep them in a translation too):
// - Confirm: accept a suggestion; it becomes an ordinary tag. "Tag N passages"
//   is another action: tagging only the passages chosen.
// - Not this meeting: reject a suggestion for one meeting.
// - Undo: take back a decision just made. Reopen: an older decision.
//   Restore: a retired topic, or a dismissed or linked proposed topic.
// - Proposed topic: a subject that keeps coming up in a room, offered for naming.
// - Built-in: a topic Cassini installs.
// - Checked: Cassini has read a meeting for topics. Compared: the passage
//   preview of a definition being written. Validated: a language Cassini's
//   suggestions were tested on.
// - Room: a Nextcloud Talk room, where meetings are recorded.
//
// A count is one key with typesafe-i18n's plural syntax ({{meeting|meetings}});
// the code passes the raw number (docs/translations.md).
const topics = {
  // Words several topic screens share.
  shared: {
    // The badge that marks a topic screen as a preview.
    preview_badge: "Preview",
    // The one line that says the feature is a preview, wherever it is marked.
    preview_note: "Topic suggestions are a preview. They can be wrong or miss topics, and have been tested on English meetings only.",
    // Under a topic's definition while it is written.
    topic_notice: "People who can tag meetings can see this topic’s name and definition.",
    // A topic whose definition is longer than the topic model reads.
    too_long_note: "Too long for Cassini: this definition is longer than the topic model can read, so the topic is not suggested. Shorten it.",
    // How a built-in topic is found, by the part of the meeting it looks in.
    starter_note_opening: "Built-in topic. Cassini looks for typical English phrases near the start of the meeting, and one matching passage is enough.",
    starter_note_closing: "Built-in topic. Cassini looks for typical English phrases near the end of the meeting, and one matching passage is enough.",
    starter_note_anywhere: "Built-in topic. Cassini looks for typical English phrases anywhere in the meeting, and one matching passage is enough.",
    // Shown when someone changes a built-in topic's definition.
    starter_edit_warning: "With your own definition this becomes an ordinary topic: Cassini stops looking for those phrases and suggests it only for longer discussions that match your text. Its history can bring the built-in wording back.",
    // Above the possible missed matches of a built-in topic.
    starter_missed_note: "These passages are close to the definition, but contain none of the phrases this built-in topic looks for, or are in another part of the meeting. Changing the definition will not add them.",
    // The counter under a definition. Plural; see the translator guide. {count}: characters.
    definition_left: "{count:number|num} {{character|characters}} left",
    // Plural; see the translator guide. {count}: characters over the limit.
    definition_over: "{count:number|num} {{character|characters}} over the limit",
    // A refused change that may work on a second try.
    did_not_work: "That did not work. Try again.",
    // A topic changed by someone else while this person edited it.
    edit_conflict: "Someone else changed this topic while you were editing. What you typed is kept. Check it, then save again.",
    // Under a refused save: what the topic says now. {definition} is its definition.
    current_definition: "Current definition: {definition}",
    // A text quoted from a meeting or a name. {text} is the quoted words.
    quoted: "“{text}”",
    // Between the items of a line of facts: "14 Oct · Team · 3 matching passages".
    separator: " · ",
    // Between the items of a list of names or reasons: "Team, Board".
    list_separator: ", ",
    // After a link that opens in another browser tab, for screen readers.
    new_tab: "(opens in a new tab)",
  },

  // Why the topic library refused a change, and what to do next.
  refusal: {
    // {name} is the topic's name as typed.
    label_taken_named: "“{name}” is already a topic. Choose another name.",
    label_taken: "Another topic already has that name. Choose another name.",
    topic_retired_named: "“{name}” was a topic that has been retired.",
    topic_retired: "That topic has been retired.",
    label_exists_named: "Another tag on your meetings is already called “{name}”. Choose another name, or merge the two in the Tags tab.",
    label_exists: "Another tag on your meetings is already called that name. Choose another name, or merge the two in the Tags tab.",
    busy: "Another tag change of yours is still running. Wait for it to finish, then try again.",
    revision_conflict: "Someone else changed this topic meanwhile. Try again.",
    rate_limited: "You have changed many definitions in the last hour. Try again later.",
    library_full: "The library already has the most topics it can hold. Retire one first.",
    disabled: "Topic suggestions were switched off on this server, so nothing was saved. An administrator can switch them on again.",
    not_found: "This topic is no longer in the library. Close this and check the list.",
    request_collision: "That change did not go through. Try again.",
    // Removing a wording from a topic's history.
    current_revision: "This is the topic's current wording, so it cannot be removed from the history. Edit the topic to change it.",
    not_allowed: "Only the person who wrote this wording, or an administrator, can remove it from the history.",
    label_invalid: "The name must be 1 to 64 characters, on one line.",
    // {limit} is the most characters a definition may have.
    definition_invalid: "The definition must be 1 to {limit:number|num} characters.",
    index_preparing: "Cassini is still preparing its tag index. Try again in a moment.",
  },

  // Why the passage preview of a definition did not run.
  preview_failure: {
    rate_limited: "You have previewed many new definitions in a short time. The preview starts by itself in a moment.",
    // Plural; see the translator guide. {seconds}: seconds to wait.
    rate_limited_seconds: "You have previewed many new definitions in a short time. The preview starts by itself in about {seconds:number|num} {{seconds:second|seconds}}.",
    // Plural; see the translator guide. {minutes}: minutes to wait, 2 or more.
    rate_limited_minutes: "You have previewed many new definitions in a short time. The preview starts by itself in about {minutes:number|num} {{minutes:minute|minutes}}.",
    unavailable: "The passage preview is not available on this server right now.",
    too_long: "This definition is longer than the topic model can read. Shorten it to preview matches.",
    waiting: "The preview of a new definition waits while a meeting is being recorded or transcribed. It starts by itself when that has finished.",
    preparing: "Cassini is still preparing the topics. The preview starts by itself when they are ready.",
    busy: "Other previews are running. This one starts by itself in a moment.",
    model: "The preview needs the topic model, which is not ready on this server. An administrator can check it in the Cassini settings.",
    disabled: "Topic suggestions were switched off on this server.",
    shorten: "Shorten the definition to preview matches.",
    gone: "This topic is no longer in the library.",
    failed: "The passage preview failed.",
  },

  // What a topic covers among the meetings the reader can read.
  // Plural; see the translator guide. {meetings}: meetings with the tag.
  usage: "On {meetings:number|num} {{meetings:meeting|meetings}}",
  // Plural; see the translator guide. {meetings}: meetings with the tag; {pending}: suggestions waiting for review.
  usage_pending: "On {meetings:number|num} {{meetings:meeting|meetings}} · {pending:number|num} to review",

  // Before a tag's name is shown to everyone who can tag.
  room_warning: {
    general: "This keeps an existing tag. Describing it shows its name to everyone who can tag.",
    // {rooms} is a list of room names, or "one room".
    only: "This tag is only on meetings from {rooms} that you can read. Describing it shows its name to everyone who can tag.",
    several: "This tag is on meetings from {rooms}. Describing it shows its name to everyone who can tag.",
    // {rooms} when the room's name is not known to the reader.
    one_room: "one room",
  },

  // A meeting's suggestions.
  meeting: {
    suggestion_note: "Suggested from the transcript. Not saved to the recording until someone confirms it.",
    unvalidated_note: "Suggestions have not been validated for this meeting's language.",
    unresolved_note: "This meeting's audio changed since its tags were made. Its old tags need attention first, in the transcript, before a topic can be confirmed.",
    // Why a topic was suggested. Plural; see the translator guide. {count}: passages.
    why_starter: "{{count:One matching passage|?? matching passages}}",
    why_short_strong: "One short, focused discussion",
    // Plural; see the translator guide. {minutes}: minutes of discussion.
    why_discussed: "Discussed for about {{minutes:a minute|?? minutes}}",
    // Plural; see the translator guide. {minutes}: minutes; {passages}: passages, 2 or more.
    why_discussed_across: "Discussed for about {{minutes:a minute|?? minutes}} across {passages:number|num} passages",
    // Plural; see the translator guide. {minutes}: minutes; {brief}: passages that only mention the topic.
    why_discussed_brief: "Discussed for about {{minutes:a minute|?? minutes}}, and mentioned briefly in {brief:number|num} more {{brief:passage|passages}}",
    // Plural; see the translator guide. {minutes}: minutes; {passages}: passages, 2 or more; {brief}: passages that only mention the topic.
    why_discussed_across_brief: "Discussed for about {{minutes:a minute|?? minutes}} across {passages:number|num} passages, and mentioned briefly in {brief:number|num} more {{brief:passage|passages}}",
    // A meeting with no suggestions to review yet.
    note_waiting: "Topic suggestions: this meeting is waiting to be checked.",
    note_not_checked: "Topic suggestions: this meeting has not been checked yet.",
    // {reason} is one of the reasons below.
    note_unavailable: "Topic suggestions: this meeting could not be checked ({reason}).",
    note_blocked: "Topic suggestions: this meeting could not be checked (checking it failed). An administrator can retry it.",
  },

  // Why Cassini could not check a meeting, as {reason} in a sentence.
  reason: {
    no_transcript: "no transcript",
    transcript_has_no_words: "the transcript is empty",
    transcript_integrity: "the transcript is damaged",
    unsupported_format: "it was published in an older file format",
    recording_missing: "the recording is missing",
    transcription_disabled: "transcription was off",
    // A reason this version does not know.
    unknown: "it could not be read",
    // A meeting whose checking failed several times.
    blocked: "checking failed",
  },

  // The line of coverage over the meetings the reader can read: its parts
  // joined by shared.separator, inside `line`.
  coverage: {
    // {parts} is the parts below, joined.
    line: "{parts}.",
    // Plural; see the translator guide. {visible}: meetings the reader can see; {checked}: of them, checked.
    checked: "Checked {checked:number|num} of the {visible:number|num} {{visible:meeting|meetings}} you can see",
    // Plural; see the translator guide. {count}: meetings.
    waiting: "{count:number|num} {{meeting|meetings}} waiting",
    // Plural; see the translator guide. {count}: meetings. {reasons} is a list of reasons.
    unavailable: "{count:number|num} {{count:meeting|meetings}} could not be checked ({reasons})",
    // Plural; see the translator guide. {count}: meetings.
    not_checked: "{count:number|num} {{meeting|meetings}} not checked yet",
    // Plural; see the translator guide. {count}: meetings.
    unvalidated: "{count:number|num} {{count:meeting|meetings}} in {{count:a language|languages}} not yet validated",
    // Plural; see the translator guide. {count}: meetings.
    unknown_language: "{count:number|num} {{meeting|meetings}} in an unknown language",
    limits: "A missing suggestion does not mean the topic was absent: short mentions are missed, and speech-recognition errors carry through.",
  },

  // On a review row: what a suggestion rests on.
  queue_why: {
    short_strong: "one short, focused discussion",
    // Plural; see the translator guide. {count}: passages.
    starter: "{{count:one matching passage|?? matching passages}}",
    // Plural; see the translator guide. {count}: words.
    words: "{count:number|num} {{word|words}} about this topic",
  },

  // A meeting list row's badge. {count}: suggestions waiting on the meeting.
  suggested_badge: "{count:number|num} suggested",

  // The question before words from a room's meetings go to the shared library.
  // {room} is the room's name; {terms} the words, as a list.
  terms_notice: {
    room_terms: "This wording reuses words from meetings in {room}: {terms}. Everyone who can tag will see them. Change the words, or save it as it is.",
    room: "This wording reuses words from meetings in {room}. Everyone who can tag will see them. Change the words, or save it as it is.",
    terms: "This wording reuses words from the meetings: {terms}. Everyone who can tag will see them. Change the words, or save it as it is.",
    plain: "This wording reuses words from the meetings. Everyone who can tag will see them. Change the words, or save it as it is.",
  },

  // One suggestion's popover: its evidence and the decision.
  popover: {
    // {label} is the topic's name.
    label: "Suggested topic: {label}",
    show_less: "Show less",
    show_whole: "Show the whole definition",
    choose_passages: "Choose passages to tag",
    // {number} is the passage's place in the list; {time} its time in the meeting.
    include_passage: "Include passage {number} at {time}",
    show_transcript_at: "Show transcript at {time}",
    // A passage that only mentions the topic.
    brief_mention: "Brief mention",
    not_this_meeting: "Not this meeting",
    confirm: "Confirm",
    // {max} is the most passages one decision tags.
    choose_up_to: "Choose up to {max:number|num} passages.",
    // Tags only the chosen passages. Plural; see the translator guide. {count}: passages.
    tag_passages: "Tag {count:number|num} {{passage|passages}}",
  },

  // The suggested topics on a meeting page.
  suggested: {
    group_label: "Suggested topics",
    // Before the chips.
    heading: "Suggested",
    // {label} is the topic's name.
    chip_label: "Suggested topic {label}",
    show_fewer: "Show fewer",
    // Plural; see the translator guide. {count}: suggestions not shown.
    show_more: "Show {count:number|num} more {{suggestion|suggestions}}",
    // {count}: topics decided on this meeting.
    decided: "Decided for this meeting ({count:number|num})",
    // What became of a decided topic.
    status_confirmed: "confirmed",
    status_already_tagged: "already tagged",
    status_rejected: "not this meeting",
    reopen: "Reopen",
    reopen_label: "Reopen “{label}”",
    undo: "Undo",
    undo_label: "Undo confirming “{label}”",
    remove_tag_to_reopen: "Remove the tag to reopen",
    stale: "Suggestions could not be refreshed.",
    // After a decision, with an Undo button. {label} is the topic's name.
    toast_confirmed: "Confirmed “{label}”.",
    // Plural; see the translator guide. {count}: passages tagged.
    toast_tagged: "Tagged {count:number|num} {{passage|passages}} with “{label}”.",
    toast_rejected: "“{label}” won't be suggested for this meeting.",
    undo_failed: "The change to “{label}” could not be undone.",
    // Why a decision did not go through.
    evidence_changed: "The suggested passages changed. Open the topic to review them again.",
    marks_unresolved: "This meeting's old tags need attention before a topic can be confirmed.",
    decided_meanwhile: "Someone decided this meanwhile.",
    still_tagged: "“{label}” is still a tag on this meeting. Remove the tag first.",
    retired: "“{label}” has been retired, so it is no longer suggested.",
  },

  // Needs review: the suggestions across the reader's meetings.
  review: {
    title: "Needs review",
    close_label: "Close Needs review",
    switched_off: "Topic suggestions are switched off.",
    load_failed: "The suggestions could not be loaded.",
    // What a decision did. {label} is the topic's name, {title} the meeting's title.
    confirmed_one: "Confirmed “{label}” on “{title}”.",
    // Plural; see the translator guide. {count}: meetings.
    confirmed_many: "Confirmed “{label}” on {count:number|num} {{meeting|meetings}}.",
    rejected_one: "“{label}” will not be suggested for “{title}”.",
    // Plural; see the translator guide. {count}: meetings.
    rejected_many: "“{label}” will not be suggested for {count:number|num} {{meeting|meetings}}.",
    retired: "“{label}” was retired meanwhile, so it is no longer suggested.",
    gone_one: "“{title}” was already decided by someone else.",
    // Plural; see the translator guide. {count}: meetings.
    gone_many: "{count:number|num} {{meeting was|meetings were}} already decided by someone else.",
    missing_one: "“{title}” is no longer available to you.",
    // Plural; see the translator guide. {count}: meetings.
    missing_many: "{count:number|num} {{meeting is|meetings are}} no longer available to you.",
    unresolved_one: "“{title}” has old tags that need attention first.",
    // Plural; see the translator guide. {count}: meetings.
    unresolved_many: "{count:number|num} {{meeting has|meetings have}} old tags that need attention first.",
    failed_one: "“{title}” could not be changed. Try again.",
    // Plural; see the translator guide. {count}: meetings.
    failed_many: "{count:number|num} {{meeting|meetings}} could not be changed. Try again.",
    // What an Undo did.
    undone_one: "Undone: “{label}” is suggested again for “{title}”.",
    // Plural; see the translator guide. {count}: meetings.
    undone_many: "Undone: “{label}” is suggested again for {count:number|num} {{meeting|meetings}}.",
    // The decision was taken back, but the topic's definition or the
    // meeting's transcript changed since, and the topic is not suggested for
    // the meeting now. "now" matters: a later check of the meeting can
    // suggest the topic again.
    undone_withdrawn_one: "Undone: “{label}” is not suggested for “{title}” now.",
    // Plural; see the translator guide. {count}: meetings.
    undone_withdrawn_many: "Undone: “{label}” is not suggested for {count:number|num} {{meeting|meetings}} now.",
    // The decision was taken back, but the meeting could not be read again to
    // see whether the topic is still suggested.
    undone_unread_one: "Undone. Open “{title}” to see whether “{label}” is still suggested.",
    // Plural; see the translator guide. {count}: meetings.
    undone_unread_many: "Undone for {count:number|num} {{meeting|meetings}}. Open them to see whether “{label}” is still suggested.",
    changed_again_one: "“{title}” changed again meanwhile and could not be undone.",
    // Plural; see the translator guide. {count}: meetings.
    changed_again_many: "{count:number|num} {{meeting|meetings}} changed again meanwhile and could not be undone.",
    undo_failed_one: "“{title}” could not be undone. Try again.",
    // Plural; see the translator guide. {count}: meetings.
    undo_failed_many: "{count:number|num} {{meeting|meetings}} could not be undone. Try again.",
    undo: "Undo",
    // The keys are fixed: C confirms and R rejects in every language.
    keys_hint: "Arrows move, Space selects, C confirms, R says “not this meeting”.",
    loading: "Loading suggestions…",
    // Plural; see the translator guide. {room} is the room's name; {others}: suggestions in other rooms.
    empty_room_named: "Nothing to review in {room}. {others:number|num} {{others:suggestion waits|suggestions wait}} in other rooms.",
    // Plural; see the translator guide. {others}: suggestions in other rooms.
    empty_room: "Nothing to review in this room. {others:number|num} {{others:suggestion waits|suggestions wait}} in other rooms.",
    show_all_rooms: "Show all rooms",
    empty_waiting: "Meetings are waiting to be checked. Open Needs review again after processing finishes.",
    empty_no_meetings: "No meetings to review here.",
    empty_not_checked: "An administrator can check past meetings in Settings.",
    empty_done: "Nothing to review. To try another topic, open Manage tags → Topics.",
    // {label} is the topic's name.
    group_label: "Suggested: {label}",
    // Plural; see the translator guide. {count}: meetings with the suggestion.
    group_meetings: "{count:number|num} {{meeting|meetings}}",
    confirm_selected: "Confirm selected",
    // {count}: meetings selected.
    confirm_selected_count: "Confirm selected ({count:number|num})",
    not_these_meetings: "Not these meetings",
    // Plural; see the translator guide. {count}: the most meetings one decision takes.
    select_first: "Select first {count:number|num} {{meeting|meetings}}",
    select_all: "Select all shown meetings",
    // Plural; see the translator guide. {count}: the most meetings one decision takes.
    at_most: "At most {count:number|num} {{meeting|meetings}} at once.",
    // {title} is the meeting's title, {label} the topic's name.
    select_row: "Select {title} for {label}",
    // {time} is the passage's time in the meeting.
    passage_label: "Open passage at {time}",
    passage: "Passage at {time}",
    confirm: "Confirm",
    confirm_row: "Confirm {label} on {title}",
    not_this_meeting: "Not this meeting",
    reject_row: "Not this meeting: {label} on {title}",
    show_more: "Show more",
  },

  // Writing a topic's name and definition.
  editor: {
    // Two examples to start from. They are filled in as the name and the definition.
    example_pricing_label: "Pricing",
    example_pricing_definition: "Deciding what to charge customers: price points, a free tier versus paid plans, subscriptions, discounts and what customers are willing to pay.",
    example_naming_label: "Product naming",
    example_naming_definition: "Brainstorming possible names for a product and deciding which name to use.",
    new_label: "New topic",
    // {label} is the topic's name.
    edit_label: "Edit topic {label}",
    start_example: "Start with an example",
    name: "Topic name",
    // {name} is the colour's name.
    colour: "Colour: {name}",
    colour_picker: "Topic colour",
    definition: "What is this topic about?",
    definition_hint: "Describe one subject in the language people use in your meetings.",
    definition_placeholder: "For example: Preparing a software release, testing it on staging, and deciding when to publish it.",
    save_failed: "The topic could not be saved. Try again.",
    // After "… was a topic that has been retired.", one line made of three
    // pieces always shown in this order: the button "Restore", the word "or",
    // and the button "create a separate topic". Translate each so that the
    // line reads as one sentence in that order.
    restore: "Restore",
    or: "or",
    create_separate: "create a separate topic",
    // {label} is the topic's current name.
    current_name: "Current name: {label}",
    create: "Create topic",
  },

  // The passage preview under a definition being written.
  examples: {
    title: "Passage preview",
    finding: "Finding passages…",
    no_meetings: "No checked meetings to compare yet.",
    // Plural; see the translator guide. {matched}: matching passages; {checked}: meetings compared; {available}: meetings Cassini has checked.
    line_all: "{matched:number|num} matching {{matched:passage|passages}} · {checked:number|num} of {available:number|num} checked {{available:meeting|meetings}} compared.",
    // As line_all, for one page of the matches. {first} and {last} are the first and last match shown.
    line_page: "Showing {first}–{last} of {matched:number|num} matching {{matched:passage|passages}} · {checked:number|num} of {available:number|num} checked {{available:meeting|meetings}} compared.",
    updating: "Updating…",
    matching: "Matching passages",
    missed: "Possible missed matches",
    missed_note: "Of the passages Cassini would skip, these are the most similar to your definition. If one belongs under this topic, try adjusting the definition.",
    pages_label: "Matching passage pages",
    previous: "Previous",
    page_label: "Match page",
    // {page} and {count} are page numbers.
    page_of: "Page {page} of {count}",
    next: "Next",
    back: "Back to preview",
    // A matching passage's link. {title} is the meeting's title, {day} its day, {time} the passage's time in the meeting.
    passage_link: "{title} · {day} · at {time}",
    excerpt_unavailable: "Excerpt unavailable",
    // Plural; see the translator guide. {count}: matching passages.
    browse_all: "Browse all {count:number|num} {{match|matches}}",
  },

  // Proposed topics: subjects that keep coming up in a room.
  inbox: {
    intro: "Subjects that keep coming up in a room's meetings and that no topic covers yet. You only see a proposed topic when you can read every meeting it comes from.",
    room: "Room",
    all_rooms: "All rooms",
    unnamed_room: "Unnamed room",
    // {label} is the topic's name.
    sharpened: "“{label}” has its new definition.",
    sharpen_failed: "The definition could not be saved. Try again.",
    sharpen_label: "Definition of {label}",
    sharpen_question: "Sharpen the definition of “{label}” so it covers the proposed topic too?",
    new_definition: "New definition",
    not_now: "Not now",
    save_definition: "Save definition",
    save_definition_anyway: "Save definition anyway",
    decided_keep: "Someone else already decided about this proposed topic. To keep what you typed, copy it and use New topic in the Topics tab.",
    // {name} is the name typed.
    retired_name: "“{name}” was a topic that has been retired. Restore it in the Topics tab, choose another name, or create a separate topic with this name.",
    create_failed: "The topic could not be created. Try again.",
    decided: "Someone else already decided about this proposed topic. The list is up to date now.",
    retired_meanwhile: "That topic has been retired meanwhile. Choose another topic.",
    // {label} is the new topic's name.
    created: "“{label}” is a topic now. Its suggestions will need review like any other.",
    load_failed: "Proposed topics could not be loaded.",
    loading: "Loading proposed topics…",
    empty: "No proposed topics right now. Cassini looks at each room again after new meetings, and once a night.",
    // {name} is the proposed topic's name, made from the meetings' words.
    card_label: "Proposed topic: {name}",
    proposed: "Proposed",
    // Plural; see the translator guide. {meetings}: meetings; {days}: days they were on. {room} is the room's name.
    card_meta: "{meetings:number|num} {{meetings:meeting|meetings}} on {days:number|num} {{days:day|days}} · {room}",
    flag_edges: "mostly greetings and wrap-ups",
    flag_routine: "in most of the room's meetings",
    // {room} is the room's name; {words} a list of words.
    words_from: "Words from meetings in {room}: {words}",
    // {name} is the proposed name, shown in bold.
    proposed_as: "Proposed as: {name}",
    // After the proposed name. {room} is the room's name; {words} a list of words.
    proposed_words: "words from meetings in {room}: {words}",
    // {label} is a topic's name.
    nearest: "Close to the topic “{label}”: link it there if it is the same thing.",
    name_placeholder: "Name it in your words",
    definition: "Definition",
    definition_placeholder: "What is this topic about?",
    create_separate: "Create a separate topic",
    create: "Create topic",
    create_anyway: "Create topic anyway",
    link_target: "Topic to link to",
    choose_topic: "Choose a topic",
    link: "Link",
    linked_done: "Linked to that topic.",
    link_to_topic: "Link to topic",
    dismiss: "Dismiss",
    dismissed_done: "Dismissed: it will not be proposed again.",
    // {count}: dismissed proposed topics.
    dismissed: "Dismissed ({count:number|num})",
    restore: "Restore",
    // {name} is the proposed topic's name.
    restore_label: "Restore {name}",
    restored: "Restored.",
    // {count}: proposed topics linked to a topic.
    linked: "Linked ({count:number|num})",
    linked_to: "linked to “{label}”",
    restored_linked: "Restored: “{name}” is a proposed topic again.",
  },

  // The Topics tab of Manage tags.
  panel: {
    intro: "Cassini suggests these topics for meetings by comparing transcripts with each definition. Someone confirms every suggestion before it becomes a tag.",
    paused: "Suggestions are paused on this server; definitions are kept.",
    new_topic: "New topic",
    empty: "No topics yet. Create one with New topic, or use Describe as topic… on a tag in the Tags tab.",
    // Badges on a topic, each with a line that explains it.
    built_in: "Built-in",
    preparing: "Preparing",
    preparing_note: "Preparing: Cassini has not read this definition yet. The topic is suggested once it has.",
    too_long: "Too long",
    broad: "Very common",
    broad_note: "Very common: suggested or confirmed on most of the meetings you can read. The definition may be too general.",
    // {label} is the topic's name.
    edit_label: "Edit {label}",
    history: "History",
    history_label: "History of {label}",
    retire: "Retire",
    retire_label: "Retire {label}",
    // After a save.
    saved: "Saved.",
    saved_renaming: "Saved. Renaming it in your meetings…",
    saved_recolouring: "Saved. Changing its colour in your meetings…",
    // A rename or new colour saved in the library that did not reach the meetings.
    saved_files_unchanged: "Saved. Your meetings still show the old name or colour: updating them did not start. Change the tag again in the Tags tab to update them.",
    retired_while_editing: "“{label}” was retired while you were editing it. Restore it under Retired to edit it.",
    retired_done: "“{label}” is retired: no new suggestions. Its tags stay on meetings.",
    restored_done: "“{label}” is restored.",
    label_taken: "Another topic is already called “{label}”. Rename or retire that one first.",
    changed_meanwhile: "“{label}” was changed meanwhile. The list is up to date now: try again.",
    history_failed: "The history could not be loaded.",
    earlier_failed: "The earlier revisions could not be loaded.",
    redact_failed: "That revision could not be removed. Try again.",
    // {revision} is a revision number.
    back_to_revision: "“{label}” is back to revision {revision}.",
    back_to_revision_files_unchanged: "“{label}” is back to revision {revision}. Your meetings still show the old name or colour: updating them did not start. Change the tag again in the Tags tab to update them.",
    history_conflict: "Someone changed this topic meanwhile. The history is up to date now: choose the version again.",
    // {name} is the name of the version chosen.
    version_name_taken: "The name “{name}” now belongs to another tag or topic. Edit this topic instead of using that version.",
    version_failed: "That version could not be restored. Try again.",
    loading_history: "Loading the history…",
    // {revision} is a revision number, {when} its date and time.
    revision: "Revision {revision} · {when}",
    revision_added: "Revision {revision} · {when} · added by Cassini",
    revision_reworded: "Revision {revision} · {when} · reworded by Cassini",
    removed: "Removed from the history.",
    use_version: "Use this version",
    remove_from_history: "Remove from history",
    remove_label: "Remove revision {revision}",
    remove_question: "Remove this wording from the history for good? It cannot be brought back.",
    keep: "Keep it",
    show_earlier: "Show earlier revisions",
    // {count}: retired topics.
    retired: "Retired ({count:number|num})",
    restore: "Restore",
    restore_label: "Restore {label}",
  },

  // The topic parts of Manage tags.
  tag_manager: {
    // In a tag's menu.
    describe: "Describe as topic…",
    tabs_label: "Manage",
    tab_tags: "Tags",
    tab_topics: "Topics",
    tab_proposed: "Proposed topics",
    stale: "Topics could not be refreshed, so this list may be out of date.",
    load_failed: "Topics could not be loaded.",
    // {label} is the topic's name.
    retire_failed: "“{label}” could not be retired, so the tag was not deleted. Try again.",
    retired_not_deleted: "The tag was not deleted, but “{label}” is now retired. Restore it under Retired in the Topics tab to have it suggested again.",
    merge_note: "“{label}” is a topic: it is retired into the tag you merge it into, which takes its definition if it has none.",
    retire_too: "Also retire this topic, so it is no longer suggested",
  },

  // Needs review in the rail.
  rail: {
    needs_review: "Needs review",
    // Plural; see the translator guide. {count}: suggestions waiting. {room} is the room's name.
    count_room: "{count:number|num} {{suggestion|suggestions}} in {room}",
    // Plural; see the translator guide. {count}: suggestions waiting.
    count_all: "{count:number|num} {{suggestion|suggestions}} in all rooms",
  },
};

export default topics;
