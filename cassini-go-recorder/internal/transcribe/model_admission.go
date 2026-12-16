package transcribe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// LockModelRuntime takes the model store's inference lock for work that runs
// a model outside this package, such as `cassini speakers diarize`: the same
// lock builds and model probes take, so two inferences never overlap.
func LockModelRuntime(ctx context.Context, root string) (func(), error) {
	return lockModelRuntime(ctx, root)
}

type inferenceLockBusyKey struct{}

// WithInferenceLockBusy returns a context whose inference-lock acquisitions
// call busy each time they find the lock held and have to wait. Tests use it to
// observe that a caller was refused the lock instead of sleeping.
func WithInferenceLockBusy(ctx context.Context, busy func()) context.Context {
	return context.WithValue(ctx, inferenceLockBusyKey{}, busy)
}

// The file lock also serializes terminal imports/probes with operator builds.
// Downloading and audio-only processing never take this inference lock.
func lockModelRuntime(ctx context.Context, root string) (func(), error) {
	return acquireModelRuntime(ctx, root, true)
}

// TryLockModelRuntime shares the ASR lock. A nil release function with no
// error means another inference owns it or is waiting, and search should use FTS.
func TryLockModelRuntime(ctx context.Context, root string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return acquireModelRuntime(ctx, root, false)
}

func acquireModelRuntime(ctx context.Context, root string, wait bool) (func(), error) {
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	// All waiting builds can hold shared admission while polling the runtime.
	// Search needs exclusive admission only until it has claimed one batch.
	// Closing either descriptor (including on process exit) releases its flock.
	mode := syscall.LOCK_EX
	if wait {
		mode = syscall.LOCK_SH
	}
	admitted, err := lockRuntimeFile(ctx, filepath.Join(root, ".inference.pending"), mode, wait)
	if err != nil || admitted == nil {
		return nil, err
	}
	defer admitted()
	return lockRuntimeFile(ctx, filepath.Join(root, ".inference.lock"), syscall.LOCK_EX, wait)
}

func lockRuntimeFile(ctx context.Context, path string, mode int, wait bool) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			f.Close()
			return nil, err
		}
		if !wait {
			f.Close()
			return nil, nil
		}
		if busy, ok := ctx.Value(inferenceLockBusyKey{}).(func()); ok {
			busy()
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func probeMemoryFloor(model ModelID, device string) int {
	if device == "cuda" {
		return 6144
	}
	if mb := knownModels[model].ProbeMemoryMB; mb > 0 {
		return mb
	}
	switch model {
	case "nemotron-3-diarization-int8":
		return 1024
	case "nemotron-3-diarization":
		return 1536
	case "embeddinggemma-2-text-int8":
		// Topic suggestions: a measured peak RSS of 0.58 GB embedding
		// batches of texts near the 512-token cap, 0.31 GB for the probe.
		return 1536
	default:
		return 4608
	}
}

// ErrRuntimeCheckDeferred marks a runtime check refused for lack of RAM or VRAM.
// Waiting can clear it, so `cassini models` exits 75 (EX_TEMPFAIL) and the
// operator defers rather than giving up on transcription.
var ErrRuntimeCheckDeferred = errors.New("runtime check deferred")

// AdmitModelProbe is admitModelProbe for runtime checks that live outside
// this package, such as the embedding model's in internal/topics.
func AdmitModelProbe(ctx context.Context, model, device string) error {
	return admitModelProbe(ctx, ModelID(model), device)
}

// A local import is allowed to publish verified bytes on a small host, but must
// not mark them ready by starting a native probe without enough memory.
func admitModelProbe(ctx context.Context, model ModelID, device string) error {
	free := AvailableModelMemoryMB()
	floor := probeMemoryFloor(model, device)
	if free < floor {
		return fmt.Errorf("%w: model installed but runtime check needs %d MiB available RAM; have %d MiB; retry models probe when memory is available", ErrRuntimeCheckDeferred, floor, free)
	}
	if device == "cuda" {
		if os.Getenv("CASSINI_STT_CUDA_CAPABLE") != "1" {
			return fmt.Errorf("runtime check requires a CUDA-capable Cassini image (CASSINI_STT_CUDA_CAPABLE=1)")
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(probeCtx, "nvidia-smi", "--query-gpu=memory.free", "--format=csv,noheader,nounits").Output()
		if err != nil {
			return fmt.Errorf("cannot check CUDA free memory: %w", err)
		}
		// Sherpa uses the first visible GPU. CUDA_VISIBLE_DEVICES is honored by the
		// operator's admission too; conservatively require every listed GPU to fit.
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			n, e := strconv.Atoi(strings.TrimSpace(line))
			if e != nil || n < 5500 {
				return fmt.Errorf("%w: runtime check requires at least 5500 MiB free GPU memory", ErrRuntimeCheckDeferred)
			}
		}
	}
	return nil
}

// AvailableModelMemoryMB accounts for both host and cgroup pressure.
func AvailableModelMemoryMB() int {
	free := availableMemMB()
	limit, okL := readIntFile("/sys/fs/cgroup/memory.max")
	used, okU := readIntFile("/sys/fs/cgroup/memory.current")
	if okL && okU && limit > 0 {
		// Credit only clean inactive file cache, as the operator governor does.
		stat, _ := os.ReadFile("/sys/fs/cgroup/memory.stat")
		fields := map[string]int{}
		for _, line := range strings.Split(string(stat), "\n") {
			pair := strings.Fields(line)
			if len(pair) == 2 {
				fields[pair[0]], _ = strconv.Atoi(pair[1])
			}
		}
		clean := fields["inactive_file"]
		for _, key := range []string{"file_dirty", "file_writeback", "shmem"} {
			n, ok := fields[key]
			if !ok || n >= clean {
				clean = 0
				break
			}
			clean -= n
		}
		if clean > used {
			clean = used
		}
		cgFree := max(0, (limit-used+clean)/(1024*1024))
		if free <= 0 || cgFree < free {
			free = cgFree
		}
	}
	return free
}

// ModelRuntimePending lets background inference yield to a waiting build.
func ModelRuntimePending(ctx context.Context, root string) bool {
	release, err := lockRuntimeFile(ctx, filepath.Join(root, ".inference.pending"), syscall.LOCK_EX, false)
	if err != nil || release == nil {
		return true
	}
	release()
	return false
}
