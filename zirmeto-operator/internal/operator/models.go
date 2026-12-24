package operator

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type modelInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	Revision       string `json:"revision"`
	DownloadBytes  int64  `json:"download_bytes"`
	InstalledBytes int64  `json:"installed_bytes"`
	Installed      bool   `json:"installed"`
	Ready          bool   `json:"ready"`
	Device         string `json:"device"`
	// Kind is speech, diarization or embedding (the CLI never lists the
	// VAD). Settings shows a diarizer and an embedding model as optional
	// downloads, never as a transcription model.
	Kind string `json:"kind"`
	// RuntimeSupported is set for diarizers and embedding models: whether the
	// runtime can run one.
	RuntimeSupported *bool `json:"runtime_supported,omitempty"`
	// Replaces lists retired model ids this model supersedes (Parakeet Ultra
	// int8 v1 and Parakeet v3). Settings pinned to one of them move to the
	// model their tier now uses; see migrateRetiredSpeechModel.
	Replaces []string `json:"replaces,omitempty"`
	// ReplacedBy marks a retired model whose files are still installed: the
	// model that replaced it, which a build may let it stand in for until that
	// one is ready (see admitStandIn). Such a row is never selectable.
	ReplacedBy string `json:"replaced_by,omitempty"`
	// StandIn is set only in Settings' listing, on a model that is not
	// installed or whose runtime check failed: the installed retired model
	// builds transcribe with meanwhile, unless its own runtime check fails.
	StandIn string `json:"stand_in,omitempty"`
}
type modelProgress struct {
	Version   int    `json:"version"`
	Phase     string `json:"phase"`
	File      string `json:"file,omitempty"`
	Completed int64  `json:"completed_bytes"`
	Total     int64  `json:"total_bytes"`
	Reused    int64  `json:"reused_bytes"`
}
type modelJob struct {
	ID        string        `json:"id"`
	Model     string        `json:"model"`
	Revision  string        `json:"revision"`
	Device    string        `json:"device"`
	State     string        `json:"state"`
	Progress  modelProgress `json:"progress"`
	Error     string        `json:"error,omitempty"`
	CreatedAt string        `json:"created_at"`
	UpdatedAt string        `json:"updated_at"`
}

func (rt *Runtime) modelEnv() []string {
	env := setEnvKey(os.Environ(), envCacheRoot, rt.cfg.ModelCacheRoot)
	value := "0"
	if rt.cfg.DisallowModelDownload {
		value = "1"
	}
	return setEnvKey(env, envDisallowModelDownload, value)
}

// modelInventoryTTL bounds how stale a cached inventory may be. Model jobs and
// build-time checks invalidate it at once; the TTL only catches out-of-band
// changes such as `zirmeto-nc models import` run by an administrator. A failure is
// kept for a shorter time, so a broken binary cannot turn the one-second
// auto-policy monitor into one process per second.
const (
	modelInventoryTTL      = 30 * time.Second
	modelInventoryErrorTTL = 5 * time.Second
)

type modelInventoryEntry struct {
	models []modelInfo
	err    error
	at     time.Time
}

// cachedModelInventory serves pollers — /status, readiness, the Settings page
// and the auto-policy monitor — without starting a recorder process each time.
// Build admission reads modelInventory directly, because a build must not act
// on a stale answer.
func (rt *Runtime) cachedModelInventory(ctx context.Context, device string) ([]modelInfo, error) {
	rt.modelInventoryMu.Lock()
	entry, ok := rt.modelInventoryCache[device]
	rt.modelInventoryMu.Unlock()
	ttl := modelInventoryTTL
	if entry.err != nil {
		ttl = modelInventoryErrorTTL
	}
	if ok && time.Since(entry.at) < ttl {
		return entry.models, entry.err
	}
	models, err := rt.modelInventory(ctx, device)
	rt.modelInventoryMu.Lock()
	if rt.modelInventoryCache == nil {
		rt.modelInventoryCache = map[string]modelInventoryEntry{}
	}
	rt.modelInventoryCache[device] = modelInventoryEntry{models: models, err: err, at: time.Now()}
	rt.modelInventoryMu.Unlock()
	return models, err
}

func (rt *Runtime) invalidateModelInventory() {
	rt.modelInventoryMu.Lock()
	rt.modelInventoryCache = nil
	rt.modelInventoryMu.Unlock()
}

func (rt *Runtime) modelInventory(ctx context.Context, device string) ([]modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, rt.cfg.ZirmetoBin, "models", "list", "--json", "--cache-root", rt.cfg.ModelCacheRoot, "--device", device)
	cmd.Env = rt.modelEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			// Say it timed out: callers treat a timeout as transient and a
			// failing command as a broken install.
			return nil, fmt.Errorf("model inventory: %w", ctx.Err())
		}
		return nil, fmt.Errorf("model inventory: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var models []modelInfo
	if err := json.Unmarshal(out, &models); err != nil {
		return nil, fmt.Errorf("decode model inventory: %w", err)
	}
	return models, nil
}

// recheckEmbeddingModel queues the installed topics model for its runtime
// check again. The model stays ready while the check waits: runModelJob puts
// the job back to ready, and does not check, while memory or the build gate
// is taken.
func (rt *Runtime) recheckEmbeddingModel() {
	models, err := rt.modelInventory(rt.ctx, deviceCPU)
	if err != nil {
		rt.logger.Printf("topics model recheck: list models: %v", err)
		return
	}
	for _, m := range models {
		if m.Kind == modelKindEmbedding && m.Installed {
			j, e := rt.enqueueModel(rt.ctx, m, deviceCPU)
			if e != nil {
				rt.logger.Printf("topics model recheck: queue %s: %v", m.ID, e)
				continue
			}
			if j.State != "ready" {
				continue
			}
			rt.modelMu.Lock()
			res, e := rt.store.db.ExecContext(rt.ctx, `UPDATE model_install_jobs SET state='queued' WHERE id=? AND state='ready'`, j.ID)
			if e != nil {
				rt.logger.Printf("topics model recheck: requeue job %s: %v", j.ID, e)
			} else if n, e := res.RowsAffected(); e != nil {
				rt.logger.Printf("topics model recheck: requeue job %s: %v", j.ID, e)
			} else if n == 1 {
				rt.recheckJobID = j.ID
			}
			rt.modelMu.Unlock()
		}
	}
}

// errModelRecheckDeferred is a recheck that found memory or the build gate
// taken: it is tried again later, and the model stays ready meanwhile.
var errModelRecheckDeferred = errors.New("model recheck deferred")

// modelRecheckRetry is how long a deferred recheck waits.
const modelRecheckRetry = 5 * time.Minute

// findModel returns a model that can be selected, installed or checked for
// a setting. A retired model is never one of them: only admitStandIn looks at
// those rows.
func findModel(models []modelInfo, id, revision string) (modelInfo, error) {
	for _, m := range models {
		if m.ReplacedBy != "" {
			continue
		}
		if m.ID == id && (revision == "" || m.Revision == revision) {
			return m, nil
		}
	}
	return modelInfo{}, fmt.Errorf("unsupported model/revision %s/%s", id, revision)
}
func (rt *Runtime) modelJobs(ctx context.Context) ([]modelJob, error) {
	rows, err := rt.store.db.QueryContext(ctx, `SELECT id,model,revision,device,state,progress,error,created_at,updated_at FROM model_install_jobs ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []modelJob{}
	for rows.Next() {
		var j modelJob
		var progress string
		if err := rows.Scan(&j.ID, &j.Model, &j.Revision, &j.Device, &j.State, &progress, &j.Error, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(progress), &j.Progress); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
func (rt *Runtime) enqueueModel(ctx context.Context, m modelInfo, device string) (modelJob, error) {
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(m.ID+"/"+m.Revision+"/"+device)))[:24]
	now := nowUTCString()
	_, err := rt.store.db.ExecContext(ctx, `INSERT INTO model_install_jobs(id,model,revision,device,state,created_at,updated_at) VALUES(?,?,?,?,'queued',?,?) ON CONFLICT(id) DO NOTHING`, id, m.ID, m.Revision, device, now, now)
	if err != nil {
		return modelJob{}, err
	}
	jobs, err := rt.modelJobs(ctx)
	if err != nil {
		return modelJob{}, err
	}
	for _, j := range jobs {
		if j.ID == id {
			return j, nil
		}
	}
	return modelJob{}, sql.ErrNoRows
}
func (rt *Runtime) updateModelJob(j modelJob) error {
	p, _ := json.Marshal(j.Progress)
	_, err := rt.store.db.ExecContext(context.Background(), `UPDATE model_install_jobs SET state=?,progress=?,error=?,updated_at=? WHERE id=? AND state!='cancelled'`, j.State, string(p), j.Error, nowUTCString(), j.ID)
	return err
}
func (rt *Runtime) modelsHandler(w http.ResponseWriter, r *http.Request) {
	// The HTTP router has already stripped the deployment base path.
	path := strings.TrimPrefix(r.URL.Path, "/settings/models")
	if path == "" && r.Method == http.MethodGet {
		device := r.URL.Query().Get("device")
		if device == "" {
			device, _ = effectiveDevice(rt.currentSettings().executionDeviceOverride())
		}
		if device != "cpu" && device != "cuda" {
			writeJSONError(w, 400, "device must be cpu or cuda")
			return
		}
		inventory, err := rt.cachedModelInventory(r.Context(), device)
		if err != nil {
			writeJSONError(w, 503, err.Error())
			return
		}
		// Settings offers what can be installed and selected; a retired model
		// only ever stands in, named on the model it stands in for. It is
		// named on an installed model only once that model's runtime check
		// failed: one not checked yet (after a restart, or while its install
		// job waits to check it) is checked by the next build, which
		// transcribes with it when the check passes.
		models := []modelInfo{}
		for _, m := range inventory {
			if m.ReplacedBy != "" {
				continue
			}
			if !m.Ready && (!m.Installed || rt.modelCheckHasFailed(m, device)) {
				if candidates := rt.standInCandidates(inventory, m, device); len(candidates) > 0 {
					m.StandIn = candidates[0].ID
				}
			}
			models = append(models, m)
		}
		jobs, err := rt.modelJobs(r.Context())
		if err != nil {
			writeJSONError(w, 500, err.Error())
			return
		}
		if !rt.topicsUnlocked(r.Context()) {
			models, jobs = withoutTopicsModels(models, jobs)
		}
		writeJSON(w, 200, map[string]any{"models": models, "jobs": jobs, "downloads_allowed": !rt.cfg.DisallowModelDownload, "device": device})
		return
	}
	if path == "/install" && r.Method == http.MethodPost {
		var in struct {
			Model    string `json:"model"`
			Revision string `json:"revision"`
			Device   string `json:"device"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			writeJSONError(w, 400, "invalid installation request")
			return
		}
		if in.Device != "cpu" && in.Device != "cuda" {
			writeJSONError(w, 400, "device must be cpu or cuda")
			return
		}
		models, err := rt.modelInventory(r.Context(), in.Device)
		if err != nil {
			writeJSONError(w, 503, err.Error())
			return
		}
		m, err := findModel(models, in.Model, in.Revision)
		if err == nil && m.Kind == modelKindEmbedding && !rt.topicsUnlocked(r.Context()) {
			// The locked preview offers no topics model (topics_preview.go).
			err = fmt.Errorf("unsupported model/revision %s/%s", in.Model, in.Revision)
		}
		if err != nil {
			writeJSONError(w, 400, err.Error())
			return
		}
		if m.Kind == modelKindDiarization && in.Device != "cpu" {
			writeJSONError(w, 400, "Speaker separation runs on the CPU; install it with device cpu")
			return
		}
		if m.Kind == modelKindEmbedding && in.Device != "cpu" {
			writeJSONError(w, 400, "Topic suggestions run on the CPU; install the model with device cpu")
			return
		}
		if in.Device == "cuda" && !modelSupportsCUDA(in.Model) {
			writeJSONError(w, 400, fmt.Sprintf("Model %s does not support CUDA", in.Model))
			return
		}
		if rt.cfg.DisallowModelDownload && !m.Installed {
			writeJSONError(w, 403, "Downloads are disabled. Use zirmeto-nc models import with local files.")
			return
		}
		j, err := rt.enqueueModel(r.Context(), m, in.Device)
		if err != nil {
			writeJSONError(w, 500, err.Error())
			return
		}
		// The body is the job, and Settings reads the jobs from the inventory
		// afterwards, so the answer carries no Location. Under AppAPI, Nextcloud's proxy hands headers to
		// PHP, which turns any answer with a Location into a 302 unless it is a
		// 201 or a 3xx: the browser then followed the job's path outside the
		// proxy and the install looked like a 404.
		writeJSON(w, http.StatusAccepted, j)
		return
	}
	if strings.HasPrefix(path, "/jobs/") {
		parts := strings.Split(strings.TrimPrefix(path, "/jobs/"), "/")
		jobs, err := rt.modelJobs(r.Context())
		if err != nil {
			writeJSONError(w, 500, err.Error())
			return
		}
		var job *modelJob
		for i := range jobs {
			if jobs[i].ID == parts[0] {
				job = &jobs[i]
				break
			}
		}
		// The locked preview hides the topics model's jobs; one can still be
		// cancelled, so locking mid-download can stop it.
		if job == nil || job.Model == defaultEmbeddingModel && !rt.topicsUnlocked(r.Context()) && !(len(parts) == 2 && parts[1] == "cancel") {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			writeJSON(w, 200, job)
			return
		}
		if len(parts) == 2 && r.Method == http.MethodPost {
			rt.modelMu.Lock()
			defer rt.modelMu.Unlock()
			switch parts[1] {
			case "cancel":
				if job.State == "ready" || job.State == "failed" || job.State == "cancelled" {
					writeJSON(w, 200, job)
					return
				}
				_, err = rt.store.db.ExecContext(r.Context(), `UPDATE model_install_jobs SET state='cancelled',updated_at=? WHERE id=?`, nowUTCString(), job.ID)
				if rt.modelCancel != nil && rt.modelJobID == job.ID {
					rt.modelCancel()
				}
			case "retry":
				if job.State != "failed" && job.State != "cancelled" && job.State != "ready" {
					writeJSON(w, 200, job)
					return
				}
				// Do not let a cancelled worker overwrite a retried job's state.
				if rt.modelJobID == job.ID {
					writeJSONError(w, 409, "Cancellation is still finishing; retry in a moment.")
					return
				}
				if rt.cfg.DisallowModelDownload {
					models, e := rt.modelInventory(r.Context(), job.Device)
					if e != nil {
						writeJSONError(w, 503, e.Error())
						return
					}
					m, e := findModel(models, job.Model, job.Revision)
					if e != nil || !m.Installed {
						writeJSONError(w, 403, "Downloads are disabled; import local files first.")
						return
					}
				}
				_, err = rt.store.db.ExecContext(r.Context(), `UPDATE model_install_jobs SET state='queued',error='',updated_at=? WHERE id=?`, nowUTCString(), job.ID)
			default:
				http.NotFound(w, r)
				return
			}
			if err != nil {
				writeJSONError(w, 500, err.Error())
				return
			}
			writeJSON(w, 202, map[string]bool{"accepted": true})
			return
		}
	}
	writeMethodNotAllowed(w, "GET, POST")
}
func (rt *Runtime) startModelWorker() {
	rt.workerWG.Add(1)
	go func() {
		defer rt.workerWG.Done()
		// Durable intent survives process death; cancelled/failed jobs remain terminal.
		_, err := rt.store.db.ExecContext(rt.ctx, `UPDATE model_install_jobs SET state='queued' WHERE state NOT IN ('ready','failed','cancelled')`)
		if err != nil {
			rt.logger.Printf("model job recovery: %v", err)
			return
		}
		// An upgrade can retire the pinned model: move the pin and queue the
		// replacement. Then make sure the active model is installed and checked
		// on this runtime, or on its way: app/native-runtime changes invalidate
		// readiness, not the model bytes, and an install interrupted before its
		// job was saved has to be queued again. Either step retries until it
		// succeeds, so a slow first start or a failed enqueue cannot leave
		// transcription waiting on an install nobody queued.
		checkSpeechModel := func() error {
			if _, err := rt.migrateRetiredSpeechModel(rt.ctx); err != nil {
				return fmt.Errorf("retired speech model check: %w", err)
			}
			if err := rt.recoverActiveSpeechModel(rt.ctx); err != nil {
				return fmt.Errorf("active speech model check: %w", err)
			}
			return nil
		}
		reportCheckErr := func(err error) {
			rt.logger.Printf("stt_settings: %v", err)
			if rt.speechModelCheckFailed != nil {
				rt.speechModelCheckFailed(err)
			}
		}
		checkErr := checkSpeechModel()
		if checkErr != nil {
			reportCheckErr(checkErr)
		} else {
			rt.requestRetiredPrune()
			rt.pruneRetiredSpeechModels(rt.ctx)
		}
		lastCheck := time.Now()
		// The embedding model's readiness survives restarts, so it is
		// checked again in the background, once no other job waits: it never
		// delays the transcription model. A failure pauses suggestions.
		recheckEmbedding := rt.topicSuggestionsOn(rt.ctx)
		var recheckAt time.Time
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			if rt.ctx.Err() != nil {
				return
			}
			if checkErr != nil && time.Since(lastCheck) > speechModelCheckRetry {
				checkErr = checkSpeechModel()
				lastCheck = time.Now()
				if checkErr != nil {
					reportCheckErr(checkErr)
				} else {
					rt.requestRetiredPrune()
				}
			}
			rt.pruneRetiredSpeechModels(rt.ctx)
			jobs, err := rt.modelJobs(rt.ctx)
			if err == nil {
				ran := false
				for _, j := range jobs {
					// The locked preview runs no topics model job, even one
					// queued before it was locked.
					if j.State == "queued" && (j.Model != defaultEmbeddingModel || rt.topicsUnlocked(rt.ctx)) {
						if rt.runModelJob(j) {
							recheckEmbedding, recheckAt = true, time.Now().Add(modelRecheckRetry)
						}
						ran = true
						break
					}
				}
				if !ran && recheckEmbedding && checkErr == nil && !time.Now().Before(recheckAt) {
					recheckEmbedding = false
					rt.recheckEmbeddingModel()
				}
			}
			select {
			case <-rt.ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

// runModelJob installs and checks one queued model. It reports whether the
// job was a recheck of a ready model that was put off: the caller asks again
// later.
func (rt *Runtime) runModelJob(job modelJob) (recheckDeferred bool) {
	rt.modelMu.Lock()
	ctx, cancel := context.WithCancel(rt.ctx)
	// Recheck cancellation after selecting a queued snapshot.
	var state string
	err := rt.store.db.QueryRowContext(ctx, `SELECT state FROM model_install_jobs WHERE id=?`, job.ID).Scan(&state)
	if err != nil || state != "queued" {
		cancel()
		rt.modelMu.Unlock()
		return false
	}
	// A recheck of a model that is ready already is optional: it neither
	// waits for memory nor holds the build gate while it waits.
	recheck := job.ID == rt.recheckJobID
	rt.recheckJobID = ""
	readyProgress := job.Progress
	rt.modelCancel = cancel
	rt.modelJobID = job.ID
	rt.modelMu.Unlock()
	defer func() { cancel(); rt.modelMu.Lock(); rt.modelCancel = nil; rt.modelJobID = ""; rt.modelMu.Unlock() }()
	run := func() error {
		if err := rt.modelCommand(ctx, &job, "install", true); err != nil {
			return err
		}
		// Network transfer never holds the inference gate. The expensive probe
		// shares the same admission gate and memory/VRAM policy as meeting builds.
		// A build holds the gate for its whole run, so wait for it in a way
		// Cancel can interrupt. The probe removes the files of the model this
		// one replaces, so holding the gate is also what keeps it from
		// removing them under a build standing in with them.
		limits := resourceLimitsFromEnv()
		needMB := limits.minFreeMemForBuild(job.Device, job.Model)
		if recheck {
			if probeAvailableMem() < needMB || !rt.buildExecutionMu.TryLock() {
				return errModelRecheckDeferred
			}
		} else {
			for !rt.buildExecutionMu.TryLock() {
				if rt.modelGateBusy != nil {
					rt.modelGateBusy()
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
			}
		}
		defer rt.buildExecutionMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if recheck && probeAvailableMem() < needMB {
			return errModelRecheckDeferred
		}
		job.State = "checking"
		job.Progress.Phase = "checking"
		if err := rt.updateModelJob(job); err != nil {
			return err
		}
		if !recheck {
			if err := limits.waitForMemory(ctx, needMB, rt.logger.Printf); err != nil {
				return err
			}
		}
		err := rt.modelCommand(ctx, &job, "probe", false)
		rt.noteModelCheck(ctx, job.Model, job.Revision, job.Device, err)
		if err == nil {
			rt.requestRetiredPrune()
		}
		return err
	}
	err = run()
	if ctx.Err() != nil {
		if rt.ctx.Err() != nil {
			// A recheck that shutdown stopped leaves the model ready, as it
			// was; the next start checks it again.
			job.State, job.Error = "queued", ""
			if recheck {
				job.State, job.Progress = "ready", readyProgress
			}
			_ = rt.updateModelJob(job)
		}
		return false
	}
	if errors.Is(err, errModelRecheckDeferred) {
		job.State, job.Error, job.Progress = "ready", "", readyProgress
		if err := rt.updateModelJob(job); err != nil {
			rt.logger.Printf("persist model result: %v", err)
		}
		return true
	}
	if err != nil {
		job.State = "failed"
		job.Error = err.Error()
	} else {
		job.State = "ready"
		job.Error = ""
	}
	rt.invalidateModelInventory()
	if err := rt.updateModelJob(job); err != nil {
		rt.logger.Printf("persist model result: %v", err)
	}
	return false
}
func (rt *Runtime) modelCommand(ctx context.Context, job *modelJob, action string, noProbe bool) error {
	args := []string{"models", action, job.Model, "--revision", job.Revision, "--cache-root", rt.cfg.ModelCacheRoot, "--device", job.Device, "--progress-json"}
	if noProbe {
		args = append(args, "--no-probe")
	}
	cmd := exec.CommandContext(ctx, rt.cfg.ZirmetoBin, args...)
	cmd.Env = rt.modelEnv()
	if action == "probe" {
		var err error
		cmd.Env, err = resourceLimitsFromEnv().applyToEnv(cmd.Env, job.Device, job.Model)
		if err != nil {
			return err
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process) }
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	var saveErr error
	for scanner.Scan() {
		var p modelProgress
		if e := json.Unmarshal(scanner.Bytes(), &p); e != nil || p.Version != 1 {
			saveErr = errors.New("invalid model progress protocol")
			_ = killProcessGroup(cmd.Process)
			break
		}
		// Terminal readiness belongs to the job result, after successful child exit.
		job.Progress = p
		job.State = p.Phase
		if p.Phase == "ready" {
			job.State = "checking"
		}
		if e := rt.updateModelJob(*job); e != nil {
			saveErr = e
			_ = killProcessGroup(cmd.Process)
			break
		}
	}
	waitErr := cmd.Wait()
	if saveErr != nil {
		return saveErr
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if waitErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 2000 {
			detail = detail[len(detail)-2000:]
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == modelExitTempFail {
			// The recorder refused for lack of RAM or VRAM. Waiting can fix that.
			return &resourceUnavailableError{resource: "memory for the model check", detail: detail}
		}
		return fmt.Errorf("%s: %w: %s", action, waitErr, detail)
	}
	return nil
}

// modelExitTempFail is the recorder's `zirmeto-nc models` exit status when a
// runtime check was refused for lack of memory (EX_TEMPFAIL).
const modelExitTempFail = 75
