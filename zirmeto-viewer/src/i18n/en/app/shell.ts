// The Nextcloud shell around everything: navigation, first-run, access notices, and errors from the app's own clients.
//
// Keys are grouped by component or module, in snake_case. See docs/translations.md.
const shell = {
  // The shell's own chrome: the tabs, and the notices above them.
  app: {
    // Label of the navigation holding the two tabs below.
    nav_label: "Cassini surfaces",
    // Tab: the meeting list and meetings.
    tab_browse: "Browse",
    retention_load_failed: "Could not load retention settings.",
    // Shown above the retention reminder. {detail} is the server's error, in English.
    retention_dismiss_failed: "Could not dismiss the reminder: {detail}",
  },
  // A settings section that could not be read from Cassini.
  load_error: {
    title: "Cassini couldn't read these settings",
    summary_default: "Try again in a moment. If it still won't load, share the technical details below with Cassini support.",
    summary_unauthorized: "Sign in to Nextcloud again, then try again.",
    summary_forbidden: "Nextcloud denied access. Make sure you're signed in with an administrator account, then try again.",
    summary_not_found: "Cassini's storage settings couldn't be found. If you just updated Cassini, check that the update has finished, then try again.",
    summary_server_error: "Cassini couldn't respond right now. Wait a moment and try again.",
    summary_unreachable: "Cassini couldn't be reached. Check your connection and try again.",
  },
  // Renaming a meeting room.
  room_names: {
    unreachable: "Could not reach Cassini. Your draft is still here.",
    room_gone: "This room is no longer available to you.",
    update_failed: "Could not update the room name.",
    invalid_response: "Cassini returned an invalid room name. Refresh before trying again.",
  },
  // A meeting opened from a link that the reader cannot open yet.
  meeting_access: {
    // When Nextcloud refused to accept the share and gave no reason.
    share_refused: "Nextcloud did not accept this share.",
  },
  // Importing meeting files: uploading into the reader's Files, and the imports requests.
  imports_client: {
    no_session: "Import needs a Nextcloud session, and this page has none.",
    // {status} is an HTTP status code, e.g. 500.
    staging_failed: "Could not prepare the staging folder (HTTP {status}).",
    register_failed: "Could not register the upload.",
    upload_failed: "The upload failed — check the connection and try again.",
    upload_interrupted: "The upload was interrupted.",
    not_enough_space: "Not enough space in your Nextcloud Files for this upload.",
    // {status} is an HTTP status code.
    upload_refused: "The upload was refused (HTTP {status}).",
    upload_unregistered: "This upload is no longer registered with Cassini; add the file again.",
    upload_unanswered: "Cassini stopped answering during the upload, so it was interrupted; add the file again.",
    imports_not_served: "This deployment does not serve meeting imports.",
    item_not_found: "This import is no longer in the list.",
    identity_unverified: "Cassini could not verify who you are; reload and try again.",
    // {status} is an HTTP status code.
    request_failed: "The import request failed (HTTP {status}).",
    request_timed_out: "Cassini took too long to answer. Try again in a moment.",
    // Searching for people to share an import with. {status} is an HTTP status code.
    people_search_failed: "People search failed (HTTP {status}).",
    // Refusals from the server, by their error_code (#510).
    refused_busy: "Cassini is busy right now. Try again in a moment.",
    refused_timed_out: "Cassini took too long to answer. Check Recent imports below before trying again — your upload may already be there.",
    // {limit}: the largest file this server imports, such as "4 GiB" or "500 MiB".
    refused_too_large: "This file is larger than {limit} and can't be imported.",
    refused_add_again: "This upload can't be used any more. Add the file again.",
    refused_uploading: "This file is still uploading or importing. Try again when it has finished.",
    refused_cancel_too_late: "The meeting has already been added and shared, so it can no longer be canceled.",
  },
  // Preparing a bundle of meetings as context for an AI assistant.
  data_provider: {
    bundle_needs_meetings: "Pick at least one meeting first.",
    bundle_bad_request: "Cassini could not read that request for a bundle.",
    bundle_not_found: "One of these meetings is not available to you, or this deployment cannot assemble bundles.",
    bundle_nextcloud_unreadable: "Cassini could not read these meetings from Nextcloud.",
    // {status} is an HTTP status code.
    bundle_failed: "Could not prepare the bundle (HTTP {status}).",
  },
  // SetupNotice.svelte and buildSetupNotice (operator/setupHealth.ts): the
  // strip above Browse's meeting list when recordings cannot be saved.
  setup_notice: {
    // A button for administrators. {place} is the path to the checks, "Operator › Doctor".
    open_doctor: "Open {place}",
    title_failing: "New recordings can't be saved",
    title_unchecked: "Cassini hasn't checked that it can save recordings",
    // After the title, for someone who is not an administrator.
    reader_failing: "Calls still work and existing recordings are still here. Ask an administrator to fix this.",
    reader_unchecked: "Existing recordings are still here. New ones may not save until an administrator checks this.",
    // A button that copies this page's address, for the reader to send on.
    copy_link: "Copy link for an administrator",
    // The same strip when Doctor's recording checks fail (Talk's recording
    // backend, its secret, or storage) rather than storage alone. An
    // administrator sees the title and a button to Doctor.
    title_recording: "Recording setup isn't finished",
    // After title_recording, for someone who is not an administrator.
    reader_recording: "New calls may not be recorded until an administrator finishes it.",
    cause_unknown: "Cassini could not confirm its recordings setup.",
    // Why recordings cannot be saved, by the check that failed. Shown to
    // administrators after the title.
    cause: {
      nextcloud_probe: "Nextcloud did not answer the recordings account check.",
      private_archive: "Cassini could not confirm its recordings folder is private and writable.",
      sharing_api: "Nextcloud file sharing is unavailable to the Cassini recordings account.",
      owner_account: "The Cassini recordings account does not exist.",
    },
  },
  // SharingNotice.svelte and operator/sharingNotice.ts: what Browse says about
  // the reader's own recording shares, waiting for them to accept or refused
  // by a Nextcloud sharing setting. Also used by a meeting opened from a link
  // that the reader cannot open yet.
  sharing_notice: {
    // Plural; see the translator guide. {count}: recordings.
    pending_title: "{count:number|num} {{recording is|recordings are}} waiting for you",
    pending_label: "Recordings waiting for you",
    pending_line: "Nextcloud holds files shared with you until you accept them.",
    // A link that opens or closes the list under it.
    show_them: "Show them",
    hide_them: "Hide them",
    accept: "Accept",
    // Plural; see the translator guide. {count}: recordings, 2 or more.
    accept_all: "Accept all {count:number|num} {{recording|recordings}}",
    // {title}: the recording's title, or its date.
    accept_row_label: "Accept {title}",
    why_accept:
      "Why? Your account accepts shared files by hand (Personal settings › Sharing), or this server asks everyone to. Cassini never accepts for you.",
    accept_refused: "Nextcloud did not accept this share.",
    // {status}: an HTTP status code.
    accept_failed: "Could not accept the share (HTTP {status}).",
    dismiss_failed: "Could not dismiss the notice (HTTP {status}).",
    // Plural; see the translator guide. {count}: recordings.
    refused_title: "{count:number|num} {{recording|recordings}} could not be shared with you.",
    refused_line: "A Nextcloud sharing setting stops it.",
    refused_group_label: "Recordings that could not be shared with you",
    // Plural; see the translator guide. {count}: recordings.
    starter_refused_title: "{count:number|num} {{recording|recordings}} you started could not be published.",
    // Plural; see the translator guide. {count}: the same recordings; it is not shown.
    starter_refused_line: "Nextcloud refused to share {{count:it|them}} with you.",
    unpublished_group_label: "Recordings you started that could not be published",
    // One refused recording, in bold. {name}: the Talk room (or the meeting's
    // title). {date}: e.g. "Fri 30 Oct, 10:00".
    refused_notice: {
      room_date: "The recording in “{name}” on {date} could not be shared with you.",
      room: "The recording in “{name}” could not be shared with you.",
      date: "The recording on {date} could not be shared with you.",
      unknown: "A recording could not be shared with you.",
    },
    // One recording the reader started that was not published.
    unpublished_notice: {
      room_date: "Your recording in “{name}” on {date} could not be published.",
      room: "Your recording in “{name}” could not be published.",
      date: "Your recording on {date} could not be published.",
      unknown: "A recording you started could not be published.",
    },
    // A meeting opened from a link, when only its id is known.
    refused_this: "This recording could not be shared with you.",
    unpublished_this: "This recording you started could not be published.",
    waiting_title: "This recording is waiting for you",
    // Stands in for a recording with no title and no date.
    a_recording: "A recording",
    dismiss_all: "Dismiss all",
    // {label}: the room or title, and the date.
    dismiss_row_label: "Dismiss {label}",
    // {title}: the notice's sentence.
    dismiss_notice_label: "Dismiss: {title}",
    // {link} becomes a link whose text is send_link; it opens the app.
    admin_fix: "An administrator can fix that: {link}.",
    send_link: "send them this link",
    send_link_title: "Opening it as an administrator shows exactly what is stopping it",
    // When there is no address to hand on.
    admin_fix_plain: "An administrator can fix that.",
  },
};

export default shell;
