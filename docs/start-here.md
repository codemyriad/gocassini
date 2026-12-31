# Start here

If you are new to Zirmeto, the easiest way to think about it is:

> Zirmeto takes a meeting URL, records the meeting, turns it into a structured meeting artifact, and makes that result viewable in the browser.

You do **not** need to understand WebRTC, RTP, codecs, or transcript formats before you start. Those details matter later, but they are not the first thing you need.

## Install on your Nextcloud

Start with [Before installing Zirmeto](before-installing.md), then follow the
[production installation guide](exapp-install.md). After installation, open
Zirmeto → Operator → Publish pipeline to check the prerequisites and verify a
short recording.
If this is your first external app, use the [first ExApp walkthrough](first-exapp.md)
to prepare and test the deployment service first.
The local harness walkthrough below is for development.

## The short version

Zirmeto has three core stages:

1. **Record** — join a Nextcloud Talk room and capture source media
2. **Build** — turn that source media into a structured meeting artifact
3. **Publish** — turn one or more built meetings into a static viewer site

Inside the unified Zirmeto app, there are two main surfaces:

- the **control panel** for starting and watching jobs
- the **viewer** for reading the published results

## What you should do first

Start with the installed ExApp happy path:

- bring up the local Talk harness with Zirmeto installed through AppAPI
- open a Talk room and press Record
- watch the job in Zirmeto’s Operator section
- open the published meeting in Zirmeto

Follow [Quick start](./quick-start.md) for the commands. The standalone Compose
bundle is an alternative for component development; it contains the operator
and viewer, with the app’s Vite server run separately when needed.

## The main system picture

At a high level, Zirmeto is a file-driven pipeline:

```text
Nextcloud Talk room
  -> .run bundle
  -> .meeting bundle
  -> .site bundle
  -> viewer
```

There is also a portable single-file output mode:

```text
Nextcloud Talk room
  -> capture/build pipeline
  -> one .opus file
```

That `.opus` file is not a separate recording system. It is a packaging form built on top of the same underlying flow.

## The two main ways developers meet Zirmeto

### 1. Operator-managed stack

This is the easiest way to see the full product shape.

It includes:

- operator
- viewer and shared published-site storage for the standalone Compose bundle
- the unified app, including its Operator section, for the installed ExApp

Use this when you want to understand the deployed runtime and the browser experience.

### 2. Standalone CLI flow

This is the easiest way to understand the raw artifact pipeline.

Typical flow:

```bash
./bin/zirmeto-nc record --call "$CALL_URL" --out ./runs/demo.run
./bin/zirmeto-nc build ./runs/demo.run --out ./meetings/demo.meeting
./bin/zirmeto-nc publish ./meetings --out ./site --rebuild-viewer
./bin/zirmeto-nc serve ./site
```

Use this when you want to debug stage boundaries directly.

## Where to go next

- Want to get something running now: [Quick start](./quick-start.md)
- Want the high-level architecture first: [Mental model](./mental-model.md)
- Want to understand the local runtime layout: [Running the local developer stack](./local-developer-stack.md)
- Want the record/build/publish details: [Core pipeline](./core-pipeline.md)
- Want the operator’s extra seal stage: [Operator stack](./operator-stack.md)
