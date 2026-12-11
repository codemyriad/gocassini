# Cassini viewer architecture

The viewer provides the meeting library and playback interface used by the Nextcloud app and by standalone published sites. A user can select a meeting, search its transcript, and seek to the time a word was spoken.

## Where to make a change

- Start in [App.svelte](../src/App.svelte) for the shared interface. The [standalone entry point](../src/main.ts) mounts it with a static catalog provider.
- Follow the [data provider](../src/viewer/dataProvider.ts) to see how the interface obtains meetings. The [artifact loader](../src/viewer/loadArtifact.ts) and [portable format reader](../src/viewer/portable.ts) handle the recording and transcript data.
- Look in [components](../src/components/) for the visible controls and [core](../src/core/) for transcript and playback logic.

See the [viewer README](../README.md) for local development and static publishing.
