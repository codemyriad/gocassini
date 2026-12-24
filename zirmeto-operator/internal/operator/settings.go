package operator

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

// STTSettings is the operator-owned, persisted speech-to-text policy. Until
// the first save the operator runs on an auto default derived from the host
// hardware; the admin UI can later pin a quality tier (and optional device/model
// overrides) which the operator injects into every record/build/doctor
// subprocess. This is the authoritative source for STT policy: it overrides the
// image's baked CASSINI_STT_* env (the deployed image pins
// CASSINI_STT_MODEL=int8, which would otherwise shadow the chosen tier) so the
// recorder's auto-detect + tier resolution (D-434) actually runs (D-435).
type STTSettings struct {
	RetainVideo     bool   `json:"retain_video"`
	SourceRetention string `json:"source_retention"`
	// MeetingFormat controls publication, independently of transcription and local capture retention.
	MeetingFormat        string `json:"meeting_format"`
	TranscriptionEnabled bool   `json:"transcription_enabled"`
	// ShareAudience selects the recording share audience as a named choice:
	// "room" (the default) shares with everyone in the Talk room, "attendees"
	// shares only with the people Talk reports in the call while it is being
	// recorded. A string rather than a boolean so another audience can be added
	// without a migration. The chosen mode is frozen on the job at recording
	// start, so a later settings change cannot alter an in-progress recording.
	ShareAudience string `json:"share_audience"`
	// ShareWithStarter says whether the person who started a recording (the
	// room owner, for automatic recordings) always receives it, even when the
	// audience above leaves them out (#505). Nil is the historical default,
	// true, so a settings file from before the option keeps that behaviour.
	// Like the audience, it is frozen on a recording when it starts.
	ShareWithStarter          *bool    `json:"share_with_starter,omitempty"`
	TranscriptStyle           string   `json:"transcript_style,omitempty"`
	TranscriptStyleNoticeSeen bool     `json:"transcript_style_notice_seen,omitempty"`
	ActiveModel               string   `json:"active_model,omitempty"`
	ActiveRevision            string   `json:"active_revision,omitempty"`
	Quality                   string   `json:"quality"`
	DeviceOverride            string   `json:"device_override,omitempty"`
	TranscriptionTerms        []string `json:"transcription_terms,omitempty"`
	// SearchAliases are the spellings the speech recogniser produces for names
	// an operator cares about, so a search for the name finds them (D-623).
	//
	// One group per name: the first entry is what someone would type, the rest
	// are what the transcript actually says. Configurable because the variants
	// are specific to a deployment's own vocabulary and its own model — the
	// built-in list cannot know that this team calls something "Eisbuk" and
	// that Parakeet writes it "ice book".
	//
	// Sibling of TranscriptionTerms rather than derived from it: those bias the
	// recogniser so it gets the name RIGHT next time (D-726), while these find
	// the recordings where it already got it wrong. An operator needs both, and
	// only ever learns the variants by reading a transcript.
	SearchAliases [][]string `json:"search_aliases,omitempty"`
	// TopicSuggestions is saved through ADMIN /settings/topics only, so a
	// PUT /settings never changes it (docs/proposals/automatic-tagging).
	TopicSuggestions    topicSettings `json:"topic_suggestions"`
	Source              string        `json:"source"` // "auto" | "user"
	HardwareFingerprint string        `json:"hardware_fingerprint"`
	DetectedGPU         bool          `json:"detected_gpu"`
	Cores               int           `json:"cores"`

	// A CUDA pin under automatic quality falls back to CPU for this boot.
	deferCUDAPin bool

	// StandInFor, StandInReason and StandInDetail are set by build admission
	// alone, for one build: ActiveModel is then a retired model standing in
	// for StandInFor, which is not ready (see admitStandIn). They are never
	// saved, in the settings or in a job's snapshot of them.
	StandInFor    string `json:"-"`
	StandInReason string `json:"-"`
	StandInDetail string `json:"-"`
}

const (
	sttQualityFast     = "fast"
	sttQualityBalanced = "balanced"
	sttQualityBest     = "best"

	sttSourceAuto = "auto"
	sttSourceUser = "user"

	shareAudienceRoom      = "room"
	shareAudienceAttendees = "attendees"
	// shareAudienceModerators shares with the room's owner and moderators,
	// whether or not they were in the call (#480).
	shareAudienceModerators = "moderators"

	envSTTQuality           = "CASSINI_STT_QUALITY"
	envSTTNumThreads        = "CASSINI_STT_NUM_THREADS"
	envSTTThreadsManaged    = "CASSINI_STT_THREADS_MANAGED"
	envSTTStreamConcurrency = "CASSINI_STT_STREAM_CONCURRENCY"
	envSTTAdditionalModels  = "CASSINI_STT_ADDITIONAL_MODELS"
	envTranscriptionTerms   = "CASSINI_TRANSCRIPTION_TERMS"
	// Every model command and build uses the operator's resolved persistent root.
	envCacheRoot = "CASSINI_CACHE_ROOT"
	// The stand-in of one admitted build: the recorder keeps a retired
	// CASSINI_STT_MODEL only when these name the model replacing it.
	envSTTStandInFor    = "CASSINI_STT_STAND_IN_FOR"
	envSTTStandInReason = "CASSINI_STT_STAND_IN_REASON"
	envSTTStandInDetail = "CASSINI_STT_STAND_IN_DETAIL"
	// Meeting builds always forbid acquisition; installation jobs use the
	// operator policy instead of inheriting a possibly stale shell value.
	envDisallowModelDownload = "CASSINI_DISALLOW_MODEL_DOWNLOAD"

	// Review rule for every settings limit (these, the source-retention rules
	// and the LLM limits): never tighten one with a plain change. The loader
	// rejects the whole settings.json when one value breaks a limit, so a
	// lower limit would turn off transcription on every install that saved
	// more. A PR that tightens a limit must make the loader trim or drop the
	// offending value, with a log line, instead. See CONTRIBUTING.md.
	maxTranscriptionTerms     = 100
	maxTranscriptionTermRunes = 100

	// Bounds on the alias table. Every query expands through it, so an
	// unbounded one is a way to make every search slow.
	maxSearchAliasGroups   = 100
	maxSearchAliasVariants = 25
)

// SettingsMigration describes a persisted STT policy that names a device this
// operator cannot execute. The loader clears only the unsupported override, in
// memory and (best effort) in settings.json; the remaining policy stays intact.
//
// SaveError is set when the cleared policy could not be written: the running
// policy is still the cleared one, and the next start clears it again.
type SettingsMigration struct {
	Path                   string
	ClearedDeviceOverride  string
	Quality                string
	Source                 string
	TranscriptionTermCount int
	SaveError              string
}

// Message is suitable for the operator log. It explains both what changed and
// how an administrator can restore an explicit, supported override without
// logging the vocabulary itself.
func (m SettingsMigration) Message() string {
	msg := fmt.Sprintf(
		"stt_settings migrated %s: cleared unsupported device_override=%q; preserved quality=%q, source=%q, and %d transcription terms; the policy now auto-selects the device, and Settings can still pin cpu or cuda",
		m.Path,
		m.ClearedDeviceOverride,
		m.Quality,
		m.Source,
		m.TranscriptionTermCount,
	)
	if m.SaveError != "" {
		msg += fmt.Sprintf("; the change could not be saved (%s), so the next start clears it again", m.SaveError)
	}
	return msg
}

// SettingsMigrationReporter is invoked after the loader healed a legacy settings
// file, whether or not the healed file reached disk. Keeping reporting as an
// injected callback lets startup use the Runtime logger without coupling this
// persistence helper to a process-global logger.
type SettingsMigrationReporter func(SettingsMigration)

// normalizeTranscriptionTerms turns user-entered glossary rows into bounded
// preferred spellings for the speech recogniser. The first spelling wins when
// entries differ only by case.
func normalizeTranscriptionTerms(terms []string) ([]string, error) {
	out := make([]string, 0, len(terms))
	seen := make(map[string]struct{}, len(terms))
	for _, term := range terms {
		term = strings.Join(strings.Fields(term), " ")
		if term == "" {
			continue
		}
		if utf8.RuneCountInString(term) > maxTranscriptionTermRunes {
			return nil, fmt.Errorf("term %q exceeds %d characters", term, maxTranscriptionTermRunes)
		}
		key := strings.ToLower(term)
		if _, ok := seen[key]; ok {
			continue
		}
		if len(out) == maxTranscriptionTerms {
			return nil, fmt.Errorf("at most %d terms are allowed", maxTranscriptionTerms)
		}
		seen[key] = struct{}{}
		out = append(out, term)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// normalizeSearchAliases bounds and tidies the configured alias groups.
//
// A group of one is dropped rather than rejected: it expands to nothing, so
// keeping it would only make the settings look like they do something. That
// happens naturally when an operator starts a row and has not yet added the
// misspelling they saw.
func normalizeSearchAliases(groups [][]string) ([][]string, error) {
	out := make([][]string, 0, len(groups))
	for _, group := range groups {
		variants := make([]string, 0, len(group))
		seen := make(map[string]struct{}, len(group))
		for _, variant := range group {
			variant = strings.Join(strings.Fields(variant), " ")
			if variant == "" {
				continue
			}
			if utf8.RuneCountInString(variant) > maxTranscriptionTermRunes {
				return nil, fmt.Errorf("alias %q exceeds %d characters", variant, maxTranscriptionTermRunes)
			}
			key := strings.ToLower(variant)
			if _, ok := seen[key]; ok {
				continue
			}
			if len(variants) == maxSearchAliasVariants {
				return nil, fmt.Errorf("at most %d spellings are allowed per name", maxSearchAliasVariants)
			}
			seen[key] = struct{}{}
			variants = append(variants, variant)
		}
		if len(variants) < 2 {
			continue
		}
		if len(out) == maxSearchAliasGroups {
			return nil, fmt.Errorf("at most %d names are allowed", maxSearchAliasGroups)
		}
		out = append(out, variants)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// settingsPath returns the settings.json location: the same persistent dir as
// the sqlite DB, so the config survives restart + redeploy on the AppAPI
// volume.
func settingsPath(cfg Config) string {
	return filepath.Join(filepath.Dir(cfg.DBPath), "settings.json")
}

// detectGPU reports whether an NVIDIA GPU device node is visible. It mirrors
// the recorder's `--device auto` detection (NVIDIA device node) so the
// operator's auto default tracks what the recorder will actually use (D-434).
func detectGPU() bool {
	for _, node := range []string{"/dev/nvidia0", "/dev/nvidiactl"} {
		if _, err := os.Stat(node); err == nil {
			return true
		}
	}
	return false
}

// hardwareFingerprint is a short, comparable summary of the host so an auto
// default can detect when the hardware changed (GPU added/removed) across
// restarts and re-derive accordingly.
func hardwareFingerprint(gpu bool, cores int) string {
	// CUDA capability is part of the fingerprint because it changes what a
	// build does without any hardware changing: swapping the plain image for
	// the -cuda one on the same host must re-derive an auto policy.
	return fmt.Sprintf("gpu=%t;cuda=%t;cores=%d", gpu, cudaCapableHost(), cores)
}

// defaultQualityForHardware picks the auto-default tier from the device builds
// will really use. On CUDA fp32 is both the quality ceiling and the fast
// option, so "best"; otherwise "balanced" (int8), the tier a 4-core host can
// sustain and whose RAM floor it can meet.
//
// This takes effective CUDA capability, not raw device visibility: the plain
// image installed on a GPU daemon sees /dev/nvidia* but transcribes on the CPU,
// and defaulting it to "best" would pick the 4.5GiB fp32 tier for a host that
// wanted balanced.
func defaultQualityForHardware(cudaCapable bool) string {
	if cudaCapable {
		return sttQualityBest
	}
	return sttQualityBalanced
}

// normalizeQuality coerces an arbitrary input to one of fast|balanced|best,
// defaulting to balanced for anything unrecognised.
func normalizeQuality(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case sttQualityFast:
		return sttQualityFast
	case sttQualityBest:
		return sttQualityBest
	case sttQualityBalanced:
		return sttQualityBalanced
	default:
		return sttQualityBalanced
	}
}

// SharesWithStarter is whether the starter always receives a recording: true
// unless an administrator turned it off.
func (s STTSettings) SharesWithStarter() bool {
	return s.ShareWithStarter == nil || *s.ShareWithStarter
}

// normalizeShareAudience returns the persisted named audience mode, defaulting
// an omitted value to the historical room audience. Any other value is refused
// rather than silently coerced: the mode decides who can read a recording.
func normalizeShareAudience(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", shareAudienceRoom:
		return shareAudienceRoom, nil
	case shareAudienceAttendees:
		return shareAudienceAttendees, nil
	case shareAudienceModerators:
		return shareAudienceModerators, nil
	default:
		return "", fmt.Errorf("share_audience must be room, attendees or moderators (got %q)", value)
	}
}

// normalizeSavedAudience is the fail-closed reader for a mode saved on a job
// (or carried in a catalog). An omitted value is the historical room audience;
// an unrecognised one is treated as attendees, so a future mode this build does
// not know cannot widen a recording to the whole room (#480).
func normalizeSavedAudience(value string) string {
	mode, err := normalizeShareAudience(value)
	if err != nil {
		return shareAudienceAttendees
	}
	return mode
}

// detectSettings builds a fresh auto default from the live host hardware.
func detectSettings() STTSettings {
	gpu := detectGPU()
	cores := runtime.NumCPU()
	return STTSettings{
		TranscriptStyleNoticeSeen: true,
		MeetingFormat:             "opus",
		ShareAudience:             shareAudienceRoom,
		Quality:                   defaultQualityForHardware(cudaCapableHost()),
		Source:                    sttSourceAuto,
		HardwareFingerprint:       hardwareFingerprint(gpu, cores),
		DetectedGPU:               gpu,
		Cores:                     cores,
	}
}

// LoadOrInitSettings loads settings.json. A missing file gives the detected
// defaults and is not created: settings.json is written only by a save (PUT
// /settings, the retired-model migration), so its absence stays visible.
//
// Loading refreshes the DetectedGPU/Cores/HardwareFingerprint display fields
// in memory. When the stored source is "auto" the quality tier is derived from
// the live host in memory too. The device override is preserved, with CPU
// fallback for an automatic policy when CUDA is unavailable. A hardware
// change never writes the file.
func LoadOrInitSettings(path string) (STTSettings, error) {
	return LoadOrInitSettingsWithMigrationReporter(path, nil)
}

// LoadOrInitSettingsWithMigrationReporter is LoadOrInitSettings with an
// optional structured notification for persisted-policy migrations.
func LoadOrInitSettingsWithMigrationReporter(path string, report SettingsMigrationReporter) (STTSettings, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return detectSettings(), nil
		}
		return STTSettings{}, fmt.Errorf("read settings: %w", err)
	}

	var s STTSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		return STTSettings{}, fmt.Errorf("parse settings %s: %w", path, err)
	}
	if s.MeetingFormat == "" {
		s.MeetingFormat = "opus"
	}
	if s.MeetingFormat != "opus" && s.MeetingFormat != "json" {
		return STTSettings{}, fmt.Errorf("invalid meeting_format %q", s.MeetingFormat)
	}
	audience, err := normalizeShareAudience(s.ShareAudience)
	if err != nil {
		return STTSettings{}, fmt.Errorf("parse settings %s: %w", path, err)
	}
	s.ShareAudience = audience
	if err := normalizeSourceRetention(&s); err != nil {
		return STTSettings{}, err
	}
	aliases, err := normalizeSearchAliases(s.SearchAliases)
	if err != nil {
		return STTSettings{}, fmt.Errorf("parse settings %s search_aliases: %w", path, err)
	}
	s.SearchAliases = aliases
	s.TranscriptionTerms, err = normalizeTranscriptionTerms(s.TranscriptionTerms)
	if err != nil {
		return STTSettings{}, fmt.Errorf("parse settings %s transcription_terms: %w", path, err)
	}

	var migration SettingsMigration
	originalDeviceOverride := s.DeviceOverride
	deviceOverride := strings.ToLower(strings.TrimSpace(originalDeviceOverride))
	if deviceOverride == "auto" {
		deviceOverride = ""
	}
	if !validDeviceOverride(deviceOverride) {
		migration.ClearedDeviceOverride = originalDeviceOverride
		deviceOverride = ""
	}
	s.DeviceOverride = deviceOverride

	s.Quality = normalizeQuality(s.Quality)
	if s.Source != sttSourceUser {
		s.Source = sttSourceAuto
	}

	gpu := detectGPU()
	s.DetectedGPU = gpu
	s.Cores = runtime.NumCPU()
	s.HardwareFingerprint = hardwareFingerprint(gpu, s.Cores)
	if s.Source == sttSourceAuto {
		cudaCapable := cudaCapableHost()
		s.Quality = defaultQualityForHardware(cudaCapable)
		s.deferCUDAPin = s.DeviceOverride == deviceCUDA && !cudaCapable
	}

	if migration.ClearedDeviceOverride != "" {
		// An override no build can run on is cleared on disk too, best effort.
		// A failed write keeps the parsed policy; the next start tries again.
		if err := Save(path, s); err != nil {
			migration.SaveError = err.Error()
		}
		reportSettingsMigration(report, path, migration, s)
	}
	return s, nil
}

func reportSettingsMigration(report SettingsMigrationReporter, path string, migration SettingsMigration, s STTSettings) {
	if report == nil {
		return
	}
	migration.Path = path
	migration.Quality = s.Quality
	migration.Source = s.Source
	migration.TranscriptionTermCount = len(s.TranscriptionTerms)
	report(migration)
}

// Save writes settings.json atomically (temp file + rename) so a crash mid-write
// cannot truncate the persisted config.
func Save(path string, s STTSettings) error {
	if err := normalizeSourceRetention(&s); err != nil {
		return err
	}
	if s.MeetingFormat == "" {
		s.MeetingFormat = "opus"
	}
	if s.MeetingFormat != "opus" && s.MeetingFormat != "json" {
		return fmt.Errorf("meeting_format must be opus or json")
	}
	audience, err := normalizeShareAudience(s.ShareAudience)
	if err != nil {
		return err
	}
	s.ShareAudience = audience
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("settings path must not be empty")
	}
	deviceOverride := strings.ToLower(strings.TrimSpace(s.DeviceOverride))
	if !validDeviceOverride(deviceOverride) {
		return fmt.Errorf("device_override %q is not supported; expected \"\", auto, cpu or cuda", s.DeviceOverride)
	}
	if deviceOverride == "auto" {
		deviceOverride = ""
	}
	s.DeviceOverride = deviceOverride
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir settings dir: %w", err)
	}
	terms, err := normalizeTranscriptionTerms(s.TranscriptionTerms)
	if err != nil {
		return fmt.Errorf("normalize transcription_terms: %w", err)
	}
	s.TranscriptionTerms = terms
	aliases, err := normalizeSearchAliases(s.SearchAliases)
	if err != nil {
		return fmt.Errorf("normalize search_aliases: %w", err)
	}
	s.SearchAliases = aliases
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}
	data = append(data, '\n')
	// Keep write-temp-then-rename: keepRejectedCopy's hard link relies on it.
	if err := writeFileAtomic(path, data, 0o644); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	return nil
}

func (s STTSettings) effectiveStyle() string {
	if s.TranscriptStyle == "verbatim" {
		return "verbatim"
	}
	return "clean"
}

// ChildEnv reconciles base (a copy of os.Environ()) so the stored STT config
// wins over whatever the image baked in. It strips inherited STT keys and
// re-appends only what the policy dictates:
//
//   - CASSINI_STT_QUALITY is always set from the stored tier.
//   - CASSINI_STT_DEVICE / CASSINI_STT_MODEL are stripped, then re-appended only
//     when the user set an explicit override, so otherwise the recorder's
//     auto-detect + tier resolution takes over (the deployed image pins
//     CASSINI_STT_MODEL=int8, which must NOT shadow the chosen tier).
//   - Thread settings always come from resource admission. Strip inherited
//     counts and their managed marker before applying this host's budget.
//   - CASSINI_STT_ADDITIONAL_MODELS is always stripped. Unreviewed secondary
//     graphs could fall back to CPU or allocate another model outside the
//     operator's GPU/RAM admission budget.
//   - CASSINI_TRANSCRIPTION_TERMS carries the optional, normalized preferred
//     spellings the recorder biases the speech recogniser towards.
//   - CASSINI_STT_STAND_IN_* are always stripped, and set only for a build
//     admission let a retired model stand in for its replacement.
func (s STTSettings) ChildEnv(base []string) []string {
	// Always strip the STT keys, then re-append exactly what the policy
	// dictates. Stripping unconditionally (rather than only when there is no
	// override) keeps the result duplicate-free and makes the appended override
	// the single, authoritative value.
	drop := map[string]bool{
		envDisallowModelDownload:       true,
		"CASSINI_TRANSCRIPTION":        true,
		"CASSINI_TRANSCRIPTION_REASON": true,
		"CASSINI_STT_REVISION":         true,
		"CASSINI_TRANSCRIPT_STYLE":     true,
		envSTTQuality:                  true,
		envSTTNumThreads:               true,
		envSTTThreadsManaged:           true,
		envSTTDevice:                   true,
		envSTTModel:                    true,
		envSTTAdditionalModels:         true,
		envTranscriptionTerms:          true,
		envSTTStandInFor:               true,
		envSTTStandInReason:            true,
		envSTTStandInDetail:            true,
	}

	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if drop[key] {
			continue
		}
		out = append(out, kv)
	}

	mode := "off"
	if s.TranscriptionEnabled {
		mode = "on"
	}
	out = append(out, "CASSINI_TRANSCRIPT_STYLE="+s.effectiveStyle(), "CASSINI_TRANSCRIPTION="+mode, envDisallowModelDownload+"=1")
	if s.ActiveModel != "" {
		out = append(out, envSTTModel+"="+s.ActiveModel, "CASSINI_STT_REVISION="+s.ActiveRevision)
	}
	if s.StandInFor != "" {
		out = append(out, envSTTStandInFor+"="+s.StandInFor, envSTTStandInReason+"="+s.StandInReason, envSTTStandInDetail+"="+s.StandInDetail)
	}
	out = append(out, envSTTQuality+"="+normalizeQuality(s.Quality))
	if override := s.executionDeviceOverride(); override != "" {
		out = append(out, envSTTDevice+"="+override)
	}
	if terms, err := normalizeTranscriptionTerms(s.TranscriptionTerms); err == nil && len(terms) > 0 {
		encoded, _ := json.Marshal(terms)
		out = append(out, envTranscriptionTerms+"="+string(encoded))
	}
	return out
}

// effectiveSTT is the resolved, human-readable execution view returned
// alongside the raw settings on GET. It describes what an admitted operator
// build will actually receive once the resource governor has applied its
// policy — the answer to "what will happen if I record right now", which the
// raw tier alone does not give on a host whose device is auto-selected.
type effectiveSTT struct {
	Quality string `json:"quality"`
	// Device is the concrete device the operator's resource governor will
	// inject into the next admitted build. Raw user intent remains available
	// separately as DeviceOverride.
	Device string `json:"device"`
	// Model is the concrete model the recorder will load on Device.
	Model string `json:"model,omitempty"`
	// Retained for older settings clients. Builds never download, so this is zero.
	ModelDownloadMB int `json:"model_download_mb,omitempty"`
	// MinFreeMemoryMB is the memory that must be free before a build of this
	// tier starts. An administrator who picks a heavy tier on a small host
	// otherwise learns the requirement only from a deferred build (D-702).
	MinFreeMemoryMB int    `json:"min_free_memory_mb,omitempty"`
	Note            string `json:"note"`
}

const (
	noteCUDA = "Recordings are transcribed on the GPU, one at a time."
	noteCPU  = "No GPU is available, so recordings are transcribed on the CPU. This works, but is much slower. " +
		"For GPU speed, run Cassini's CUDA image on a server with a GPU."
	notePinnedCPU    = "Set to CPU, so recordings stay on the CPU even if a GPU becomes available."
	noteCUDAUnusable = "Set to GPU, but this machine has no usable GPU. Recordings remain available as audio. " +
		"Make a GPU available or select CPU to prepare transcription."
)

// effectiveFor reports explicit Off/On policy and the pinned model. Model
// installation/readiness is reported by the model inventory.
func (rt *Runtime) effectiveFor(s STTSettings) effectiveSTT {
	effective := s.effective()
	availability := "Recordings remain available as audio."
	if s.MeetingFormat == "json" {
		availability = "Transcription-only publications have no playable audio."
		effective.Note = strings.ReplaceAll(effective.Note, "Recordings remain available as audio.", availability)
	}
	if !s.TranscriptionEnabled {
		effective.Note = "Transcription is off. " + availability
		effective.Model = ""
		effective.MinFreeMemoryMB = 0
		return effective
	}
	effective.Model = s.ActiveModel
	effective.MinFreeMemoryMB = resourceLimitsFromEnv().minFreeMemForBuild(effective.Device, effective.Model)
	if s.ActiveModel == "" {
		effective.Note = "Transcription needs a prepared model in Settings. " + availability
	}
	return effective
}

func (s STTSettings) effective() effectiveSTT {
	override := s.executionDeviceOverride()
	device, note := effectiveDevice(override)
	if override != s.DeviceOverride {
		note = "The GPU was unavailable at startup. Recordings are transcribed on the CPU for this run. The GPU setting takes effect after restarting with a usable GPU."
	}
	return effectiveSTT{
		Quality: normalizeQuality(s.Quality),
		Device:  device,
		Model:   s.modelForDevice(device),
		Note:    note,
	}
}

// executionDeviceOverride gives auto policy a CPU fallback while retaining
// the configured CUDA pin in settings.
func (s STTSettings) executionDeviceOverride() string {
	if s.deferCUDAPin && s.Source == sttSourceAuto && isCUDA(s.DeviceOverride) {
		return deviceCPU
	}
	return s.DeviceOverride
}

// effectiveDevice mirrors Runtime.resolveBuildDevice for display: it answers
// "which device will the next admitted build use", with one sentence an
// administrator can act on. It never fails — an unsatisfiable explicit override
// is reported as the device that was asked for, and /status carries the reason
// it is not usable.
func effectiveDevice(override string) (string, string) {
	cudaUsable := func() bool {
		capable, _ := imageCUDACapability()
		return capable && probeNVIDIADevice()
	}
	switch strings.ToLower(strings.TrimSpace(override)) {
	case deviceCPU:
		return deviceCPU, notePinnedCPU
	case deviceCUDA:
		if cudaUsable() {
			return deviceCUDA, noteCUDA
		}
		return deviceCUDA, noteCUDAUnusable
	default: // "", "auto", anything the loader has already normalised away
		if cudaUsable() {
			return deviceCUDA, noteCUDA
		}
		return deviceCPU, noteCPU
	}
}

// modelForDevice is the model an admitted build will load on device: the
// quality tier's model for that device. The tier is the only control — a
// per-model override existed, accepted exactly the three models the tiers
// already reach, and was removed (D-702).
func (s STTSettings) modelForDevice(device string) string {
	if s.ActiveModel != "" {
		return s.ActiveModel
	}
	return modelForQuality(s.Quality, device)
}

type settingsResponse struct {
	STTSettings
	Effective effectiveSTT `json:"effective"`
}

// settingsUpdate is the PUT body. Pointers distinguish "field omitted" from
// "field set to empty". Omitted quality preserves the automatic/user policy source.
type settingsUpdate struct {
	SourceRetention      *string `json:"source_retention"`
	RetainVideo          *bool   `json:"retain_video"`
	MeetingFormat        *string `json:"meeting_format"`
	TranscriptionEnabled *bool   `json:"transcription_enabled"`
	// ShareAudience is a pointer for the same reason as the fields above: nil
	// means "leave the audience alone", so a client that does not know about
	// the option cannot switch it off by omitting it.
	ShareAudience             *string   `json:"share_audience"`
	ShareWithStarter          *bool     `json:"share_with_starter"`
	TranscriptStyle           *string   `json:"transcript_style"`
	TranscriptStyleNoticeSeen bool      `json:"transcript_style_notice_seen"`
	ActiveModel               *string   `json:"active_model"`
	ActiveRevision            *string   `json:"active_revision"`
	Quality                   *string   `json:"quality,omitempty"`
	DeviceOverride            *string   `json:"device_override"`
	TranscriptionTerms        *[]string `json:"transcription_terms"`
	// SearchAliases is a pointer for the same reason as the fields above: nil
	// means "leave it alone", so a client that does not know about aliases
	// cannot erase them by omitting the field.
	SearchAliases *[][]string `json:"search_aliases"`
}

// currentSettings returns a copy of the in-memory STT policy, safe for
// concurrent reads at job-spawn time against PUT /settings writes (D-435).
func (rt *Runtime) currentSettings() STTSettings {
	rt.settingsMu.RLock()
	defer rt.settingsMu.RUnlock()
	s := rt.settings
	if s.SourceRetention == "" {
		s.SourceRetention = sourceStoragePolicy
	}
	if s.MeetingFormat == "" {
		s.MeetingFormat = "opus"
	}
	if s.ShareAudience == "" {
		s.ShareAudience = shareAudienceRoom
	}
	return s
}

// setSettings replaces the in-memory STT policy under the write lock, and asks
// the model worker to prune retired speech models the new policy cannot use.
func (rt *Runtime) setSettings(s STTSettings) {
	rt.settingsMu.Lock()
	rt.settings = s
	rt.settingsMu.Unlock()
	rt.requestRetiredPrune()
}

func (rt *Runtime) reportSettingsMigration(migration SettingsMigration) {
	if rt.logger != nil {
		rt.logger.Print(migration.Message())
	}
}

// validDeviceOverride reports whether a device override is one the operator can
// execute. Empty/auto lets the governor choose; cpu and cuda pin the choice.
func validDeviceOverride(device string) bool {
	switch device {
	case "", "auto", deviceCPU, deviceCUDA:
		return true
	default:
		return false
	}
}

func (rt *Runtime) settingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/settings" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		rt.handleGetSettings(w)
	case http.MethodPut:
		rt.handlePutSettings(w, r)
	default:
		writeMethodNotAllowed(w, http.MethodGet+", "+http.MethodPut)
	}
}

func (rt *Runtime) handleGetSettings(w http.ResponseWriter) {
	// A read never writes: the file is loaded once at start and replaced only
	// by a save (PUT, the retired-model migration), which updates memory too.
	s := rt.currentSettings()
	writeJSON(w, http.StatusOK, settingsResponse{STTSettings: s, Effective: rt.effectiveFor(s)})
}

// transcriptionSelectionChanged reports whether next turns transcription on, or
// changes the model, quality or device that an enabled transcription uses.
func transcriptionSelectionChanged(prev, next STTSettings) bool {
	return !prev.TranscriptionEnabled ||
		prev.ActiveModel != next.ActiveModel ||
		prev.ActiveRevision != next.ActiveRevision ||
		normalizeQuality(prev.Quality) != normalizeQuality(next.Quality) ||
		prev.DeviceOverride != next.DeviceOverride ||
		prev.executionDeviceOverride() != next.executionDeviceOverride()
}

func (rt *Runtime) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err))
		return
	}
	var in settingsUpdate
	if err := json.Unmarshal(raw, &in); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid request JSON: %v", err))
		return
	}

	// Start from the current settings so unspecified override fields are
	// preserved; the host display fields are refreshed below. The write lock
	// is held until the result is saved, so no other writer's change made in
	// between (the retired-model migration, another PUT) is overwritten.
	rt.settingsWriteMu.Lock()
	defer rt.settingsWriteMu.Unlock()
	current := rt.currentSettings()
	updated := current
	if in.TranscriptStyle != nil {
		if *in.TranscriptStyle != "clean" && *in.TranscriptStyle != "verbatim" {
			writeJSONError(w, http.StatusBadRequest, "transcript_style must be clean or verbatim")
			return
		}
		updated.TranscriptStyle = *in.TranscriptStyle
	}
	if in.TranscriptStyleNoticeSeen || updated.TranscriptStyle != "" {
		updated.TranscriptStyleNoticeSeen = true
	}
	if in.Quality != nil {
		quality := strings.ToLower(strings.TrimSpace(*in.Quality))
		switch quality {
		case sttQualityFast, sttQualityBalanced, sttQualityBest:
		default:
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("quality must be one of fast, balanced, best (got %q)", *in.Quality))
			return
		}
		updated.Quality = quality
		updated.Source = sttSourceUser
	}
	if in.SourceRetention != nil {
		updated.SourceRetention = *in.SourceRetention
	}
	if in.RetainVideo != nil {
		updated.RetainVideo = *in.RetainVideo
	}
	if in.MeetingFormat != nil {
		if *in.MeetingFormat != "opus" && *in.MeetingFormat != "json" {
			writeJSONError(w, http.StatusBadRequest, "meeting_format must be opus or json")
			return
		}
		updated.MeetingFormat = *in.MeetingFormat
	}
	if in.TranscriptionEnabled != nil {
		updated.TranscriptionEnabled = *in.TranscriptionEnabled
	}
	if in.ShareAudience != nil {
		audience, err := normalizeShareAudience(*in.ShareAudience)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		updated.ShareAudience = audience
	}
	if in.ShareWithStarter != nil {
		value := *in.ShareWithStarter
		updated.ShareWithStarter = &value
	}
	if in.ActiveModel != nil {
		updated.ActiveModel = *in.ActiveModel
	}
	if in.ActiveRevision != nil {
		updated.ActiveRevision = *in.ActiveRevision
	}
	if in.DeviceOverride != nil {
		device := strings.ToLower(strings.TrimSpace(*in.DeviceOverride))
		if !validDeviceOverride(device) {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("device_override must be one of \"\", auto, cpu, cuda (got %q)", *in.DeviceOverride))
			return
		}
		if device == "auto" {
			device = ""
		}
		if device != current.DeviceOverride {
			updated.deferCUDAPin = false
		}
		updated.DeviceOverride = device
	}
	if in.SearchAliases != nil {
		aliases, err := normalizeSearchAliases(*in.SearchAliases)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid search_aliases: %v", err))
			return
		}
		updated.SearchAliases = aliases
	}
	if in.TranscriptionTerms != nil {
		terms, err := normalizeTranscriptionTerms(*in.TranscriptionTerms)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid transcription_terms: %v", err))
			return
		}
		updated.TranscriptionTerms = terms
	}

	if err := normalizeSourceRetention(&updated); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Check the model only when this request would change what transcribes.
	// Readiness is invalidated by every upgrade or native-runtime change, so
	// re-checking an unchanged selection would refuse unrelated edits such as
	// vocabulary.
	if updated.TranscriptionEnabled && (transcriptionSelectionChanged(current, updated) || (updated.SourceRetention == sourceDeleteAfterProcessing && current.SourceRetention != sourceDeleteAfterProcessing)) {
		device, err := resolveDeviceForSettings(updated)
		if err != nil {
			writeJSONError(w, 409, err.Error())
			return
		}
		models, err := rt.modelInventory(r.Context(), device)
		if err != nil {
			writeJSONError(w, 503, err.Error())
			return
		}
		m, err := findModel(models, updated.ActiveModel, updated.ActiveRevision)
		if err != nil || !m.Ready || updated.ActiveRevision == "" {
			writeJSONError(w, 409, "Install and check the selected model before enabling transcription.")
			return
		}
		if !modelServesQuality(updated.Quality, device, m.ID) {
			writeJSONError(w, 409, "Use the prepared model matching the selected quality and device.")
			return
		}
	}
	// Refresh the host display fields so the persisted record reflects the
	// current hardware even as the user pins policy.
	gpu := detectGPU()
	cores := runtime.NumCPU()
	updated.DetectedGPU = gpu
	updated.Cores = cores
	updated.HardwareFingerprint = hardwareFingerprint(gpu, cores)

	if err := Save(rt.settingsPath, updated); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("save settings: %v", err))
		return
	}
	rt.setSettings(updated)
	writeJSON(w, http.StatusOK, settingsResponse{STTSettings: updated, Effective: rt.effectiveFor(updated)})
}

func boolPtr(value bool) *bool { return &value }
