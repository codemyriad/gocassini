---
title: Who can see a recording
description: Each recording is shared with the people, groups and Teams in its Talk room, through ordinary Nextcloud file shares.
source: docs/exapp-nextcloud-recordings-permissions.md
copied: "2026-10-13"
---

Access follows the Talk room. Each recording is shared with the room's
Nextcloud people, groups and Teams, using ordinary Nextcloud file shares, and
Nextcloud Files decides who can read it. There is nothing to choose and no
extra Nextcloud app to install.

## Who gets a share

- **Everyone in the room**, captured when the recording starts and again when
  it stops. That includes people who were invited but never joined, not only
  those present on the call.
- **Groups and Teams are shared as themselves**, not expanded into a list of
  people, so changing a group or Team's membership changes who can open the
  recordings shared with it.
- **The person who started the recording** gets a share, even if Talk's room
  list leaves them out, while **Always include the person who started the
  recording** is on (the default). Turned off, they receive it only if the
  audience includes them, or if nobody else can receive it.
- **Guests, email invitees and federated participants** get nothing. They have no
  local account to share with. Share the file from Files by hand if somebody
  needs it.

The room is captured while the meeting runs, so people who join or leave the
room later do not change who can open an earlier recording.

## Public rooms

A recording of a public Talk room is shared with the same people, with
permission to reshare where this Nextcloud allows it. Recipients can then pass
it on, or make a public link if the instance permits link sharing. Zirmeto never
creates a public link itself.

## Imported meetings

A meeting brought in through the viewer's **Import** tab follows the same
model. Whoever imports it chooses the audience right there: nobody (just
themselves), or selected people, groups and Teams — the importer always gets a
share, like the person who starts a recording does. Created shares allow
resharing where this Nextcloud permits it, the same permission a public room's
recording has, so recipients can pass the meeting along. There is no "everyone"
option, and no public link is ever created.

Imported meetings all sit in one **Imported meetings** room in Browse — the
ones you imported and the ones shared with you alike. The room the meeting was
recorded in on its source installation is not shown.

A recording is in Zirmeto only once. Importing a file that is already in
Zirmeto adds nothing:

- If you can already open that meeting, the **Import** tab says so and offers
  to open it.
- If it is in a meeting you can't open, the tab says only that: not its title,
  and not who has it. You can press **Ask for access**: Zirmeto sends a
  Nextcloud notification to the person who has the meeting (who recorded it,
  or imported it), and they decide whether to share it with you. You are not
  told who that is. You can ask for the same meeting once a week.

Either way, nothing is uploaded or shared. Holding a copy of the file doesn't
give you the meeting's transcript, summary or marks; whoever shares the
meeting decides who sees those.

An audio recording made anywhere can be added in the same **Import** tab:
give it a title and when it started, choose who sees it, and Zirmeto
transcribes and summarises it into a meeting, with one speaker for the whole
recording. It waits while a call is being recorded, and a long one can take a
while. These meetings sit in an **Uploaded meetings** room, marked Uploaded.

Whoever imports a meeting gets a Nextcloud notification when it has been
added, linking to it, or when it failed, saying what to do. Nobody else is
notified, and nothing is sent while the importer still has Zirmeto open and
can see it happen. This needs Nextcloud's **Notifications** app; without it,
imports work the same and nobody is notified.
The notification is in English for now.

## Where recordings live

Every recording belongs to the `zirmeto` service account, in its private
`ZirmetoRecordings/meetings` folder, as one `.opus` file per meeting. Nothing
else is mounted there, and Zirmeto checks the folder is private before it
publishes. The `zirmeto` account can read every recording because it owns them;
no other account can, unless the recording is shared with it.

Each file is named after the day of the meeting, its title and the end of its
id, such as `2026-11-29 Weekly standup (YDHBCM).opus`, so people can tell
recordings apart in Files and in share notifications. The name is only a
label: Zirmeto knows each file by its Nextcloud file id, so renaming it in
Files doesn't lose the meeting, its marks or its shares. When you rename a
meeting in Zirmeto, its file is renamed to match. Recordings from before
readable names are renamed once, in the background, when Zirmeto starts.

People keep the name a recording had when it was shared with them: Nextcloud
doesn't rename their copy when the file is renamed. Anyone it is shared with
later gets the new name.

## Changing who can see a recording

The shares are ordinary Nextcloud file shares, so change them the usual way:
sign in as `zirmeto`, open the recording's `.opus` in Files, and use the sharing
panel. Removing a share removes access in Zirmeto straight away, because Zirmeto
checks the caller's current shares on every request.

## A recording waiting for your acceptance

Nextcloud can hold a file shared with you until you accept it. That is a
setting on your own account (**Personal settings › Sharing**), and an
administrator can make it the rule for everyone. Until you accept, the
recording is not in your list.

Browse tells you. It says how many recordings are waiting for you, lists them
with their date and length, and offers **Accept** for one or **Accept all**.
Nextcloud's own notification shows the same share, with Accept and Decline.
Zirmeto never accepts for you: it accepts only when you ask, and only shares
that are waiting for you and are its own recordings. Each share carries a
note naming the meeting, its date and its length, so you can tell it apart in
Files.

## A recording you may not read looks like one that does not exist

This is deliberate, and it is the same everywhere:

- **In the app**, the meeting list is built from your own current Nextcloud
  shares. A recording you may not read is simply not in your list, and asking
  for it directly answers 404.
- **From the CLI**, `zirmeto-nc meetings` answers *no recording you can read* rather
  than "forbidden" or "no such meeting". See
  [Agent access via the CLI](/docs/guides/agent-access).

Zirmeto keeps titles and dates in a local index for the meeting cards, but that
index never makes a recording visible. Every list, playback, transcript, search
and annotation goes through Nextcloud as the person asking.

## When a share cannot be made

- If Zirmeto cannot share a recording with the person who started it, the
  recording is not published, and the run says so.
- Anyone else Nextcloud refuses — a person, a group or a Team — is left out,
  and everybody else keeps access. The run says "Published, but not shared with
  everyone" and lists who was left out and why; the run list flags it. Once the
  cause is fixed, an administrator can re-share the meeting with its room.
- The person left out is told as well, in Browse, one notice per meeting
  naming its room and when it was recorded: a recording that could not be
  shared with them, or one they started that was not published. Each carries
  a link to hand to an administrator; past two of a kind, they are grouped
  under one line. Each can be dismissed, and a dismissed notice does not come
  back. Once the recording reaches them (a rerun or a re-share after the
  setting is fixed), its notice goes by itself as the meeting appears in the
  list.
- A refusal almost always comes from one of Nextcloud's sharing settings, which
  apply to Zirmeto's account like to anyone else. **Doctor › Recording sharing**
  checks them before anyone records and names the setting to change.

The state of the setup is under **Operator › Settings › Publish pipeline › Who
can see recordings**, and on `/operator/status` as `recordings_access`.

## Recordings from before direct shares

Older installs kept recordings in a Team folder or in `ZirmetoNoACL`. Zirmeto
does not move those automatically. The
[cutover steps](https://github.com/codemyriad/zirmeto-nc/blob/main/docs/direct-shares-cutover.md)
show how to move them into `ZirmetoRecordings/meetings` and share them.

## Related

- [Install on Nextcloud](/docs/getting-started/install): the recordings account
  and the sharing check.
- [Privacy and data processing](/docs/guides/privacy): what is stored, where,
  and what leaves your infrastructure.
- [Troubleshooting](/docs/guides/troubleshooting): the setup states and what
  clears them.
