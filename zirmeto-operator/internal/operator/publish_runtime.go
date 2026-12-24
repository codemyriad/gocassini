package operator

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type publishTask struct {
	JobID         string
	AttemptNumber int
	// OpusPath and OpusSHA256 are the artifact the seal stage sealed for this
	// attempt (D-583). They travel with the task rather than being resolved
	// when a worker dequeues it, so a rerun that seals a newer artifact cannot
	// change what an already-queued publish delivers. Both are persisted, so
	// the requeue dispatcher rebuilds a complete task after a restart.
	OpusPath   string
	OpusSHA256 string
}

func (rt *Runtime) startPublishWorker() {
	// NewRuntime completes archive recovery before starting any workers.
	rt.workerWG.Add(1)
	go rt.publishWorker()
}

func (rt *Runtime) reconcilePromotionLeftovers() {
	var stagingRoots []string
	if strings.TrimSpace(rt.cfg.WorkRoot) != "" {
		stagingRoots = append(stagingRoots, currentStagingRoot(rt.cfg.WorkRoot))
	}
	if strings.TrimSpace(rt.cfg.SiteRoot) != "" {
		stagingRoots = append(stagingRoots, siteStagingRoot(rt.cfg.SiteRoot))
	}
	for _, stagingRoot := range stagingRoots {
		actions, err := reconcilePromotionStaging(stagingRoot)
		for _, action := range actions {
			rt.logger.Printf("startup promotion reconcile: %s", action)
		}
		if err != nil {
			rt.logger.Printf("startup promotion reconcile failed root=%s: %v", stagingRoot, err)
		}
	}
}

func (rt *Runtime) publishWorker() {
	defer rt.workerWG.Done()
	for {
		select {
		case <-rt.ctx.Done():
			return
		case task := <-rt.publishQueue:
			rt.runPublishJob(task)
		}
	}
}

func (rt *Runtime) runPublishJob(task publishTask) {
	unlock := rt.store.lockArtifacts(task.JobID)
	defer unlock()
	defer rt.cleanupMediaAfterStage(task.JobID)
	if err := rt.waitForRecordingIdle(); err != nil {
		return
	}
	startedAt := nowUTCString()
	if err := rt.store.MarkPublishRunning(context.Background(), task.JobID, startedAt); err != nil {
		rt.logger.Printf("publish start update failed id=%s: %v", task.JobID, err)
		return
	}
	attemptSiteDir := attemptSitePath(rt.cfg.WorkRoot, task.JobID, task.AttemptNumber)
	rt.logger.Printf("publish started id=%s attempt=%d attempt_site=%s sink=%s", task.JobID, task.AttemptNumber, attemptSiteDir, rt.sink().Name())

	attemptArtifactSitePath, err := rt.publishJobFn(rt.ctx, task)
	finishedAt := nowUTCString()
	if err != nil {
		detail := rt.extractSiteFailureDetail(attemptArtifactSitePath, err)
		rt.logger.Printf("publish failed id=%s attempt=%d: %s", task.JobID, task.AttemptNumber, detail)
		if updateErr := rt.store.MarkPublishFailed(context.Background(), task.JobID, "", attemptArtifactSitePath, detail, finishedAt); updateErr != nil {
			rt.logger.Printf("publish fail update failed id=%s attempt=%d: %v", task.JobID, task.AttemptNumber, updateErr)
			return
		}
		rt.emitAttemptFailure(task.JobID, task.AttemptNumber, "publish", detail, false)
		return
	}
	// The destination is the sink's business, not the publish worker's. A sink
	// that cannot deliver returns an error and the publish fails — there is no
	// best-effort delivery (D-533).
	//
	// The room's display name, taken from the job's Talk binding rather than
	// read out of the artifact (D-640). The name is the one part of a meeting's
	// room that is allowed to change, so the catalog — rewritten on every
	// publish anyway — is where it lives.
	//
	// It is the name AS THIS JOB RECORDED IT, not a live lookup: the binding is
	// written once, at record start, so a republish restamps the same value. The
	// gain is that the name now sits somewhere it can be corrected in one place
	// instead of being frozen into an artifact that cannot be rewritten cheaply.
	// Refreshing it from Talk is a separate thing nothing does yet.
	_, roomName := rt.talkRoomForJob(task.JobID)
	publishJob, publishJobErr := rt.store.GetJob(rt.ctx, task.JobID)
	audience := shareAudienceAttendees
	if publishJobErr == nil {
		audience = normalizeSavedAudience(publishJob.AudienceMode)
	} else {
		rt.logger.Printf("publish audience read failed id=%s: %v", task.JobID, publishJobErr)
	}
	deliveryCtx := context.WithValue(rt.ctx, supportDeliveryKey{}, supportDeliveryContext{job: task.JobID, attempt: task.AttemptNumber})
	rt.supportJournal.record(supportEvent{Event: "delivery_started", Job: task.JobID, Attempt: task.AttemptNumber})
	location, err := rt.sink().Deliver(deliveryCtx, publishDelivery{
		AttemptSitePath: attemptArtifactSitePath,
		JobID:           task.JobID,
		AttemptNumber:   task.AttemptNumber,
		PublishedAtUTC:  finishedAt,
		AssetDigests:    sealedAssetDigests(task),
		RoomName:        roomName,
		Audience:        audience,
	})
	if err != nil {
		rt.logger.Printf("publish deliver failed id=%s attempt=%d sink=%s attempt_site=%s: %v", task.JobID, task.AttemptNumber, rt.sink().Name(), attemptArtifactSitePath, err)
		reason, httpStatus, ocsStatus := supportError(err)
		rt.supportJournal.record(supportEvent{Event: "delivery_failed", Job: task.JobID, Attempt: task.AttemptNumber, Reason: reason, HTTP: httpStatus, OCS: ocsStatus, Detail: supportOriginalError(err)})
		if updateErr := rt.store.MarkPublishFailed(context.Background(), task.JobID, "", attemptArtifactSitePath, err.Error(), finishedAt); updateErr != nil {
			rt.logger.Printf("publish deliver failure update failed id=%s attempt=%d: %v", task.JobID, task.AttemptNumber, updateErr)
			return
		}
		rt.emitAttemptFailure(task.JobID, task.AttemptNumber, "publish", err.Error(), false)
		return
	}
	rt.supportJournal.record(supportEvent{Event: "delivery_succeeded", Job: task.JobID, Attempt: task.AttemptNumber})
	var notification *talkNotification
	var notificationClient *talkNotificationClient
	// The attendee and moderator modes skip the room chat post: the whole room
	// would see the recording's title and link, which is exactly the audience
	// they are meant to exclude (#472 review). The stopped callback and the file shares still run.
	job, jobErr := rt.store.GetJob(rt.ctx, task.JobID)
	if jobErr != nil {
		// Fail closed: without a readable mode we cannot know the audience is
		// the room, so leave the room chat alone (#472 review).
		rt.logger.Printf("Talk notification skipped: audience read failed id=%s: %v", task.JobID, jobErr)
	} else if mode := normalizeSavedAudience(job.AudienceMode); mode != shareAudienceRoom {
		rt.logger.Printf("Talk notification skipped in %s mode id=%s", mode, task.JobID)
	} else if sink, ok := rt.sink().(interface {
		talkNotificationClient() *talkNotificationClient
	}); ok {
		notificationClient = sink.talkNotificationClient()
		if notificationClient != nil {
			var err error
			notification, err = rt.store.prepareTalkNotification(rt.ctx, task.JobID, notificationClient.cfg.AppID)
			if err != nil {
				rt.logger.Printf("Talk notification skipped id=%s: %v", task.JobID, err)
			}
		}
	}
	// A summary accepted before this first publish is told in the room right
	// after the recording post, never before it (#532): the notice waits.
	if notification != nil {
		rt.summaryNoticeMu.Lock()
	}
	if err := rt.store.MarkPublishSucceeded(context.Background(), task.JobID, location, attemptArtifactSitePath, finishedAt); err != nil {
		rt.logger.Printf("publish success update failed id=%s attempt=%d: %v", task.JobID, task.AttemptNumber, err)
		if notification != nil {
			rt.summaryNoticeMu.Unlock()
		}
		return
	}
	rt.emitRecordingPublished(task.JobID, task.AttemptNumber)
	// Best effort: one bounded request, with no retry or restart recovery.
	// Failure never changes the publication result or stops its cleanup.
	if notification != nil {
		notification.enrich(attemptArtifactSitePath, attemptMeetingPath(rt.cfg.WorkRoot, task.JobID, task.AttemptNumber), roomName)
		if _, err := notificationClient.send(rt.ctx, *notification); err != nil {
			rt.logger.Printf("Talk notification failed id=%s: %v", task.JobID, err)
		}
		rt.postSummaryNoticeLocked(task.JobID)
		rt.summaryNoticeMu.Unlock()
	}
	rt.logger.Printf("publish succeeded id=%s attempt=%d sink=%s attempt_site=%s location=%s", task.JobID, task.AttemptNumber, rt.sink().Name(), attemptArtifactSitePath, location)

	// Index the meeting AFTER the delivery is recorded and BEFORE the staging
	// site is removed below — the site holds the catalog entry the join key is
	// read from, and the attempt bundle beside it holds the transcript.
	//
	// Deliberately not fatal and deliberately not blocking the cleanup: the
	// publish has already succeeded, and a meeting that is delivered but not
	// indexed is a searchable-coverage problem, never a publishing one. A
	// failure has already been recorded against the meeting inside, so it drops
	// out of the covered count rather than being silently reported as searched.
	if err := rt.indexPublishedMeeting(context.Background(), task, attemptArtifactSitePath); err != nil {
		rt.logger.Printf("search index update failed id=%s attempt=%d: %v", task.JobID, task.AttemptNumber, err)
	}
	// Queue topic suggestions while the site still names the join key. Not
	// fatal either: the reconciler finds a meeting the hook missed.
	rt.queuePublishedTopics(task, attemptArtifactSitePath)

	// The attempt site is staging, not an archive. Once the sink has accepted
	// the meeting it is a duplicate of what now lives at the destination, and
	// keeping it means the ExApp retains a full copy of every recording it has
	// ever published — outside the access model, on the app's own volume
	// (D-550). Removed only after a successful delivery: a failed publish keeps
	// it, because extractSiteFailureDetail reads its manifest and a rerun may
	// want to look at it.
	//
	// This is deliberately NOT gated on the retention policy below, and it is
	// the one exception to `all` meaning "prune nothing": D-550 is an access
	// boundary, not housekeeping, so `--artifact-retention=all` must not be a
	// way to leave every published recording readable on the app's volume.
	if err := os.RemoveAll(attemptArtifactSitePath); err != nil {
		rt.logger.Printf("publish staging cleanup failed id=%s attempt=%d path=%s: %v", task.JobID, task.AttemptNumber, attemptArtifactSitePath, err)
	}

	// Record the current archive only after successful delivery and indexing.
	// Recoverable paired promotion precedes successful duplicate cleanup;
	// superseded versions belong to the scheduled age-policy worker.
	if err := rt.promotePublishedPair(task.JobID, task.AttemptNumber); err != nil {
		rt.logger.Printf("published archive promotion pending id=%s: %v", task.JobID, err)
		return
	}
	if topics := rt.startedTopics(); topics != nil {
		topics.wakeUp()
	}
	rt.pruneArtifactsForJob(task.JobID)
}

func (rt *Runtime) executePublishCLI(ctx context.Context, task publishTask) (string, error) {
	attemptSiteDir := attemptSitePath(rt.cfg.WorkRoot, task.JobID, task.AttemptNumber)
	// One meeting per publish, not the whole library (D-459), and specifically
	// the artifact this attempt sealed (D-583). Verified before anything is
	// created, so a job whose seal is missing or altered fails immediately
	// instead of spawning a subprocess that publishes something else.
	//
	// `zirmeto-nc publish` copies a `.opus` input through byte for byte after
	// re-checking its embedded integrity, so this is also where the second pack
	// went: the hot path now packs once, at seal time.
	if err := verifySealedPublishInput(task.JobID, task.OpusPath, task.OpusSHA256); err != nil {
		return attemptSiteDir, err
	}
	publishInput := task.OpusPath
	if err := os.MkdirAll(filepath.Dir(attemptSiteDir), 0o755); err != nil {
		return attemptSiteDir, fmt.Errorf("create site parent dir: %w", err)
	}
	if err := os.RemoveAll(attemptSiteDir); err != nil {
		return attemptSiteDir, fmt.Errorf("remove previous attempt site dir: %w", err)
	}
	logPath, logFile, err := openAttemptLogFile(rt.cfg.WorkRoot, task.JobID, task.AttemptNumber, "publish")
	if err != nil {
		return attemptSiteDir, err
	}
	defer logFile.Close()
	if err := rt.store.SetAttemptStageLogPath(context.Background(), task.JobID, task.AttemptNumber, "publish", logPath); err != nil {
		return attemptSiteDir, err
	}

	cmd := exec.CommandContext(ctx, rt.cfg.ZirmetoBin, "publish", publishInput, "--out", attemptSiteDir)
	cmd.Stdout = io.MultiWriter(writerOrDiscard(rt.stdout), logFile)
	cmd.Stderr = io.MultiWriter(writerOrDiscard(rt.stderr), logFile)
	cmd.Env, err = rt.mediaScratchEnv(os.Environ(), task.JobID, task.AttemptNumber)
	if err != nil {
		return attemptSiteDir, err
	}
	// Kill the whole process group on ctx cancel so exporter grandchildren
	// don't outlive the publish.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	if err := cmd.Run(); err != nil {
		return attemptSiteDir, fmt.Errorf("zirmeto-nc publish: %w", err)
	}
	if _, err := os.Stat(filepath.Join(attemptSiteDir, "zirmeto.json")); err != nil {
		return attemptSiteDir, fmt.Errorf("publish output missing zirmeto.json: %w", err)
	}
	return attemptSiteDir, nil
}

// sealedAssetDigests names the site-relative asset the sink must end up holding
// and the digest it must have — the last link in the chain that starts at the
// seal (D-583).
//
// The exporter writes a portable meeting to `meetings/<id>.opus`, where the id
// is the input file's stem, and the sealed artifact is named for the job, so
// the destination is derivable rather than parsed back out of the catalog. Any
// sink can honour this without knowing what sealing is.
func sealedAssetDigests(task publishTask) map[string]string {
	digest := strings.TrimSpace(task.OpusSHA256)
	if digest == "" || strings.TrimSpace(task.OpusPath) == "" {
		return nil
	}
	asset := filepath.ToSlash(filepath.Join("meetings", filepath.Base(task.OpusPath)))
	return map[string]string{asset: digest}
}

func (rt *Runtime) extractSiteFailureDetail(sitePath string, fallback error) string {
	if strings.TrimSpace(sitePath) != "" {
		if manifest, ok, err := LoadSiteBundleManifest(sitePath); err == nil && ok {
			stage := strings.TrimSpace(manifest.Stage)
			errText := strings.TrimSpace(manifest.Error)
			switch {
			case stage != "" && errText != "":
				return fmt.Sprintf("publish stage %s: %s", stage, errText)
			case errText != "":
				return errText
			case stage != "":
				return fmt.Sprintf("publish stage %s failed", stage)
			}
		}
	}
	if fallback == nil {
		return "publish failed"
	}
	return fallback.Error()
}

// queuePublishedTopics queues a delivered meeting for topic suggestions when
// they are on. The digest and attempt name the delivered build, so the worker
// reads its transcript even if promotion fails below.
func (rt *Runtime) queuePublishedTopics(task publishTask, attemptSiteDir string) {
	topics := rt.startedTopics()
	if topics == nil || !rt.topicSuggestionsOn(context.Background()) {
		return
	}
	name, err := deliveredMeetingID(attemptSiteDir, task.JobID)
	if err == nil {
		err = topics.store.enqueuePublished(context.Background(), name, task.JobID, task.OpusSHA256, task.AttemptNumber)
	}
	if err != nil {
		rt.logger.Printf("topic suggestions queue failed id=%s attempt=%d: %v", task.JobID, task.AttemptNumber, err)
	}
}
