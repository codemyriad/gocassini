package zirmeto

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	devStackPublicLocalHTTP  = "local-http"
	devStackPublicLANHTTP    = "lan-http"
	devStackPublicRemoteHTTP = "remote-https"

	devStackServiceLegacyDefault = "legacy-default"
	devStackServiceCore          = "core"
	devStackServiceAppAPI        = "appapi"
	devStackServiceFull          = "full"
	devStackServiceFullRemote    = "full-remote"

	devStackZirmetoNone           = "none"
	devStackZirmetoInstalledExApp = "installed-exapp"

	devStackRecordingLegacy         = "legacy"
	devStackRecordingDirectOperator = "direct-operator"
	devStackRecordingInstalledExApp = "installed-exapp"
	devStackRecordingNone           = "none"

	devStackImageBuild      = "build"
	devStackImageReuseLocal = "reuse-local"
	devStackImagePull       = "pull"

	devStackPatchAuto  = "auto"
	devStackPatchNone  = "none"
	devStackPatchForce = "force"

	devStackExistingFail   = "fail"
	devStackExistingResume = "resume"
	devStackExistingReset  = "reset"
)

type devStackPlan struct {
	Command               string
	PublicMode            string
	PublicURL             string
	PublicHost            string
	MediaHost             string
	SignalingPublicURL    string
	TalkBackendURL        string
	ServiceMode           string
	SpreedProfile         string
	ZirmetoMode           string
	RecordingBackend      string
	ExAppImageMode        string
	PatchMode             string
	ExistingResourceMode  string
	SkipStorageScaffold   bool
	StorageMode           string
	PublishedSeedDir      string
	OperatorSeedDir       string
	DownSuspend           bool
	DownVolumes           bool
	DownFull              bool
	BuildRequested        bool
	RemoteConfigRequested bool
	ValidationWarnings    []string
}

type devStackFlagOptions struct {
	publicMode          string
	publicURL           string
	publicHost          string
	mediaHost           string
	signalingPublicURL  string
	talkBackendURL      string
	serviceMode         string
	zirmetoMode         string
	recordingBackend    string
	exAppImageMode      string
	patchMode           string
	storageMode         string
	skipStorageScaffold bool
	seedPublishedDir    string
	seedOperatorDir     string
	build               bool
	resume              bool
	reset               bool
	suspend             bool
	downVolumes         bool
	downFull            bool
	set                 map[string]bool
}

type envLookupFunc func(string) (string, bool)

func osEnvLookup(key string) (string, bool) { return os.LookupEnv(key) }

func parseDevStackFlags(command string, args []string) (devStackFlagOptions, []string, error) {
	opts := devStackFlagOptions{set: map[string]bool{}}
	fs := flag.NewFlagSet("zirmeto-nc dev stack "+command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	stringFlag := func(name, usage string) *string {
		return fs.String(name, "", usage)
	}

	publicMode := stringFlag("public-mode", "public/browser mode: local-http, lan-http, remote-https")
	publicURL := stringFlag("public-url", "browser-facing public Nextcloud URL")
	publicHost := stringFlag("public-host", "browser-facing public host without scheme")
	mediaHost := stringFlag("media-host", "host/IP advertised for WebRTC media")
	signalingPublicURL := stringFlag("signaling-public-url", "browser-facing standalone signaling URL")
	talkBackendURL := stringFlag("talk-backend-url", "Nextcloud URL used by the Zirmeto ExApp for Talk callbacks")
	services := stringFlag("services", "service topology: legacy-default, core, appapi, full, full-remote")
	serviceMode := stringFlag("service-mode", "alias for --services")
	zirmetoMode := stringFlag("zirmeto", "Zirmeto install mode: none, installed-exapp")
	recordingBackend := stringFlag("recording-backend", "Talk recording backend: legacy, direct-operator, installed-exapp, none")
	exAppImageMode := stringFlag("exapp-image-mode", "ExApp image mode: build, reuse-local, pull")
	patchMode := stringFlag("patch", "patch mode: auto, none, force")
	storageMode := stringFlag("storage-mode", "deprecated compatibility setting: acl-enabled")
	skipStorageScaffold := fs.Bool("debug-skip-storage-scaffold", false,
		"debug: build no recordings storage at all — no zirmeto service account, no Team folder, and neither native app")
	seedPublishedDir := stringFlag("seed-published", "static meeting pack to import into the private recordings archive")
	seedOperatorDir := stringFlag("seed-operator", "AppAPI operator-volume seed to copy into a fresh installed ExApp")
	build := fs.Bool("build", false, "build the Zirmeto ExApp image before registration")
	resume := fs.Bool("resume", false, "reuse matching stopped containers or retained harness volumes")
	reset := fs.Bool("reset", false, "stop/remove/recreate resources for the resolved stack")
	suspend := fs.Bool("suspend", false, "for stack down: stop containers but keep them for 'up --resume'")
	downVolumes := fs.Bool("volumes", false, "for stack down: remove containers and volumes for the current config")
	downFull := fs.Bool("full", false, "for stack down: remove all harness-owned resources, including volumes and ExApp")

	if err := fs.Parse(args); err != nil {
		return opts, nil, err
	}

	fs.Visit(func(f *flag.Flag) { opts.set[f.Name] = true })
	if *serviceMode != "" && *services != "" && *serviceMode != *services {
		return opts, nil, fmt.Errorf("--services and --service-mode disagree: %q vs %q", *services, *serviceMode)
	}
	if *services == "" {
		*services = *serviceMode
	}
	if opts.set["service-mode"] {
		opts.set["services"] = true
	}

	opts.publicMode = *publicMode
	opts.publicURL = *publicURL
	opts.publicHost = *publicHost
	opts.mediaHost = *mediaHost
	opts.signalingPublicURL = *signalingPublicURL
	opts.talkBackendURL = *talkBackendURL
	opts.serviceMode = *services
	opts.zirmetoMode = *zirmetoMode
	opts.recordingBackend = *recordingBackend
	opts.exAppImageMode = *exAppImageMode
	opts.patchMode = *patchMode
	opts.storageMode = *storageMode
	opts.skipStorageScaffold = *skipStorageScaffold
	opts.seedPublishedDir = *seedPublishedDir
	opts.seedOperatorDir = *seedOperatorDir
	opts.build = *build
	opts.resume = *resume
	opts.reset = *reset
	opts.suspend = *suspend
	opts.downVolumes = *downVolumes
	opts.downFull = *downFull
	return opts, fs.Args(), nil
}

func resolveDevStackPlan(command string, args []string, lookup envLookupFunc) (devStackPlan, []string, error) {
	opts, rest, err := parseDevStackFlags(command, args)
	if err != nil {
		return devStackPlan{}, nil, err
	}

	plan := devStackPlan{Command: command}

	get := func(key string) string {
		value, _ := lookup(key)
		return value
	}
	// Config hierarchy: explicit flag > env var > default. Empty env values
	// count as unset (matching the shell-side guard in harness common.sh).
	pick := func(flagName, flagValue, envName, fallback string) string {
		if opts.set[flagName] {
			return flagValue
		}
		if value := get(envName); value != "" {
			return value
		}
		return fallback
	}

	plan.PublicMode = pick("public-mode", opts.publicMode, "CASSINI_HARNESS_PUBLIC_MODE", devStackPublicLocalHTTP)

	// An explicitly flagged non-remote public mode overrides ambient remote
	// env vars entirely: env-sourced remote inputs are ignored rather than
	// failing the plan. Remote inputs passed as flags stay contradictory.
	maskRemoteEnv := opts.set["public-mode"] && plan.PublicMode != devStackPublicRemoteHTTP
	pickRemoteInput := func(flagName, flagValue, envName string) string {
		if opts.set[flagName] {
			return flagValue
		}
		if maskRemoteEnv {
			return ""
		}
		return get(envName)
	}

	plan.PublicURL = pickRemoteInput("public-url", opts.publicURL, "CASSINI_HARNESS_PUBLIC_URL")
	plan.PublicHost = pickRemoteInput("public-host", opts.publicHost, "CASSINI_HARNESS_PUBLIC_HOST")
	plan.MediaHost = pickRemoteInput("media-host", opts.mediaHost, "CASSINI_HARNESS_MEDIA_HOST")
	plan.SignalingPublicURL = pickRemoteInput("signaling-public-url", opts.signalingPublicURL, "CASSINI_HARNESS_SIGNALING_PUBLIC_URL")
	plan.TalkBackendURL = pick("talk-backend-url", opts.talkBackendURL, "CASSINI_TALK_BACKEND_URL", "")
	plan.ServiceMode = pick("services", opts.serviceMode, "CASSINI_HARNESS_SERVICE_MODE", "")
	plan.ZirmetoMode = pick("zirmeto", opts.zirmetoMode, "CASSINI_HARNESS_CASSINI_MODE", devStackZirmetoNone)
	plan.RecordingBackend = pick("recording-backend", opts.recordingBackend, "CASSINI_HARNESS_RECORDING_BACKEND", devStackRecordingLegacy)
	plan.ExAppImageMode = pick("exapp-image-mode", opts.exAppImageMode, "CASSINI_HARNESS_EXAPP_IMAGE_MODE", devStackImageReuseLocal)
	plan.PatchMode = pick("patch", opts.patchMode, "CASSINI_HARNESS_PATCH_MODE", devStackPatchAuto)
	plan.StorageMode = pick("storage-mode", opts.storageMode, "CASSINI_HARNESS_STORAGE_MODE", "")
	plan.SkipStorageScaffold = opts.skipStorageScaffold ||
		(!opts.set["debug-skip-storage-scaffold"] && get("CASSINI_HARNESS_SKIP_STORAGE_SCAFFOLD") == "1")
	plan.PublishedSeedDir = pick("seed-published", opts.seedPublishedDir, "CASSINI_HARNESS_SEED_PUBLISHED_DIR", "")
	if plan.PublishedSeedDir != "" {
		resolved, err := resolveDevStackPublishedSeedDir(plan.PublishedSeedDir)
		if err != nil {
			return plan, rest, err
		}
		plan.PublishedSeedDir = resolved
	}
	plan.OperatorSeedDir = pick("seed-operator", opts.seedOperatorDir, "CASSINI_HARNESS_SEED_OPERATOR_DIR", "")
	if plan.OperatorSeedDir != "" {
		resolved, err := resolveDevStackOperatorSeedDir(plan.OperatorSeedDir)
		if err != nil {
			return plan, rest, err
		}
		plan.OperatorSeedDir = resolved
	}
	plan.DownSuspend = opts.suspend
	plan.DownVolumes = opts.downVolumes
	plan.DownFull = opts.downFull
	plan.BuildRequested = opts.build

	if opts.build {
		plan.ExAppImageMode = devStackImageBuild
	}
	if command != "up" && (opts.resume || opts.reset) {
		return plan, rest, errors.New("--resume and --reset apply only to stack up")
	}
	if command != "up" && command != "plan" && (opts.set["seed-published"] || opts.set["seed-operator"]) {
		return plan, rest, errors.New("--seed-published and --seed-operator apply only to stack up")
	}
	if command != "down" && (opts.suspend || opts.downVolumes || opts.downFull) {
		return plan, rest, errors.New("--suspend, --volumes, and --full apply only to stack down")
	}
	if plan.StorageMode != "" && plan.StorageMode != "acl-enabled" {
		return plan, rest, fmt.Errorf("--storage-mode %q is unsupported; use acl-enabled", plan.StorageMode)
	}
	if opts.suspend && (opts.downVolumes || opts.downFull) {
		return plan, rest, errors.New("--suspend keeps containers and cannot be combined with --volumes or --full")
	}

	switch {
	case opts.resume && opts.reset:
		return plan, rest, errors.New("--resume and --reset are mutually exclusive")
	case opts.resume:
		plan.ExistingResourceMode = devStackExistingResume
	case opts.reset:
		plan.ExistingResourceMode = devStackExistingReset
	default:
		if value := get("CASSINI_HARNESS_EXISTING"); value != "" {
			plan.ExistingResourceMode = value
		} else {
			plan.ExistingResourceMode = devStackExistingFail
		}
	}

	if plan.ServiceMode == "" {
		plan.ServiceMode = devStackServiceLegacyDefault
	}
	plan.ServiceMode = normalizeDevStackServiceMode(plan.ServiceMode)
	plan.SpreedProfile = resolveDevStackSpreedProfile(plan.ServiceMode, get("SPREED_PROFILE"))

	if plan.PublicURL != "" {
		plan.PublicURL = strings.TrimRight(plan.PublicURL, "/")
	}
	if plan.PublicHost == "" && plan.PublicURL != "" {
		if host, ok := devStackURLHost(plan.PublicURL); ok {
			plan.PublicHost = host
		}
	}
	if plan.PublicURL == "" && plan.PublicMode == devStackPublicRemoteHTTP && plan.PublicHost != "" {
		plan.PublicURL = "https://" + plan.PublicHost
	}
	if plan.SignalingPublicURL == "" && plan.PublicMode == devStackPublicRemoteHTTP && plan.PublicHost != "" {
		plan.SignalingPublicURL = "https://" + plan.PublicHost + ":8443"
	}
	plan.RemoteConfigRequested = plan.PublicMode == devStackPublicRemoteHTTP || plan.ServiceMode == devStackServiceFullRemote

	if plan.PublicMode == devStackPublicLocalHTTP {
		remoteInputs := []string{}
		for _, input := range []struct {
			flag string
			env  string
		}{
			{"public-url", "CASSINI_HARNESS_PUBLIC_URL"},
			{"public-host", "CASSINI_HARNESS_PUBLIC_HOST"},
			{"media-host", "CASSINI_HARNESS_MEDIA_HOST"},
			{"signaling-public-url", "CASSINI_HARNESS_SIGNALING_PUBLIC_URL"},
		} {
			if opts.set[input.flag] || (!maskRemoteEnv && get(input.env) != "") {
				remoteInputs = append(remoteInputs, "--"+input.flag+"/"+input.env)
			}
		}
		if len(remoteInputs) > 0 {
			sort.Strings(remoteInputs)
			return plan, rest, fmt.Errorf("remote harness inputs require --public-mode %s: %s", devStackPublicRemoteHTTP, strings.Join(remoteInputs, ", "))
		}
	}

	if err := validateDevStackPlan(plan); err != nil {
		return plan, rest, err
	}
	plan.ValidationWarnings = collectDevStackWarnings(plan, opts, lookup)
	return plan, rest, nil
}

func collectDevStackWarnings(plan devStackPlan, opts devStackFlagOptions, lookup envLookupFunc) []string {
	var warnings []string

	envValue := func(name string) (string, bool) {
		value, ok := lookup(name)
		return value, ok && value != ""
	}
	inputSet := func(flagName, envName string) bool {
		if opts.set[flagName] {
			return true
		}
		_, ok := envValue(envName)
		return ok
	}

	if spreadEnv, ok := envValue("SPREED_PROFILE"); ok && spreadEnv != plan.SpreedProfile && oneOf(plan.ServiceMode, devStackServiceCore, devStackServiceAppAPI, devStackServiceFull, devStackServiceFullRemote) {
		warnings = append(warnings, fmt.Sprintf("SPREED_PROFILE=%s is ignored because service mode %s forces SPREED_PROFILE=%s.", spreadEnv, plan.ServiceMode, plan.SpreedProfile))
	}
	if plan.ZirmetoMode == devStackZirmetoNone && inputSet("exapp-image-mode", "CASSINI_HARNESS_EXAPP_IMAGE_MODE") {
		warnings = append(warnings, fmt.Sprintf("ExApp image mode %s is ignored because Zirmeto mode is none.", plan.ExAppImageMode))
	}
	if plan.ZirmetoMode == devStackZirmetoNone && oneOf(plan.PatchMode, devStackPatchNone, devStackPatchForce) && inputSet("patch", "CASSINI_HARNESS_PATCH_MODE") {
		warnings = append(warnings, fmt.Sprintf("Patch mode %s is ignored because Zirmeto mode is none; no AppAPI CSP patch will run.", plan.PatchMode))
	}

	hasMediaStack := devStackHasMediaStack(plan)
	if !hasMediaStack && (plan.MediaHost != "" || plan.SignalingPublicURL != "") {
		warnings = append(warnings, "Media/signaling remote inputs are ignored because the resolved service topology does not start the Talk media stack.")
	}
	if plan.ZirmetoMode == devStackZirmetoInstalledExApp && oneOf(plan.RecordingBackend, devStackRecordingLegacy, devStackRecordingDirectOperator) {
		warnings = append(warnings, fmt.Sprintf("Zirmeto is installed as an ExApp, but Talk recording uses the %s backend; the installed ExApp will not receive recording callbacks.", plan.RecordingBackend))
	}
	if !hasMediaStack && plan.RecordingBackend != devStackRecordingNone && inputSet("recording-backend", "CASSINI_HARNESS_RECORDING_BACKEND") {
		warnings = append(warnings, fmt.Sprintf("Recording backend %s will not be configured because the resolved service topology does not start the Talk media stack; use recording backend none for install-only checks.", plan.RecordingBackend))
	}
	if hasMediaStack && plan.PublicMode == devStackPublicRemoteHTTP && isRFC1918IPv4Host(plan.MediaHost) {
		warnings = append(warnings, fmt.Sprintf("remote-https media host %s is private/RFC1918; browsers outside that private network will not reach WebRTC media.", plan.MediaHost))
	}

	if plan.ExistingResourceMode == devStackExistingReset && oneOf(plan.Command, "plan", "up") {
		if plan.ZirmetoMode == devStackZirmetoInstalledExApp {
			warnings = append(warnings, "Existing-resource mode reset will remove and recreate the resolved stack, including Docker Compose volumes and installed ExApp state.")
		} else {
			warnings = append(warnings, "Existing-resource mode reset will remove and recreate the resolved stack, including Docker Compose volumes.")
		}
	}
	if plan.Command == "down" && plan.DownVolumes {
		warnings = append(warnings, "down --volumes will remove current-project containers and Docker Compose volumes, plus installed ExApp containers and state volumes if present.")
	}
	if plan.Command == "down" && plan.DownFull {
		warnings = append(warnings, "down --full will remove all known harness-owned Compose and installed ExApp resources, including volumes.")
	}

	return warnings
}

func devStackHasMediaStack(plan devStackPlan) bool {
	return oneOf(plan.ServiceMode, devStackServiceFull, devStackServiceFullRemote) || plan.SpreedProfile == "full"
}

func isRFC1918IPv4Host(host string) bool {
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil || !addr.Is4() {
		return false
	}
	octets := addr.As4()
	return octets[0] == 10 ||
		(octets[0] == 172 && octets[1] >= 16 && octets[1] <= 31) ||
		(octets[0] == 192 && octets[1] == 168)
}

func normalizeDevStackServiceMode(value string) string {
	switch value {
	case "legacy", "default":
		return devStackServiceLegacyDefault
	default:
		return value
	}
}

func resolveDevStackSpreedProfile(serviceMode, spreadEnv string) string {
	switch serviceMode {
	case devStackServiceFull, devStackServiceFullRemote:
		return "full"
	case devStackServiceCore, devStackServiceAppAPI:
		return "default"
	case devStackServiceLegacyDefault:
		if spreadEnv != "" {
			return spreadEnv
		}
		return "full"
	default:
		if spreadEnv != "" {
			return spreadEnv
		}
		return "full"
	}
}

func validateDevStackPlan(plan devStackPlan) error {
	if !oneOf(plan.PublicMode, devStackPublicLocalHTTP, devStackPublicLANHTTP, devStackPublicRemoteHTTP) {
		return fmt.Errorf("invalid public mode %q", plan.PublicMode)
	}
	if !oneOf(plan.ServiceMode, devStackServiceLegacyDefault, devStackServiceCore, devStackServiceAppAPI, devStackServiceFull, devStackServiceFullRemote) {
		return fmt.Errorf("invalid service mode %q", plan.ServiceMode)
	}
	if !oneOf(plan.ZirmetoMode, devStackZirmetoNone, devStackZirmetoInstalledExApp) {
		return fmt.Errorf("invalid Zirmeto mode %q", plan.ZirmetoMode)
	}
	if !oneOf(plan.RecordingBackend, devStackRecordingLegacy, devStackRecordingDirectOperator, devStackRecordingInstalledExApp, devStackRecordingNone) {
		return fmt.Errorf("invalid recording backend %q", plan.RecordingBackend)
	}
	if !oneOf(plan.ExAppImageMode, devStackImageBuild, devStackImageReuseLocal, devStackImagePull) {
		return fmt.Errorf("invalid ExApp image mode %q", plan.ExAppImageMode)
	}
	if !oneOf(plan.PatchMode, devStackPatchAuto, devStackPatchNone, devStackPatchForce) {
		return fmt.Errorf("invalid patch mode %q", plan.PatchMode)
	}
	if !oneOf(plan.ExistingResourceMode, devStackExistingFail, devStackExistingResume, devStackExistingReset) {
		return fmt.Errorf("invalid existing-resource mode %q", plan.ExistingResourceMode)
	}
	if plan.PublicHost != "" && strings.Contains(plan.PublicHost, "://") {
		return fmt.Errorf("public host must be a bare host, got %q", plan.PublicHost)
	}
	if plan.PublicHost != "" && strings.Contains(plan.PublicHost, "/") {
		return fmt.Errorf("public host must not contain a path, got %q", plan.PublicHost)
	}
	if plan.PublicMode == devStackPublicRemoteHTTP {
		if plan.PublicURL == "" || plan.PublicHost == "" {
			return errors.New("remote-https mode requires --public-url or --public-host")
		}
		if scheme, ok := devStackURLScheme(plan.PublicURL); !ok || scheme != "https" {
			return fmt.Errorf("remote-https mode requires an https public URL, got %q", plan.PublicURL)
		}
		if plan.MediaHost == "" {
			return errors.New("remote-https mode requires --media-host / CASSINI_HARNESS_MEDIA_HOST")
		}
		if isLoopbackHost(plan.MediaHost) {
			return fmt.Errorf("remote-https media host must be non-loopback, got %q", plan.MediaHost)
		}
		if plan.SignalingPublicURL != "" {
			if scheme, ok := devStackURLScheme(plan.SignalingPublicURL); !ok || scheme != "https" {
				return fmt.Errorf("remote-https signaling public URL must be https, got %q", plan.SignalingPublicURL)
			}
		}
	}
	if plan.PublicMode == devStackPublicLANHTTP {
		if plan.PublicURL == "" {
			return errors.New("lan-http mode requires --public-url / CASSINI_HARNESS_PUBLIC_URL")
		}
		if scheme, ok := devStackURLScheme(plan.PublicURL); !ok || scheme != "http" {
			return fmt.Errorf("lan-http public URL must be http, got %q", plan.PublicURL)
		}
		if devStackHasMediaStack(plan) {
			if plan.MediaHost == "" {
				return errors.New("lan-http media mode requires --media-host / CASSINI_HARNESS_MEDIA_HOST")
			}
			if isLoopbackHost(plan.MediaHost) {
				return fmt.Errorf("lan-http media host must be non-loopback, got %q", plan.MediaHost)
			}
			if plan.SignalingPublicURL == "" {
				return errors.New("lan-http media mode requires --signaling-public-url / CASSINI_HARNESS_SIGNALING_PUBLIC_URL")
			}
			if scheme, ok := devStackURLScheme(plan.SignalingPublicURL); !ok || scheme != "http" {
				return fmt.Errorf("lan-http signaling public URL must be http, got %q", plan.SignalingPublicURL)
			}
			signalingHost, _ := devStackURLHost(plan.SignalingPublicURL)
			if isLoopbackHost(signalingHost) {
				return fmt.Errorf("lan-http signaling public URL must use a non-loopback host, got %q", plan.SignalingPublicURL)
			}
		}
	}
	if plan.TalkBackendURL != "" {
		if scheme, ok := devStackURLScheme(plan.TalkBackendURL); !ok || !oneOf(scheme, "http", "https") {
			return fmt.Errorf("Talk backend URL must be http or https, got %q", plan.TalkBackendURL)
		}
	}
	if plan.PublicMode == devStackPublicLANHTTP && plan.RecordingBackend == devStackRecordingInstalledExApp && plan.TalkBackendURL == "" {
		return errors.New("lan-http installed-ExApp recording requires --talk-backend-url / CASSINI_TALK_BACKEND_URL")
	}
	if plan.ServiceMode == devStackServiceFullRemote && plan.PublicMode != devStackPublicRemoteHTTP {
		return fmt.Errorf("service mode %q requires --public-mode %s", devStackServiceFullRemote, devStackPublicRemoteHTTP)
	}
	if plan.RecordingBackend == devStackRecordingInstalledExApp && plan.ZirmetoMode != devStackZirmetoInstalledExApp {
		return errors.New("recording backend installed-exapp requires --zirmeto installed-exapp")
	}
	if (plan.RecordingBackend == devStackRecordingDirectOperator || plan.RecordingBackend == devStackRecordingInstalledExApp) && (plan.ServiceMode == devStackServiceCore || plan.ServiceMode == devStackServiceAppAPI) {
		return fmt.Errorf("recording backend %s requires service mode full, full-remote, or legacy-default", plan.RecordingBackend)
	}
	if plan.ZirmetoMode == devStackZirmetoInstalledExApp && plan.ServiceMode == devStackServiceCore {
		return errors.New("--zirmeto installed-exapp requires service mode appapi, full, full-remote, or legacy-default")
	}
	if plan.ZirmetoMode == devStackZirmetoNone && plan.ExAppImageMode == devStackImageBuild {
		return errors.New("--build / ExApp image mode build requires --zirmeto installed-exapp")
	}
	if plan.OperatorSeedDir != "" && plan.ZirmetoMode != devStackZirmetoInstalledExApp {
		return errors.New("--seed-operator requires --zirmeto installed-exapp")
	}
	if plan.PublishedSeedDir != "" && plan.ZirmetoMode != devStackZirmetoInstalledExApp {
		return errors.New("--seed-published requires --zirmeto installed-exapp")
	}
	if plan.PublishedSeedDir != "" && plan.SkipStorageScaffold {
		return errors.New("--seed-published requires the recordings owner account")
	}
	if plan.StorageMode != "" && plan.ZirmetoMode != devStackZirmetoInstalledExApp {
		return errors.New("--storage-mode requires --zirmeto installed-exapp")
	}
	if plan.OperatorSeedDir != "" && plan.ExistingResourceMode == devStackExistingResume {
		return errors.New("--seed-operator cannot be combined with --resume: it only copies into a fresh ExApp volume")
	}
	return nil
}

func oneOf(value string, allowed ...string) bool {
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}

func devStackURLHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	return u.Hostname(), true
}

func devStackURLScheme(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Scheme), true
}

func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(host), "[]")
	if h == "localhost" || h == "::1" || h == "127.0.0.1" {
		return true
	}
	if strings.HasPrefix(h, "127.") {
		return true
	}
	return false
}

func boolEnv(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (plan devStackPlan) env() []string {
	// Remote inputs are always emitted, even when empty: the resolved plan is
	// the single source of truth for child scripts, and an empty assignment
	// masks ambient shell values (harness common.sh treats empty as unset).
	env := []string{
		"CASSINI_HARNESS_PUBLIC_MODE=" + plan.PublicMode,
		"CASSINI_HARNESS_SERVICE_MODE=" + plan.ServiceMode,
		"CASSINI_HARNESS_CASSINI_MODE=" + plan.ZirmetoMode,
		"CASSINI_HARNESS_RECORDING_BACKEND=" + plan.RecordingBackend,
		"CASSINI_HARNESS_EXAPP_IMAGE_MODE=" + plan.ExAppImageMode,
		"CASSINI_HARNESS_PATCH_MODE=" + plan.PatchMode,
		"CASSINI_HARNESS_EXISTING=" + plan.ExistingResourceMode,
		"CASSINI_HARNESS_SKIP_STORAGE_SCAFFOLD=" + boolEnv(plan.SkipStorageScaffold),
		"CASSINI_HARNESS_STORAGE_MODE=" + plan.StorageMode,
		"SPREED_PROFILE=" + plan.SpreedProfile,
		"CASSINI_HARNESS_PUBLIC_URL=" + plan.PublicURL,
		"CASSINI_HARNESS_PUBLIC_HOST=" + plan.PublicHost,
		"CASSINI_HARNESS_MEDIA_HOST=" + plan.MediaHost,
		"CASSINI_HARNESS_SIGNALING_PUBLIC_URL=" + plan.SignalingPublicURL,
		"CASSINI_TALK_BACKEND_URL=" + plan.TalkBackendURL,
		"CASSINI_HARNESS_SEED_PUBLISHED_DIR=" + plan.PublishedSeedDir,
		"CASSINI_HARNESS_SEED_OPERATOR_DIR=" + plan.OperatorSeedDir,
	}
	return env
}

// resolveDevStackPublishedSeedDir checks every catalog entry before startup so
// a malformed pull never gets as far as creating a container or volume.
func resolveDevStackPublishedSeedDir(value string) (string, error) {
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("--seed-published %q: %w", value, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("--seed-published %q: %w", value, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--seed-published %q is not a directory", value)
	}
	catalogPath := filepath.Join(absolute, "catalog.json")
	catalogInfo, err := os.Lstat(catalogPath)
	if err != nil || !catalogInfo.Mode().IsRegular() {
		return "", fmt.Errorf("--seed-published %q has no regular catalog.json", value)
	}
	raw, err := os.ReadFile(catalogPath)
	if err != nil {
		return "", fmt.Errorf("--seed-published %q: read catalog.json: %w", value, err)
	}
	if len(raw) > maxCatalogBytes {
		return "", fmt.Errorf("--seed-published %q catalog.json exceeds %d bytes", value, maxCatalogBytes)
	}
	var catalog meetingsCatalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return "", fmt.Errorf("--seed-published %q has invalid catalog.json: %w", value, err)
	}
	if catalog.Version != meetingsCatalogVersion || len(catalog.Meetings) == 0 {
		return "", fmt.Errorf("--seed-published %q catalog.json must be %s with at least one meeting", value, meetingsCatalogVersion)
	}
	seen := make(map[string]bool, len(catalog.Meetings))
	seenIDs := make(map[string]bool, len(catalog.Meetings))
	if info, err := os.Lstat(filepath.Join(absolute, "meetings")); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("seed meetings must be a real directory")
	}
	for index, item := range catalog.Meetings {
		var entry meetingsCatalogEntry
		if err := json.Unmarshal(item, &entry); err != nil {
			return "", fmt.Errorf("--seed-published %q catalog meeting %d is invalid: %w", value, index, err)
		}
		if strings.TrimSpace(entry.ID) == "" || seenIDs[entry.ID] {
			return "", fmt.Errorf("seed contains missing or duplicate meeting ID %q", entry.ID)
		}
		seenIDs[entry.ID] = true
		rel, err := packRelativeAsset(entry.AudioPath)
		if err != nil || entry.AudioPath != "./"+rel || !strings.HasPrefix(rel, "meetings/") || strings.Count(rel, "/") != 1 || !validPublishedSeedAssetName(filepath.Base(rel)) {
			return "", fmt.Errorf("--seed-published %q catalog meeting %d has invalid audioPath %q", value, index, entry.AudioPath)
		}
		if seen[rel] {
			return "", fmt.Errorf("--seed-published %q catalog names %s more than once", value, rel)
		}
		seen[rel] = true
		assetInfo, err := os.Lstat(filepath.Join(absolute, filepath.FromSlash(rel)))
		if err != nil || !assetInfo.Mode().IsRegular() || assetInfo.Size() == 0 {
			return "", fmt.Errorf("--seed-published %q catalog meeting %d has no non-empty regular asset %s", value, index, rel)
		}
	}
	if err := validateSeedManifest(absolute, catalog); err != nil {
		return "", err
	}
	return absolute, nil
}

func validPublishedSeedAssetName(name string) bool {
	if name == "" || name == "." || name == ".." || filepath.Ext(name) != ".opus" {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// resolveDevStackOperatorSeedDir checks the AppAPI volume root before startup.
func resolveDevStackOperatorSeedDir(value string) (string, error) {
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("--seed-operator %q: %w", value, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("--seed-operator %q: %w", value, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--seed-operator %q is not a directory", value)
	}
	jobs, err := os.Stat(filepath.Join(absolute, "operator", "jobs"))
	if err != nil || !jobs.IsDir() {
		return "", fmt.Errorf("--seed-operator %q is not an operator-volume seed: expected operator/jobs/ beneath the volume root", value)
	}
	db, err := os.Lstat(filepath.Join(absolute, "operator", "jobs.sqlite3"))
	if err != nil || !db.Mode().IsRegular() || db.Size() == 0 {
		return "", fmt.Errorf("--seed-operator %q is not an operator-volume seed: expected non-empty operator/jobs.sqlite3", value)
	}
	return absolute, nil
}

func printDevStackPlan(w io.Writer, plan devStackPlan) {
	fmt.Fprintf(w, "command: %s\n", plan.Command)
	fmt.Fprintln(w, "public:")
	fmt.Fprintf(w, "  mode: %s\n", plan.PublicMode)
	fmt.Fprintf(w, "  url: %s\n", yamlValueOrNull(plan.PublicURL))
	fmt.Fprintf(w, "  host: %s\n", yamlValueOrNull(plan.PublicHost))
	fmt.Fprintf(w, "  media_host: %s\n", yamlValueOrNull(plan.MediaHost))
	fmt.Fprintf(w, "  signaling_url: %s\n", yamlValueOrNull(plan.SignalingPublicURL))
	fmt.Fprintf(w, "  remote_config_requested: %t\n", plan.RemoteConfigRequested)
	fmt.Fprintln(w, "services:")
	fmt.Fprintf(w, "  mode: %s\n", plan.ServiceMode)
	fmt.Fprintf(w, "  spreed_profile: %s\n", plan.SpreedProfile)
	fmt.Fprintln(w, "zirmeto:")
	fmt.Fprintf(w, "  mode: %s\n", plan.ZirmetoMode)
	fmt.Fprintf(w, "  exapp_image_mode: %s\n", plan.ExAppImageMode)
	fmt.Fprintln(w, "recording:")
	fmt.Fprintf(w, "  backend: %s\n", plan.RecordingBackend)
	fmt.Fprintf(w, "  talk_backend_url: %s\n", yamlValueOrNull(plan.TalkBackendURL))
	fmt.Fprintln(w, "patch:")
	fmt.Fprintf(w, "  mode: %s\n", plan.PatchMode)
	fmt.Fprintln(w, "storage:")
	fmt.Fprintf(w, "  mode: %s\n", yamlValueOrNull(plan.StorageMode))
	fmt.Fprintf(w, "  skip_scaffold: %t\n", plan.SkipStorageScaffold)
	fmt.Fprintln(w, "seed:")
	fmt.Fprintf(w, "  published_pack: %s\n", yamlValueOrNull(plan.PublishedSeedDir))
	fmt.Fprintf(w, "  operator_volume: %s\n", yamlValueOrNull(plan.OperatorSeedDir))
	fmt.Fprintln(w, "lifecycle:")
	fmt.Fprintf(w, "  existing_resources: %s\n", plan.ExistingResourceMode)
	fmt.Fprintf(w, "  down_suspend: %t\n", plan.DownSuspend)
	fmt.Fprintf(w, "  down_volumes: %t\n", plan.DownVolumes)
	fmt.Fprintf(w, "  down_full: %t\n", plan.DownFull)
	if len(plan.ValidationWarnings) == 0 {
		fmt.Fprintln(w, "validation: ok")
		return
	}
	fmt.Fprintln(w, "validation:")
	fmt.Fprintln(w, "  warnings:")
	for _, warning := range plan.ValidationWarnings {
		fmt.Fprintf(w, "    - %s\n", warning)
	}
}

func yamlValueOrNull(value string) string {
	if value == "" {
		return "null"
	}
	return value
}
