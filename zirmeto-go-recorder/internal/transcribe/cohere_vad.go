package transcribe

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

const (
	cohereVADFrameSize     = 512
	cohereVADContextSize   = 64
	cohereVADPrerollFrames = 5120 / cohereVADFrameSize // 10 frames = 320 ms
	cohereVADMaxSeconds    = 15
	cohereVADMaxSamples    = cohereVADMaxSeconds * CohereSampleRate // 240000
	cohereVADQuietSilence  = 9600                                   // 600 ms
	cohereVADQuietPause    = 2048                                   // 128 ms
)

var (
	cohereORTOnce sync.Once
	cohereORTErr  error
)

func initCohereORT() error {
	cohereORTOnce.Do(func() {
		if os.Getenv("ORT_DISABLE_TELEMETRY") == "" {
			_ = os.Setenv("ORT_DISABLE_TELEMETRY", "1")
		}
		if ort.IsInitialized() {
			return
		}
		libPath := "libonnxruntime.so"
		if dir := os.Getenv("CASSINI_LIB_DIR"); dir != "" {
			libPath = filepath.Join(dir, "libonnxruntime.so")
		}
		ort.SetSharedLibraryPath(libPath)
		if err := ort.InitializeEnvironment(ort.WithLogLevelError()); err != nil {
			cohereORTErr = fmt.Errorf("initialize onnxruntime for Silero VAD: %w", err)
		}
	})
	return cohereORTErr
}

// cohereVADDetector produces per-512-sample-frame speech probabilities.
type cohereVADDetector interface {
	Probability(frame []float32) (float32, error)
	Reset()
	Close()
}

// SileroSpeechDetector implements GNOME's exact SpeechDetector:
// WebRTC APM 100 Hz high-pass filter (binary64, for Silero only) followed by
// Silero VAD v6.3 (64-sample recurrent context + 512-sample frame, 1 thread).
type SileroSpeechDetector struct {
	session *ort.DynamicAdvancedSession
	x1, x2  float64
	y1, y2  float64
	state   []float32 // [2, 1, 128] = 256
	context []float32 // [64]
	srData  []int64
	inBuf   []float32 // [576]
}

// NewSileroSpeechDetector verifies the pinned Silero VAD v6.3 SHA-256 and
// creates a single-threaded CPU ONNX Runtime session.
func NewSileroSpeechDetector(vadModelPath string) (*SileroSpeechDetector, error) {
	digest, err := fileSHA256(vadModelPath)
	if err != nil {
		return nil, fmt.Errorf("hash Silero VAD model: %w", err)
	}
	if digest != CohereSileroVADSHA256 {
		return nil, fmt.Errorf("Silero VAD model hash mismatch: got %s, want %s", digest, CohereSileroVADSHA256)
	}
	if err := initCohereORT(); err != nil {
		return nil, err
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, fmt.Errorf("create Silero VAD session options: %w", err)
	}
	defer opts.Destroy()
	if err := opts.SetIntraOpNumThreads(1); err != nil {
		return nil, fmt.Errorf("set Silero VAD intra-op threads: %w", err)
	}
	if err := opts.SetInterOpNumThreads(1); err != nil {
		return nil, fmt.Errorf("set Silero VAD inter-op threads: %w", err)
	}

	session, err := ort.NewDynamicAdvancedSession(
		vadModelPath,
		[]string{"input", "state", "sr"},
		[]string{"output", "stateN"},
		opts,
	)
	if err != nil {
		return nil, fmt.Errorf("create Silero VAD session: %w", err)
	}
	d := &SileroSpeechDetector{
		session: session,
		state:   make([]float32, 2*1*128),
		context: make([]float32, cohereVADContextSize),
		srData:  []int64{CohereSampleRate},
		inBuf:   make([]float32, cohereVADContextSize+cohereVADFrameSize),
	}
	d.Reset()
	return d, nil
}

// Reset clears high-pass filter, recurrent state, and 64-sample context.
func (d *SileroSpeechDetector) Reset() {
	d.x1, d.x2, d.y1, d.y2 = 0, 0, 0, 0
	clear(d.state)
	clear(d.context)
}

// Close releases the ONNX Runtime session.
func (d *SileroSpeechDetector) Close() {
	if d.session != nil {
		_ = d.session.Destroy()
		d.session = nil
	}
}

// Probability applies the WebRTC APM 100 Hz high-pass filter (for Silero only)
// and returns the speech probability for one 512-sample frame.
func (d *SileroSpeechDetector) Probability(frame []float32) (float32, error) {
	if len(frame) != cohereVADFrameSize {
		return 0, fmt.Errorf("expected %d samples for Silero VAD frame, got %d", cohereVADFrameSize, len(frame))
	}
	copy(d.inBuf[:cohereVADContextSize], d.context)
	x1, x2, y1, y2 := d.x1, d.x2, d.y1, d.y2
	filtered := d.inBuf[cohereVADContextSize:]
	for i, v := range frame {
		x := float64(v)
		// D26.1: WebRTC APM capture high-pass; exact binary64 operation order.
		y := 0.9726138984998437*x +
			-1.9452277969996874*x1 +
			0.9726138984998437*x2 -
			-1.9444776577670935*y1 -
			0.9459779362322813*y2
		if y > -1e-25 && y < 1e-25 {
			y = 0.0
		}
		x2, x1, y2, y1 = x1, x, y1, y
		filtered[i] = float32(y)
	}
	d.x1, d.x2, d.y1, d.y2 = x1, x2, y1, y2

	inTensor, err := ort.NewTensor(ort.NewShape(1, int64(len(d.inBuf))), d.inBuf)
	if err != nil {
		return 0, err
	}
	defer inTensor.Destroy()

	stateTensor, err := ort.NewTensor(ort.NewShape(2, 1, 128), d.state)
	if err != nil {
		return 0, err
	}
	defer stateTensor.Destroy()

	srTensor, err := ort.NewTensor(ort.NewShape(1), d.srData)
	if err != nil {
		return 0, err
	}
	defer srTensor.Destroy()

	outData := make([]float32, 1)
	outTensor, err := ort.NewTensor(ort.NewShape(1, 1), outData)
	if err != nil {
		return 0, err
	}
	defer outTensor.Destroy()

	nextStateData := make([]float32, len(d.state))
	nextStateTensor, err := ort.NewTensor(ort.NewShape(2, 1, 128), nextStateData)
	if err != nil {
		return 0, err
	}
	defer nextStateTensor.Destroy()

	if err := d.session.Run(
		[]ort.Value{inTensor, stateTensor, srTensor},
		[]ort.Value{outTensor, nextStateTensor},
	); err != nil {
		return 0, fmt.Errorf("run Silero VAD: %w", err)
	}

	copy(d.state, nextStateData)
	copy(d.context, d.inBuf[len(d.inBuf)-cohereVADContextSize:])
	return outData[0], nil
}

// DetectSpeechGateSpans runs the deterministic Stage 2.3 SpeechGate state
// machine over per-512-sample-frame Silero probabilities and returns half-open
// [StartSample, EndSample) speech spans.
func DetectSpeechGateSpans(probs []float32, tailSamples int, maxSeconds int) []SpeechSpan {
	if maxSeconds <= 0 {
		maxSeconds = cohereVADMaxSeconds
	}
	maxSamples := int64(maxSeconds) * CohereSampleRate

	var (
		spans        []SpeechSpan
		preFrames    int
		votes        [3]bool
		voteCount    int
		active       bool
		quiet        int
		duration     int64
		cursor       int64
		segmentStart int64
	)

	for _, prob := range probs {
		cursor += cohereVADFrameSize
		threshold := float32(0.5)
		if active {
			threshold = 0.35
		}
		voiced := prob >= threshold
		if !active {
			if preFrames < cohereVADPrerollFrames {
				preFrames++
			}
			if voteCount < 3 {
				votes[voteCount] = voiced
				voteCount++
			} else {
				votes[0], votes[1], votes[2] = votes[1], votes[2], voiced
			}
			voicedVotes := 0
			for i := 0; i < voteCount; i++ {
				if votes[i] {
					voicedVotes++
				}
			}
			if voicedVotes < 2 {
				continue
			}
			active = true
			duration = int64(preFrames * cohereVADFrameSize)
			segmentStart = cursor - duration
			preFrames = 0
			voteCount = 0
		} else {
			duration += cohereVADFrameSize
		}

		if voiced {
			quiet = 0
		} else {
			quiet++
		}
		quietSamples := quiet * cohereVADFrameSize
		reason := ""
		if quietSamples >= cohereVADQuietSilence {
			reason = "silence"
		} else if duration >= maxSamples-CohereSampleRate && quietSamples >= cohereVADQuietPause {
			reason = "durationPause"
		} else if duration >= maxSamples {
			reason = "durationLimit"
		}
		if reason != "" {
			spans = append(spans, SpeechSpan{
				StartSample: segmentStart,
				EndSample:   segmentStart + duration,
				Reason:      reason,
			})
			active = false
			quiet = 0
			duration = 0
		}
	}

	if active {
		spans = append(spans, SpeechSpan{
			StartSample: segmentStart,
			EndSample:   segmentStart + duration + int64(tailSamples),
			Reason:      "flush",
		})
	}
	return spans
}

// DetectCohereSpans runs GNOME's SpeechGate over one track's canonical 16 kHz
// mono float32 PCM and returns half-open [StartSample, EndSample) speech spans.
// Detector state is reset before and after the track.
func DetectCohereSpans(detector cohereVADDetector, samples []float32) ([]SpeechSpan, error) {
	detector.Reset()
	defer detector.Reset()

	wholeFrames := len(samples) / cohereVADFrameSize
	probs := make([]float32, 0, wholeFrames)
	for off := 0; off+cohereVADFrameSize <= len(samples); off += cohereVADFrameSize {
		prob, err := detector.Probability(samples[off : off+cohereVADFrameSize])
		if err != nil {
			return nil, err
		}
		probs = append(probs, prob)
	}
	tailSamples := len(samples) - wholeFrames*cohereVADFrameSize
	return DetectSpeechGateSpans(probs, tailSamples, cohereVADMaxSeconds), nil
}
