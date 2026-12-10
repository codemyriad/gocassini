package operator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// directSharesPublishSink writes one private file and uses built-in Nextcloud
// shares for the room audience.
type directSharesPublishSink struct{ *nextcloudFilesPublishSink }

func (s *directSharesPublishSink) Name() string { return publishSinkNextcloudFiles }

func (s *directSharesPublishSink) Deliver(ctx context.Context, d publishDelivery) (string, error) {
	if s.rt == nil || s.rt.store == nil {
		return "", fmt.Errorf("direct share publication has no job store")
	}
	if !ncAccessSubstrate.usable() {
		// A startup probe can fail during a brief Nextcloud outage. Retry once
		// at publication, when the result matters, before refusing the job.
		s.cfg.preflightDirectShares(ctx, s.rt.logger)
	}
	if !ncAccessSubstrate.usable() {
		snap := ncAccessSubstrate.snapshot(publishSinkNextcloudFiles)
		return "", fmt.Errorf("Nextcloud recording shares are not ready (%s: %s)", snap.Step, snap.Detail)
	}

	incoming, ok, err := loadSiteCatalog(d.AttemptSitePath)
	if err != nil {
		return "", err
	}
	if !ok || len(incoming.Meetings) != 1 {
		return "", fmt.Errorf("attempt site must describe exactly one meeting")
	}
	entry := incoming.Meetings[0]
	assets, err := catalogEntryAssets(entry)
	if err != nil || len(assets) != 1 || !isSealedAssetFor(assets[0], d.JobID) {
		return "", fmt.Errorf("attempt site does not describe the sealed recording for %s", d.JobID)
	}
	local := filepath.Join(d.AttemptSitePath, assets[0])
	info, err := os.Stat(local)
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return "", fmt.Errorf("sealed recording %s is missing or empty: %v", local, err)
	}
	if want := d.AssetDigests[filepath.ToSlash(assets[0])]; want != "" {
		got, err := fileSHA256(local)
		if err != nil {
			return "", err
		}
		if got != want {
			return "", fmt.Errorf("sealed recording %s failed sha256 verification", local)
		}
	}
	root := ncRecordingsRoot
	remote := root + "/" + filepath.ToSlash(assets[0])
	for _, dir := range recordingsTreeDirs(root) {
		if err := s.cfg.davMkcol(ctx, s.client, ncRecordingsOwner, dir); err != nil {
			return "", fmt.Errorf("create private archive directory %s: %w", dir, err)
		}
	}
	format, ok := meetingFormatOf(remote)
	if !ok {
		return "", fmt.Errorf("%s is not a meeting file", remote)
	}
	meeting := meetingRef{ID: d.JobID, Format: format}
	release, err := annotationWriteLocks.acquire(ctx, meeting.ID)
	if err != nil {
		return "", err
	}
	defer release()
	if err := s.cfg.meetingNotRetiredByID(ctx, d.JobID); err != nil {
		return "", err
	}
	// A meeting published before goes back over its own file, wherever and
	// whatever it is now: the ledger row follows it by Nextcloud id. A first
	// publish gets a readable name (#475).
	if row, ok, err := s.rt.store.meetingLifecycleByID(ctx, d.JobID); err != nil {
		return "", err
	} else if ok && row.State == "active" && row.Format == format && row.Path != "" {
		remote = row.Path
	} else {
		ours := func(_, jobID string) bool { return jobID == d.JobID }
		if remote, err = s.cfg.firstDeliveryRemote(ctx, s.client, entry, meeting, ours); err != nil {
			return "", err
		}
	}

	before, err := s.cfg.davPropfindLeafState(ctx, s.client, ncRecordingsOwner, remote)
	if err != nil {
		return "", fmt.Errorf("inspect delivered recording: %w", err)
	}
	priorSuccess, err := s.rt.store.HasSuccessfulPublish(ctx, d.JobID)
	if err != nil {
		return "", err
	}
	item := upload{meetingID: meeting.ID, local: local, remote: remote, size: info.Size()}
	// Only a refine or a summarize re-seals the same meeting.webm, so only they
	// can be sure the audio identity is unchanged. A rerun replaying speaker
	// edits re-encodes the audio like any rerun, and keeps today's rerun rule.
	if kind, edits, err := s.rt.store.AttemptSpeakerEdits(ctx, d.JobID, d.AttemptNumber); err == nil && ((edits != nil && kind == triggerKindRefine) || kind == triggerKindSummarize) {
		item.keepMarks = true
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var carried *annotateResult
	if before.Exists && s.carriesMarks(item) {
		carried, err = s.putOverDeliveredCopy(ctx, item, before)
	} else {
		err = s.putAssetBytes(ctx, item, "")
	}
	if err != nil {
		return "", err
	}
	after, err := s.cfg.davPropfindLeafState(ctx, s.client, ncRecordingsOwner, remote)
	if err != nil || !after.Exists || after.FileID <= 0 {
		return "", fmt.Errorf("Nextcloud did not report a file ID for %s after upload: %v", remote, err)
	}
	if before.Exists && before.FileID > 0 && before.FileID != after.FileID {
		return "", fmt.Errorf("Nextcloud changed %s from file ID %d to %d; existing shares must be repaired before publication succeeds", remote, before.FileID, after.FileID)
	}
	if s.rt.meetingMetadata != nil {
		// The entry is derived metadata. No Nextcloud catalog is written.
		// Room-name overlay is retained while local catalog export exists.
		overlaid, err := overlayMeetingEntry(entry, d.RoomName, d.Audience)
		if err != nil {
			return "", err
		}
		if err := s.rt.meetingMetadata.Put(ctx, after.FileID, meeting, overlaid); err != nil {
			return "", fmt.Errorf("index recording metadata: %w", err)
		}
		// An entry whose file does not state recordedAtUtc gets the instant the
		// operator can derive, and its file is queued for it. Best-effort: a
		// failure costs the instant until the next startup pass, never the
		// meeting. Runs under the recording's write lock, so no file rewrite
		// for this meeting is in flight.
		if err := s.rt.stampPublishedRecordedAt(ctx, after.FileID, meeting.ID); err != nil {
			s.rt.logger.Printf("recorded-at: stamp published job=%s: %v (the startup pass will retry)", d.JobID, err)
		}
	}
	// Best-effort: a meeting whose content id is not recorded goes
	// unrecognised as a duplicate until the next start's backfill reads it.
	s.rt.recordPublishedContent(ctx, meeting, local)
	// Best-effort as well: the retention pass adopts a published meeting it
	// finds, but only this run knows for certain which file it is.
	s.rt.adoptPublishedMeeting(ctx, meeting, after.FileID, remote, entry)
	// Best-effort, like the room stamp at build time: a failed registration
	// costs the room default, never the meeting. The reconcile worker's next
	// pass retries it from the indexed entry.
	if err := s.rt.registerPublishedRoom(ctx, d.JobID, entry); err != nil {
		s.rt.logger.Printf("register room default job=%s: %v (reconciliation will retry)", d.JobID, err)
	}

	prior, err := s.rt.store.JobShareOutcome(ctx, d.JobID)
	if err != nil {
		return "", err
	}
	// A refused starter stopped the last reconciliation before anyone was
	// shared with, so finishing it cannot undo a deliberate audience edit —
	// even where an earlier publish (to another sink) makes this a republish.
	starterWasRefused := prior != nil && prior.Status == shareOutcomeStarterRefused
	if !priorSuccess || !before.Exists || starterWasRefused {
		audience, public, err := s.audienceForJob(ctx, d.JobID)
		if err != nil {
			return "", err
		}
		// Whatever the last reconciliation found, this one replaces it; one
		// that fails for another reason must not leave the old one standing.
		if err := s.rt.store.ClearJobShareOutcome(ctx, d.JobID); err != nil {
			return "", err
		}
		// The note on each share names the meeting for its recipient; the
		// facts are read now, after the entry was indexed above.
		note := s.rt.meetingFactsFor(ctx, d.JobID).shareNote(false)
		skipped, err := s.cfg.reconcileRecordingSharesFor(ctx, s.client, remote, audience, public, sharePublish, note, s.sharesWithStarter(d.JobID, audience))
		var starterRefused *starterShareRefusedError
		switch {
		case errors.As(err, &starterRefused):
			s.recordShareOutcome(ctx, d.JobID, shareOutcomeStarterRefused, skipped)
			return "", err
		case err != nil:
			return "", err
		default:
			// Recipients Nextcloud's limit on new shares held back, the
			// starter included, do not stop the publish: the run names them,
			// and a re-share reaches them once the limit allows.
			s.recordShareOutcome(ctx, d.JobID, shareOutcomeStatus(skipped), skipped)
		}
	}
	carriedMap := map[string]annotateResult{}
	if carried != nil {
		carriedMap[remote] = *carried
	}
	s.indexDeliveredMarks(ctx, []upload{item}, carriedMap)
	return root, nil
}

// recordShareOutcome is best-effort: the shares are made either way, and a
// failed write costs the run its explanation, never the meeting.
func (s *directSharesPublishSink) recordShareOutcome(ctx context.Context, jobID, status string, skipped []skippedShare) {
	if err := s.rt.store.RecordJobShareOutcome(ctx, jobID, status, skipped); err != nil {
		s.rt.logger.Printf("ERROR: record share outcome job=%s: %v", jobID, err)
	}
}

// isSealedAssetFor reports whether a sealed site's one asset is the meeting
// file of jobID, in either format.
func isSealedAssetFor(asset, jobID string) bool {
	ref, ok := meetingRefFromFileName(path.Base(asset))
	return ok && ref.ID == jobID && asset == "meetings/"+ref.fileName()
}

func overlayMeetingEntry(entry json.RawMessage, roomName, audience string) (json.RawMessage, error) {
	if strings.TrimSpace(roomName) == "" && strings.TrimSpace(audience) == "" {
		return entry, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry, &fields); err != nil {
		return nil, err
	}
	if strings.TrimSpace(roomName) != "" {
		name, err := json.Marshal(roomName)
		if err != nil {
			return nil, err
		}
		fields["roomName"] = name
	}
	if strings.TrimSpace(audience) != "" {
		mode, err := json.Marshal(strings.TrimSpace(audience))
		if err != nil {
			return nil, err
		}
		fields["audience"] = mode
	}
	return json.Marshal(fields)
}

// sharesWithStarter is whether a recording's starter, audience[0], is shared
// with whatever the audience: the option frozen when it started (an older
// recording always), and always when the audience names nobody else.
func (s *directSharesPublishSink) sharesWithStarter(jobID string, audience []sharePrincipal) bool {
	if len(audience) <= 1 {
		return true
	}
	binding, ok := s.rt.talkBindingForJob(jobID)
	return !ok || binding.ShareWithStarter == nil || *binding.ShareWithStarter
}

func (s *directSharesPublishSink) audienceForJob(ctx context.Context, jobID string) ([]sharePrincipal, bool, error) {
	binding, ok := s.rt.talkBindingForJob(jobID)
	if !ok {
		return nil, false, fmt.Errorf("recording %s has no saved Talk owner or room audience", jobID)
	}
	job, err := s.rt.store.GetJob(ctx, jobID)
	if err != nil {
		return nil, false, err
	}
	rawMode := strings.TrimSpace(job.AudienceMode)
	mode := normalizeSavedAudience(rawMode)
	unknownMode := rawMode != "" && rawMode != shareAudienceRoom && rawMode != shareAudienceAttendees && rawMode != shareAudienceModerators
	audience, captured, err := s.rt.store.JobRoomAudience(ctx, jobID)
	if err != nil {
		return nil, false, err
	}
	if unknownMode {
		// A mode this build does not know must never widen a recording. Ignore
		// any captured room roster and share the starter only (#480).
		if err := s.rt.store.SetJobAudienceNotice(ctx, jobID, jobAudienceNoticeUnknown); err != nil {
			s.rt.logger.Printf("audience notice write failed job=%s: %v", jobID, err)
		}
		audience = nil
		captured = true
	}
	if !captured {
		if mode == shareAudienceModerators {
			// The same rule as attendee mode: no lookup at publish time. The
			// starter gets the recording, and a re-share reads the room's
			// moderators when an administrator asks for it (#480).
			if err := s.rt.store.SetJobAudienceNotice(ctx, jobID, jobAudienceNoticeNoModerators); err != nil {
				s.rt.logger.Printf("audience notice write failed job=%s: %v", jobID, err)
			}
		} else if mode == shareAudienceAttendees {
			// No publish-time Talk lookup in attendee mode: the room's current
			// call could be the next meeting in a standing channel, and its
			// people must not receive this recording (#472 review). Share with
			// the starter only and leave a warning on the run.
			if err := s.rt.store.SetJobAudienceNotice(ctx, jobID, jobAudienceNoticeNoCapture); err != nil {
				s.rt.logger.Printf("audience notice write failed job=%s: %v", jobID, err)
			}
		} else {
			if s.rt.fetchTalkParticipants == nil {
				return nil, false, fmt.Errorf("no captured Talk audience for %s and no participant lookup is available", jobID)
			}
			audience, _, err = s.rt.resolveRecordingAudience(ctx, jobID, binding.Owner, binding.RoomToken)
			if err != nil {
				return nil, false, fmt.Errorf("resolve recording audience: %w", err)
			}
		}
	} else if !unknownMode && mode == shareAudienceAttendees && len(audience) == 0 {
		if err := s.rt.store.SetJobAudienceNotice(ctx, jobID, jobAudienceNoticeNoLocal); err != nil {
			s.rt.logger.Printf("audience notice write failed job=%s: %v", jobID, err)
		}
	} else if !unknownMode {
		if err := s.rt.store.SetJobAudienceNotice(ctx, jobID, ""); err != nil {
			s.rt.logger.Printf("audience notice clear failed job=%s: %v", jobID, err)
		}
	}
	// The starter is a known local account even if Talk's roster omits them.
	audience = append([]sharePrincipal{{Type: "user", ID: binding.Owner}}, audience...)
	// A public room's recipients may pass the recording on. Not in moderator
	// mode: the point of it is that the room does not receive the recording.
	return audience, binding.Public && mode != shareAudienceModerators, nil
}

// adoptPublishedMeeting writes the lifecycle row of a just-published
// recording: its id, its file's Nextcloud id and path, and its age from the
// meeting's own dates. From then on its file is found by id, whatever it is
// called. An entry without dates is aged from now, which can only keep a
// meeting longer, never retire it early. A meeting that already has a row
// keeps it.
func (rt *Runtime) adoptPublishedMeeting(ctx context.Context, meeting meetingRef, fileID int64, remote string, entry json.RawMessage) {
	if _, ok, err := rt.store.meetingLifecycleByID(ctx, meeting.ID); err != nil || ok {
		if err != nil {
			rt.logger.Printf("lifecycle: meeting=%s: %v (the retention pass will adopt it)", meeting.ID, err)
		}
		return
	}
	var times meetingTimes
	_ = json.Unmarshal(entry, &times)
	if times.CreatedAtUTC == "" {
		times.CreatedAtUTC = nowUTCString()
	}
	m := meetingLifecycle{Name: meeting.ID, Format: meeting.Format, FileID: fileID, Path: remote, State: "active"}
	times.applyTo(&m)
	err := setMeetingRetentionAge(&m)
	if err == nil {
		err = rt.store.adoptMeetingLifecycle(ctx, m)
	}
	if err != nil {
		rt.logger.Printf("lifecycle: meeting=%s: %v (the retention pass will adopt it)", meeting.ID, err)
	}
}
