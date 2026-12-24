package transcribe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func parityVectorDir() string {
	return filepath.Join("testdata", "transcription-parity")
}

type parityWordItem struct {
	StartMS int64  `json:"startMs"`
	EndMS   int64  `json:"endMs"`
	Text    string `json:"text"`
	Speaker string `json:"speaker"`
}

type parityTurnSummary struct {
	Speaker   string `json:"speaker"`
	StartMS   int64  `json:"startMs"`
	EndMS     int64  `json:"endMs"`
	WordCount int    `json:"wordCount"`
	Text      string `json:"text"`
}

type parityStageTrace struct {
	PCM                []float64        `json:"pcm"`
	VADSpans           []SpeechSpan     `json:"vadSpans"`
	RawWords           []RawCohereWord  `json:"rawWords"`
	PlacedWords        []parityWordItem `json:"placedWords"`
	Language           string           `json:"language"`
	FormattedWords     []parityWordItem `json:"formattedWords"`
	RecognitionProfile string           `json:"recognitionProfile"`
}

type parityStageDiffResult struct {
	Status              string   `json:"status"`
	FirstDivergentStage *string  `json:"firstDivergentStage"`
	Detail              *string  `json:"detail"`
	Warnings            []string `json:"warnings"`
}

func diffTranscriptionStages(refRun, candRun parityStageTrace, crossArch bool) parityStageDiffResult {
	const (
		pcmTol          = 1e-6
		crossArchRawTol = 10
	)
	warnings := []string{}
	diverge := func(stage, detail string) parityStageDiffResult {
		return parityStageDiffResult{
			Status:              "diverged",
			FirstDivergentStage: &stage,
			Detail:              &detail,
			Warnings:            warnings,
		}
	}

	if len(refRun.PCM) != len(candRun.PCM) {
		return diverge("pcm", fmt.Sprintf("PCM length mismatch: %d != %d", len(refRun.PCM), len(candRun.PCM)))
	}
	for i := range refRun.PCM {
		if diff := math.Abs(refRun.PCM[i] - candRun.PCM[i]); diff > pcmTol {
			return diverge("pcm", fmt.Sprintf("PCM sample[%d] diff %.9g > %g", i, diff, pcmTol))
		}
	}

	if len(refRun.VADSpans) != len(candRun.VADSpans) {
		return diverge("vad", fmt.Sprintf("VAD span count mismatch: %d != %d", len(refRun.VADSpans), len(candRun.VADSpans)))
	}
	for i := range refRun.VADSpans {
		rs, cs := refRun.VADSpans[i], candRun.VADSpans[i]
		if rs == cs {
			continue
		}
		if crossArch && rs.Reason == cs.Reason &&
			absMSDifference(rs.StartSample, cs.StartSample) <= cohereVADFrameSize &&
			absMSDifference(rs.EndSample, cs.EndSample) <= cohereVADFrameSize {
			warnings = append(warnings, fmt.Sprintf("vad[%d]: cross-arch 1-frame shift", i))
			continue
		}
		return diverge("vad", fmt.Sprintf("VAD span[%d] mismatch: %+v != %+v", i, rs, cs))
	}

	if len(refRun.RawWords) != len(candRun.RawWords) {
		return diverge("rawDecode", fmt.Sprintf("Raw word count mismatch: %d != %d", len(refRun.RawWords), len(candRun.RawWords)))
	}
	for i := range refRun.RawWords {
		rw, cw := refRun.RawWords[i], candRun.RawWords[i]
		if rw.Text != cw.Text {
			return diverge("rawDecode", fmt.Sprintf("Raw word[%d] text mismatch: %q != %q", i, rw.Text, cw.Text))
		}
		sd := absMSDifference(rw.StartMS, cw.StartMS)
		ed := absMSDifference(rw.EndMS, cw.EndMS)
		if sd == 0 && ed == 0 {
			continue
		}
		if crossArch && sd <= crossArchRawTol && ed <= crossArchRawTol {
			warnings = append(warnings, fmt.Sprintf("rawDecode[%d]: cross-arch timestamp delta (%dms, %dms)", i, sd, ed))
			continue
		}
		return diverge("rawDecode", fmt.Sprintf("Raw word[%d] timing mismatch: %+v != %+v", i, rw, cw))
	}

	if !reflect.DeepEqual(refRun.PlacedWords, candRun.PlacedWords) {
		return diverge("placement", "Placed words mismatch")
	}
	if refRun.Language != candRun.Language {
		return diverge("label", fmt.Sprintf("Language mismatch: %q != %q", refRun.Language, candRun.Language))
	}
	if refRun.RecognitionProfile != candRun.RecognitionProfile || !reflect.DeepEqual(refRun.FormattedWords, candRun.FormattedWords) {
		return diverge("formatting", "Formatted transcript or recognitionProfile mismatch")
	}
	return parityStageDiffResult{Status: "ok", Warnings: warnings}
}

func TestTranscriptionParityVectorManifestAndPin(t *testing.T) {
	dir := parityVectorDir()

	pinRaw, err := os.ReadFile(filepath.Join(dir, "PIN.txt"))
	if err != nil {
		t.Fatalf("read PIN.txt: %v", err)
	}
	pinText := string(pinRaw)
	if !strings.Contains(pinText, "source_repo=https://github.com/codemyriad/cassini-ux") {
		t.Fatalf("PIN.txt must pin codemyriad/cassini-ux, got:\n%s", pinText)
	}
	if !strings.Contains(pinText, "source_path=vectors/transcription-parity") {
		t.Fatalf("PIN.txt missing source_path=vectors/transcription-parity, got:\n%s", pinText)
	}
	// whistle-policy-vectors.json is hash-verified below as part of SHA256SUMS,
	// and is explicitly N/A for gocassini (server ships Parakeet & Cohere only).
	if !strings.Contains(pinText, "whistle-policy-vectors.json") {
		t.Fatalf("PIN.txt must document whistle-policy-vectors.json as N/A for server")
	}

	sumsRaw, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatalf("read SHA256SUMS: %v", err)
	}
	checked := 0
	for _, line := range strings.Split(string(sumsRaw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("malformed SHA256SUMS line: %q", line)
		}
		wantHash, relPath := fields[0], fields[1]
		body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath)))
		if err != nil {
			t.Fatalf("read vendored vector %s: %v", relPath, err)
		}
		sum := sha256.Sum256(body)
		if got := hex.EncodeToString(sum[:]); got != wantHash {
			t.Fatalf("SHA-256 mismatch for %s: got %s, want %s", relPath, got, wantHash)
		}
		checked++
	}
	if checked < 8 {
		t.Fatalf("expected at least 8 verified entries in SHA256SUMS, got %d", checked)
	}
}

func TestTranscriptionParityVADAndSilenceVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(parityVectorDir(), "vad-and-silence-vectors.json"))
	if err != nil {
		t.Fatalf("read vad-and-silence-vectors.json: %v", err)
	}
	var doc struct {
		Schema          string `json:"schema"`
		SpeechGateCases []struct {
			ID          string `json:"id"`
			MaxSeconds  int    `json:"maxSeconds"`
			TailSamples int    `json:"tailSamples"`
			ProbRuns    []struct {
				Prob  float32 `json:"prob"`
				Count int     `json:"count"`
			} `json:"probRuns"`
			Expected []struct {
				StartSample int64  `json:"startSample"`
				EndSample   int64  `json:"endSample"`
				Reason      string `json:"reason"`
			} `json:"expected"`
		} `json:"speechGateCases"`
		SilentTrackD56Cases []struct {
			ID    string `json:"id"`
			Spans []struct {
				Rate      int `json:"rate"`
				Channels  int `json:"channels"`
				FrameRuns []struct {
					SampleFrame []float64 `json:"sampleFrame"`
					Frames      int       `json:"frames"`
				} `json:"frameRuns"`
				TrailingSampleFrames int       `json:"trailingSampleFrames"`
				TrailingSampleFrame  []float64 `json:"trailingSampleFrame"`
			} `json:"spans"`
			ExpectedSilent bool `json:"expectedSilent"`
		} `json:"silentTrackD56Cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal vad-and-silence-vectors.json: %v", err)
	}

	for _, tc := range doc.SpeechGateCases {
		t.Run("speechGate/"+tc.ID, func(t *testing.T) {
			var probs []float32
			for _, run := range tc.ProbRuns {
				for i := 0; i < run.Count; i++ {
					probs = append(probs, run.Prob)
				}
			}
			got := DetectSpeechGateSpans(probs, tc.TailSamples, tc.MaxSeconds)
			want := make([]SpeechSpan, len(tc.Expected))
			for i, e := range tc.Expected {
				want[i] = SpeechSpan{
					StartSample: e.StartSample,
					EndSample:   e.EndSample,
					Reason:      e.Reason,
				}
			}
			if len(got) == 0 && len(want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}

	for _, tc := range doc.SilentTrackD56Cases {
		t.Run("d56/"+tc.ID, func(t *testing.T) {
			spans := make([]D56TrackSpan, len(tc.Spans))
			for i, s := range tc.Spans {
				frameSamples, err := D56FrameSamples(s.Rate)
				if err != nil {
					t.Fatalf("D56FrameSamples(%d): %v", s.Rate, err)
				}
				var samples []float64
				for _, run := range s.FrameRuns {
					for f := 0; f < run.Frames; f++ {
						for k := 0; k < frameSamples; k++ {
							samples = append(samples, run.SampleFrame...)
						}
					}
				}
				for k := 0; k < s.TrailingSampleFrames; k++ {
					samples = append(samples, s.TrailingSampleFrame...)
				}
				spans[i] = D56TrackSpan{
					Rate:     s.Rate,
					Channels: s.Channels,
					Samples:  samples,
				}
			}
			got, err := IsTrackSilentD56(spans, D56MinFrames)
			if err != nil {
				t.Fatalf("IsTrackSilentD56: %v", err)
			}
			if got != tc.ExpectedSilent {
				t.Fatalf("IsTrackSilentD56 = %v, want %v", got, tc.ExpectedSilent)
			}
		})
	}
}

func TestD56SilentTrackExcludedInBuildPipeline(t *testing.T) {
	requireFFMediaTools(t)
	stubModelEnsurers(t)

	// 1. All-silent 0.5 s track (< 32 complete 32 ms frames): recognizer MUST NOT
	//    be called (neither per-track nor merged fallback), 0 words emitted, and
	//    manifest.json records recordingDetails.writingDown.silentTracks.
	t.Run("all-tracks-silent-skips-recognition-and-fallback", func(t *testing.T) {
		dir := t.TempDir()
		mkvPath := filepath.Join(dir, "short-silent.mkv")
		if err := runMediaCommand("ffmpeg",
			"-y", "-v", "error",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5",
			"-metadata:s:a:0", "participant_id=user-short",
			"-metadata:s:a:0", "participant_name=Short User",
			"-c:a", "libopus",
			mkvPath,
		); err != nil {
			t.Fatalf("create 0.5s mkv: %v", err)
		}

		var calls int
		backendID := "d56-all-silent-stub"
		if err := RegisterRecognizerBackend(backendID, func(ModelPaths, string, string, int, *DecoderConfig) (SpeechRecognizer, error) {
			return &countingStubRecognizer{
				onTranscribe: func() []Word {
					calls++
					return []Word{{Text: "ghost", StartMS: 100, EndMS: 300}}
				},
			}, nil
		}); err != nil {
			t.Fatalf("register backend: %v", err)
		}
		t.Cleanup(func() {
			backendMu.Lock()
			delete(backendRegistry, backendID)
			backendMu.Unlock()
		})

		outDir := filepath.Join(dir, "out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		var logBuf bytes.Buffer
		if err := BuildMeetingArtifact(context.Background(), mkvPath, outDir, BuildConfig{
			TranscriptionMode: "on",
			ModelID:           ModelParakeetUltraInt8,
			Backend:           backendID,
			Device:            "cpu",
			NumThreads:        1,
		}, &logBuf); err != nil {
			t.Fatalf("BuildMeetingArtifact: %v\n%s", err, logBuf.String())
		}
		if calls != 0 {
			t.Fatalf("recognizer called %d times for D56-silent recording, want 0", calls)
		}

		rawManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
		if err != nil {
			t.Fatalf("read manifest.json: %v", err)
		}
		var manifest artifactManifest
		if err := json.Unmarshal(rawManifest, &manifest); err != nil {
			t.Fatalf("unmarshal manifest.json: %v", err)
		}
		if manifest.WordCount != 0 {
			t.Fatalf("manifest.WordCount = %d, want 0", manifest.WordCount)
		}
		if manifest.RecordingDetails == nil || manifest.RecordingDetails.WritingDown == nil {
			t.Fatalf("manifest missing recordingDetails.writingDown: %s", rawManifest)
		}
		wantSilent := []string{speakerIDFromLabel("user-short")}
		if !reflect.DeepEqual(manifest.RecordingDetails.WritingDown.SilentTracks, wantSilent) {
			t.Fatalf("silentTracks = %v, want %v", manifest.RecordingDetails.WritingDown.SilentTracks, wantSilent)
		}
	})

	// 2. Mixed audible (2.0 s) + D56-silent (0.5 s) recording: only the audible
	//    track is transcribed; the silent track is excluded and recorded in
	//    recordingDetails.writingDown.silentTracks while remaining in meeting.webm.
	t.Run("mixed-audible-and-silent-tracks", func(t *testing.T) {
		dir := t.TempDir()
		mkvPath := filepath.Join(dir, "mixed.mkv")
		if err := runMediaCommand("ffmpeg",
			"-y", "-v", "error",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=2.0",
			"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000:duration=0.5",
			"-map", "0:a:0", "-map", "1:a:0",
			"-metadata:s:a:0", "participant_id=user-audible",
			"-metadata:s:a:0", "participant_name=Audible",
			"-metadata:s:a:1", "participant_id=user-silent",
			"-metadata:s:a:1", "participant_name=Silent",
			"-c:a", "libopus",
			mkvPath,
		); err != nil {
			t.Fatalf("create mixed mkv: %v", err)
		}

		var calls int
		backendID := "d56-mixed-stub"
		if err := RegisterRecognizerBackend(backendID, func(ModelPaths, string, string, int, *DecoderConfig) (SpeechRecognizer, error) {
			return &countingStubRecognizer{
				onTranscribe: func() []Word {
					calls++
					// Return >= 10 words so merged fallback doesn't fire.
					words := make([]Word, 12)
					for i := range words {
						words[i] = Word{Text: fmt.Sprintf("w%d", i), StartMS: int64(i * 100), EndMS: int64(i*100 + 80)}
					}
					return words
				},
			}, nil
		}); err != nil {
			t.Fatalf("register backend: %v", err)
		}
		t.Cleanup(func() {
			backendMu.Lock()
			delete(backendRegistry, backendID)
			backendMu.Unlock()
		})

		outDir := filepath.Join(dir, "out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		var logBuf bytes.Buffer
		if err := BuildMeetingArtifact(context.Background(), mkvPath, outDir, BuildConfig{
			TranscriptionMode: "on",
			ModelID:           ModelParakeetUltraInt8,
			Backend:           backendID,
			Device:            "cpu",
			NumThreads:        1,
			SkipAttribution:   true,
		}, &logBuf); err != nil {
			t.Fatalf("BuildMeetingArtifact: %v\n%s", err, logBuf.String())
		}
		if calls != 1 {
			t.Fatalf("recognizer called %d times (expected 1 for audible track only)", calls)
		}

		rawManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
		if err != nil {
			t.Fatalf("read manifest.json: %v", err)
		}
		var manifest artifactManifest
		if err := json.Unmarshal(rawManifest, &manifest); err != nil {
			t.Fatalf("unmarshal manifest.json: %v", err)
		}
		wantSilent := []string{speakerIDFromLabel("user-silent")}
		if manifest.RecordingDetails == nil || manifest.RecordingDetails.WritingDown == nil ||
			!reflect.DeepEqual(manifest.RecordingDetails.WritingDown.SilentTracks, wantSilent) {
			t.Fatalf("silentTracks = %+v, want %v", manifest.RecordingDetails, wantSilent)
		}
	})

	// 3. Mixed audible + D56-silent recording where per-track pass returns 0 words
	//    and triggers merged fallback: fallback PCM MUST come exclusively from
	//    audibleStreams (excluding the D56-silent track that still lives in meeting.webm).
	t.Run("mixed-track-merged-fallback-excludes-silent-track", func(t *testing.T) {
		dir := t.TempDir()
		mkvPath := filepath.Join(dir, "mixed-fallback.mkv")
		if err := runMediaCommand("ffmpeg",
			"-y", "-v", "error",
			"-f", "lavfi", "-i", "anullsrc=r=48000:cl=mono:d=0.5",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=2.0",
			"-f", "lavfi", "-i", "sine=frequency=880:sample_rate=48000:duration=0.5",
			"-filter_complex", "[0:a][1:a]concat=n=2:v=0:a=1[audible]",
			"-map", "[audible]", "-map", "2:a:0",
			"-metadata:s:a:0", "participant_id=user-audible",
			"-metadata:s:a:0", "participant_name=Audible",
			"-metadata:s:a:1", "participant_id=user-silent",
			"-metadata:s:a:1", "participant_name=Silent",
			"-c:a", "libopus",
			mkvPath,
		); err != nil {
			t.Fatalf("create mixed fallback mkv: %v", err)
		}

		var fallbackCalled bool
		var fallbackEarlyPeak float32
		backendID := "d56-mixed-fallback-stub"
		if err := RegisterRecognizerBackend(backendID, func(ModelPaths, string, string, int, *DecoderConfig) (SpeechRecognizer, error) {
			return &sampleInspectingStubRecognizer{
				onTranscribe: func(samples []float32, _ int, useVAD bool) []Word {
					if useVAD {
						// Return 0 words on per-track pass to trigger merged fallback.
						return nil
					}
					fallbackCalled = true
					// Inspect [0.1s, 0.4s) where ONLY the D56-silent track had 880 Hz audio.
					end := min(len(samples), 6400)
					for i := min(len(samples), 1600); i < end; i++ {
						v := samples[i]
						if v < 0 {
							v = -v
						}
						if v > fallbackEarlyPeak {
							fallbackEarlyPeak = v
						}
					}
					return []Word{{Text: "recovered", StartMS: 600, EndMS: 900}}
				},
			}, nil
		}); err != nil {
			t.Fatalf("register backend: %v", err)
		}
		t.Cleanup(func() {
			backendMu.Lock()
			delete(backendRegistry, backendID)
			backendMu.Unlock()
		})

		outDir := filepath.Join(dir, "out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		var logBuf bytes.Buffer
		if err := BuildMeetingArtifact(context.Background(), mkvPath, outDir, BuildConfig{
			TranscriptionMode: "on",
			ModelID:           ModelParakeetUltraInt8,
			Backend:           backendID,
			Device:            "cpu",
			NumThreads:        1,
			SkipAttribution:   true,
		}, &logBuf); err != nil {
			t.Fatalf("BuildMeetingArtifact: %v\n%s", err, logBuf.String())
		}
		if !fallbackCalled {
			t.Fatalf("expected merged fallback to run when audible track produced 0 words")
		}
		if fallbackEarlyPeak > 0.005 {
			t.Fatalf("fallback PCM leaked D56-silent track audio in [0.1s, 0.4s): peak=%f, want <= 0.005", fallbackEarlyPeak)
		}

		// Confirm meeting.webm itself still retained the D56-silent track (Contract §1.4).
		webmSamples, err := ExtractMixedFloats(filepath.Join(outDir, "meeting.webm"))
		if err != nil {
			t.Fatalf("ExtractMixedFloats(meeting.webm): %v", err)
		}
		var webmEarlyPeak float32
		for i := min(len(webmSamples), 1600); i < min(len(webmSamples), 6400); i++ {
			v := webmSamples[i]
			if v < 0 {
				v = -v
			}
			if v > webmEarlyPeak {
				webmEarlyPeak = v
			}
		}
		if webmEarlyPeak < 0.05 {
			t.Fatalf("published meeting.webm lost D56-silent track audio: peak=%f, want >= 0.05", webmEarlyPeak)
		}
	})
}

type sampleInspectingStubRecognizer struct {
	onTranscribe func(samples []float32, sampleRate int, useVAD bool) []Word
}

func (r *sampleInspectingStubRecognizer) Transcribe(samples []float32, sampleRate int, useVAD bool) ([]Word, error) {
	return r.onTranscribe(samples, sampleRate, useVAD), nil
}

func (r *sampleInspectingStubRecognizer) Close() {}

type countingStubRecognizer struct {
	onTranscribe func() []Word
}

func (r *countingStubRecognizer) Transcribe(_ []float32, _ int, _ bool) ([]Word, error) {
	return r.onTranscribe(), nil
}

func (r *countingStubRecognizer) Close() {}

func TestTranscriptionParityParakeetVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(parityVectorDir(), "parakeet-policy-vectors.json"))
	if err != nil {
		t.Fatalf("read parakeet-policy-vectors.json: %v", err)
	}
	var doc struct {
		Schema             string `json:"schema"`
		TokenAssemblyCases []struct {
			ID                 string  `json:"id"`
			SegmentStartSample int64   `json:"segmentStartSample"`
			OffsetMS           float64 `json:"offsetMs"`
			Speaker            string  `json:"speaker"`
			AudioEndMS         *int64  `json:"audioEndMs"`
			Tokens             []struct {
				Token string  `json:"token"`
				TS    float32 `json:"ts"`
				Dur   float32 `json:"dur"`
			} `json:"tokens"`
			Expected []parityWordItem `json:"expected"`
		} `json:"tokenAssemblyCases"`
		WindowOverlapCases []struct {
			ID              string `json:"id"`
			SeamToleranceMS int64  `json:"seamToleranceMs"`
			Windows         []struct {
				OverlapStartMS int64            `json:"overlapStartMs"`
				OverlapEndMS   int64            `json:"overlapEndMs"`
				Words          []parityWordItem `json:"words"`
			} `json:"windows"`
			Expected []parityWordItem `json:"expected"`
		} `json:"windowOverlapCases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal parakeet-policy-vectors.json: %v", err)
	}

	for _, tc := range doc.TokenAssemblyCases {
		t.Run("tokenAssembly/"+tc.ID, func(t *testing.T) {
			rawToks := make([]string, len(tc.Tokens))
			rawTS := make([]float32, len(tc.Tokens))
			rawDur := make([]float32, len(tc.Tokens))
			for i, tok := range tc.Tokens {
				rawToks[i] = tok.Token
				rawTS[i] = tok.TS
				rawDur[i] = tok.Dur
			}

			// Drive production tokensToWords + D55 WordMS placement.
			segStartMS, err := WordMS(tc.OffsetMS, tc.SegmentStartSample)
			if err != nil {
				t.Fatalf("WordMS: %v", err)
			}
			prodWords := tokensToWords(rawToks, rawTS, rawDur)
			gotProd := make([]parityWordItem, len(prodWords))
			for i, w := range prodWords {
				startMS := segStartMS + w.StartMS
				endMS := segStartMS + w.EndMS
				if tc.AudioEndMS != nil {
					if startMS > *tc.AudioEndMS {
						startMS = *tc.AudioEndMS
					}
					if endMS > *tc.AudioEndMS {
						endMS = *tc.AudioEndMS
					}
				}
				if endMS < startMS {
					endMS = startMS
				}
				gotProd[i] = parityWordItem{
					StartMS: startMS,
					EndMS:   endMS,
					Text:    w.Text,
					Speaker: tc.Speaker,
				}
			}
			if !reflect.DeepEqual(gotProd, tc.Expected) {
				t.Fatalf("production tokensToWords + placement = %+v, want %+v", gotProd, tc.Expected)
			}
		})
	}

	for _, tc := range doc.WindowOverlapCases {
		t.Run("windowOverlap/"+tc.ID, func(t *testing.T) {
			// Drive production dedupOverlappingWords directly.
			var acc []Word
			speaker := ""
			for i, win := range tc.Windows {
				next := make([]Word, len(win.Words))
				for j, w := range win.Words {
					if speaker == "" {
						speaker = w.Speaker
					}
					next[j] = Word{Text: w.Text, StartMS: w.StartMS, EndMS: w.EndMS}
				}
				acc = dedupOverlappingWords(acc, next, i == 0, win.OverlapStartMS, win.OverlapEndMS-win.OverlapStartMS)
			}
			got := make([]parityWordItem, len(acc))
			for i, w := range acc {
				got[i] = parityWordItem{StartMS: w.StartMS, EndMS: w.EndMS, Text: w.Text, Speaker: speaker}
			}
			if !reflect.DeepEqual(got, tc.Expected) {
				t.Fatalf("production dedupOverlappingWords = %+v, want %+v", got, tc.Expected)
			}
		})
	}
}

func TestTranscriptionParityCoherePolicyVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(parityVectorDir(), "cohere-policy-vectors.json"))
	if err != nil {
		t.Fatalf("read cohere-policy-vectors.json: %v", err)
	}
	var doc struct {
		ProfileSelectionCases []struct {
			ID         string  `json:"id"`
			RawProfile *string `json:"rawProfile"`
			Expected   string  `json:"expected"`
		} `json:"profileSelectionCases"`
		RepetitionAndRateCases []struct {
			ID       string  `json:"id"`
			OffsetMS float64 `json:"offsetMs"`
			Parts    []struct {
				StartSample int64 `json:"startSample"`
				EndSample   int64 `json:"endSample"`
			} `json:"parts"`
			Words []struct {
				StartMS int64  `json:"startMs"`
				EndMS   int64  `json:"endMs"`
				Text    string `json:"text"`
			} `json:"words"`
			ExpectedAccept bool `json:"expectedAccept"`
		} `json:"repetitionAndRateCases"`
		ExtraGroupCases []struct {
			ID    string     `json:"id"`
			Spans [][2]int64 `json:"spans"`
			Track struct {
				Spans []struct {
					OwnershipWindows [][2]*float64 `json:"ownershipWindows"`
				} `json:"spans"`
				OwnershipWindows [][2]*float64 `json:"ownershipWindows"`
			} `json:"track"`
			Presence        [][2]int64 `json:"presence"`
			OffsetMS        float64    `json:"offsetMs"`
			ExpectedLengths []int      `json:"expectedLengths"`
		} `json:"extraGroupCases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal cohere-policy-vectors.json: %v", err)
	}

	for _, tc := range doc.ProfileSelectionCases {
		t.Run("profile/"+tc.ID, func(t *testing.T) {
			rawProfile := ""
			if tc.RawProfile != nil {
				rawProfile = *tc.RawProfile
			}
			// Drive production NormalizeCohereProfile directly.
			got, err := NormalizeCohereProfile(rawProfile)
			if err != nil {
				t.Fatalf("NormalizeCohereProfile(%q) returned error: %v", rawProfile, err)
			}
			if got != tc.Expected {
				t.Fatalf("NormalizeCohereProfile(%q) = %q, want %q", rawProfile, got, tc.Expected)
			}
		})
	}

	for _, tc := range doc.RepetitionAndRateCases {
		t.Run("candidate/"+tc.ID, func(t *testing.T) {
			parts := make([]SpeechSpan, len(tc.Parts))
			for i, p := range tc.Parts {
				parts[i] = SpeechSpan{StartSample: p.StartSample, EndSample: p.EndSample}
			}
			words := make([]Word, len(tc.Words))
			for i, w := range tc.Words {
				words[i] = Word{StartMS: w.StartMS, EndMS: w.EndMS, Text: w.Text}
			}
			got, err := AcceptCohereCandidate(words, parts, tc.OffsetMS)
			if err != nil {
				t.Fatalf("AcceptCohereCandidate: %v", err)
			}
			if got != tc.ExpectedAccept {
				t.Fatalf("AcceptCohereCandidate = %v, want %v", got, tc.ExpectedAccept)
			}
		})
	}

	for _, tc := range doc.ExtraGroupCases {
		t.Run("group/"+tc.ID, func(t *testing.T) {
			spans := make([]SpeechSpan, len(tc.Spans))
			for i, s := range tc.Spans {
				spans[i] = SpeechSpan{StartSample: s[0], EndSample: s[1]}
			}
			meta := CohereTrackMeta{OffsetMS: tc.OffsetMS}
			if tc.Presence != nil {
				meta.Presence = make([]SampleRange, len(tc.Presence))
				for i, p := range tc.Presence {
					meta.Presence[i] = SampleRange{Start: p[0], End: p[1]}
				}
			}
			if tc.Track.OwnershipWindows != nil {
				meta.OwnershipWindows = make([]OwnershipWindow, len(tc.Track.OwnershipWindows))
				for i, w := range tc.Track.OwnershipWindows {
					meta.OwnershipWindows[i] = OwnershipWindow{StartMS: *w[0], EndMS: w[1]}
				}
			}
			for _, ps := range tc.Track.Spans {
				phys := PhysicalSpan{}
				if ps.OwnershipWindows != nil {
					phys.OwnershipWindows = make([]OwnershipWindow, len(ps.OwnershipWindows))
					for i, w := range ps.OwnershipWindows {
						phys.OwnershipWindows[i] = OwnershipWindow{StartMS: *w[0], EndMS: w[1]}
					}
				}
				meta.PhysicalSpans = append(meta.PhysicalSpans, phys)
			}
			groups, err := GroupCohereSpans(spans, meta)
			if err != nil {
				t.Fatalf("GroupCohereSpans: %v", err)
			}
			got := make([]int, len(groups))
			for i, g := range groups {
				got[i] = len(g)
			}
			if !reflect.DeepEqual(got, tc.ExpectedLengths) {
				t.Fatalf("lengths = %v, want %v", got, tc.ExpectedLengths)
			}
		})
	}
}

type recordingLIDScorer struct {
	blocks [][]string
}

func (r *recordingLIDScorer) label(words []string) string {
	r.blocks = append(r.blocks, append([]string(nil), words...))
	return ""
}

type scriptedLIDScorer struct {
	preds []struct {
		label string
		prob  float64
	}
	idx int
}

func (s *scriptedLIDScorer) label(_ []string) string {
	if s.idx >= len(s.preds) {
		return ""
	}
	p := s.preds[s.idx]
	s.idx++
	if p.label != "" && p.prob >= cohereLanguageThreshold {
		return p.label
	}
	return ""
}

func TestTranscriptionParityFormattingAndLanguageVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(parityVectorDir(), "formatting-and-language-vectors.json"))
	if err != nil {
		t.Fatalf("read formatting-and-language-vectors.json: %v", err)
	}
	var doc struct {
		QuoteNormalizationCases []struct {
			ID            string              `json:"id"`
			Items         []parityWordItem    `json:"items"`
			ExpectedItems []parityWordItem    `json:"expectedItems"`
			ExpectedTurns []parityTurnSummary `json:"expectedTurns"`
		} `json:"quoteNormalizationCases"`
		LIDTokenizationCases []struct {
			ID    string `json:"id"`
			Words []struct {
				Text string `json:"text"`
			} `json:"words"`
			ExpectedTokens       []string `json:"expectedTokens"`
			ExpectedBlockLengths []int    `json:"expectedBlockLengths"`
		} `json:"lidTokenizationCases"`
		LIDAggregationCases []struct {
			ID                    string `json:"id"`
			AssetAvailable        bool   `json:"assetAvailable"`
			AssetSHA256           string `json:"assetSha256"`
			TrackBlockPredictions [][]struct {
				Label       string  `json:"label"`
				Probability float64 `json:"probability"`
			} `json:"trackBlockPredictions"`
			ExpectedLabel string `json:"expectedLabel"`
		} `json:"lidAggregationCases"`
		DivergenceTraceCases []struct {
			ID        string                `json:"id"`
			CrossArch bool                  `json:"crossArch"`
			Reference parityStageTrace      `json:"reference"`
			Candidate parityStageTrace      `json:"candidate"`
			Expected  parityStageDiffResult `json:"expected"`
		} `json:"divergenceTraceCases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal formatting-and-language-vectors.json: %v", err)
	}

	for _, tc := range doc.QuoteNormalizationCases {
		t.Run("quotes/"+tc.ID, func(t *testing.T) {
			segs := make([]Segment, len(tc.Items))
			for i, item := range tc.Items {
				segs[i] = Segment{
					SpeakerID: item.Speaker,
					StartMS:   item.StartMS,
					EndMS:     item.EndMS,
					Text:      item.Text,
					Words:     []Word{{Text: item.Text, StartMS: item.StartMS, EndMS: item.EndMS}},
				}
			}
			// Drive production NormalizeSegmentQuotes + production MergeAndSortSegments.
			segs = NormalizeSegmentQuotes(segs)
			if err := ValidateSegments(segs); err != nil {
				t.Fatalf("ValidateSegments after NormalizeSegmentQuotes: %v", err)
			}
			merged := MergeAndSortSegments([][]Segment{segs})
			gotItems := make([]parityWordItem, 0, len(tc.ExpectedItems))
			gotTurns := make([]parityTurnSummary, len(merged))
			for i, seg := range merged {
				gotTurns[i] = parityTurnSummary{
					Speaker:   seg.SpeakerID,
					StartMS:   seg.StartMS,
					EndMS:     seg.EndMS,
					WordCount: len(seg.Words),
					Text:      seg.Text,
				}
				for _, w := range seg.Words {
					gotItems = append(gotItems, parityWordItem{
						StartMS: w.StartMS,
						EndMS:   w.EndMS,
						Text:    w.Text,
						Speaker: seg.SpeakerID,
					})
				}
			}
			if !reflect.DeepEqual(gotItems, tc.ExpectedItems) {
				t.Fatalf("normalized items = %+v, want %+v", gotItems, tc.ExpectedItems)
			}
			if !reflect.DeepEqual(gotTurns, tc.ExpectedTurns) {
				t.Fatalf("production MergeAndSortSegments turns = %+v, want %+v", gotTurns, tc.ExpectedTurns)
			}
		})
	}

	for _, tc := range doc.LIDTokenizationCases {
		t.Run("lidTok/"+tc.ID, func(t *testing.T) {
			// Drive production CohereLanguageEvidence.Add + Finish directly.
			rec := &recordingLIDScorer{}
			ev := newCohereLanguageEvidenceWithScorer(rec)
			words := make([]Word, len(tc.Words))
			for i, w := range tc.Words {
				words[i] = Word{Text: w.Text}
			}
			ev.Add(0, words)
			_ = ev.Finish()

			gotLens := make([]int, len(rec.blocks))
			var scoredTokens []string
			for i, b := range rec.blocks {
				gotLens[i] = len(b)
				scoredTokens = append(scoredTokens, b...)
			}
			// Compare block lengths (production drops remainders < 4 tokens).
			if len(gotLens) != 0 || len(tc.ExpectedBlockLengths) != 0 {
				if !reflect.DeepEqual(gotLens, tc.ExpectedBlockLengths) {
					t.Fatalf("production CohereLanguageEvidence block lengths = %v, want %v", gotLens, tc.ExpectedBlockLengths)
				}
			}
			// Every scored token must match the prefix of ExpectedTokens.
			totalScored := len(scoredTokens)
			if totalScored > len(tc.ExpectedTokens) || (totalScored > 0 && !reflect.DeepEqual(scoredTokens, tc.ExpectedTokens[:totalScored])) {
				t.Fatalf("scored tokens = %v, want prefix of %v", scoredTokens, tc.ExpectedTokens)
			}
			// Any unscored tail in ev.pending[0] must match the remaining ExpectedTokens.
			tail := ev.pending[0]
			if len(tail) < cohereLanguageMinTokens {
				allTokens := append(append([]string(nil), scoredTokens...), tail...)
				if !reflect.DeepEqual(allTokens, tc.ExpectedTokens) {
					t.Fatalf("all tokens = %v, want %v", allTokens, tc.ExpectedTokens)
				}
			}
		})
	}

	for _, tc := range doc.LIDAggregationCases {
		t.Run("lidAgg/"+tc.ID, func(t *testing.T) {
			// Drive production CohereLanguageEvidence directly.
			var ev *CohereLanguageEvidence
			if !tc.AssetAvailable || tc.AssetSHA256 != CohereLanguageModelSHA256 {
				// Simulate missing/corrupt lid.176.ftz via real CASSINI_COHERE_LID_PATH.
				badPath := filepath.Join(t.TempDir(), "bad.ftz")
				if tc.AssetAvailable {
					_ = os.WriteFile(badPath, []byte("corrupt-fasttext-payload"), 0o600)
				}
				t.Setenv("CASSINI_COHERE_LID_PATH", badPath)
				ev = NewCohereLanguageEvidence()
			} else {
				scorer := &scriptedLIDScorer{}
				for _, trackPreds := range tc.TrackBlockPredictions {
					for _, p := range trackPreds {
						scorer.preds = append(scorer.preds, struct {
							label string
							prob  float64
						}{label: p.Label, prob: p.Probability})
					}
				}
				ev = newCohereLanguageEvidenceWithScorer(scorer)
			}
			// Feed one 4-token block per prediction on each track so every block votes once.
			for trackID, trackPreds := range tc.TrackBlockPredictions {
				for blkIdx := range trackPreds {
					var blockWords []Word
					for k := 0; k < cohereLanguageBlockSize; k++ {
						blockWords = append(blockWords, Word{Text: fmt.Sprintf("t%d_b%d_w%d", trackID, blkIdx, k)})
					}
					ev.Add(trackID, blockWords)
				}
			}
			if got := ev.Finish(); got != tc.ExpectedLabel {
				t.Fatalf("production CohereLanguageEvidence.Finish() = %q, want %q", got, tc.ExpectedLabel)
			}
		})
	}

	for _, tc := range doc.DivergenceTraceCases {
		t.Run("diff/"+tc.ID, func(t *testing.T) {
			got := diffTranscriptionStages(tc.Reference, tc.Candidate, tc.CrossArch)
			if got.Status != tc.Expected.Status {
				t.Fatalf("status = %q, want %q (got=%+v)", got.Status, tc.Expected.Status, got)
			}
			if (got.FirstDivergentStage == nil) != (tc.Expected.FirstDivergentStage == nil) ||
				(got.FirstDivergentStage != nil && *got.FirstDivergentStage != *tc.Expected.FirstDivergentStage) {
				t.Fatalf("firstDivergentStage = %v, want %v", got.FirstDivergentStage, tc.Expected.FirstDivergentStage)
			}
			if len(got.Warnings) != len(tc.Expected.Warnings) {
				t.Fatalf("warnings = %v, want %v", got.Warnings, tc.Expected.Warnings)
			}
		})
	}
}

func TestPlaceCohereWordsNegativeOffsetClampedToZeroAndSkipsEmpty(t *testing.T) {
	audioEnd := int64(2000)
	got, err := PlaceCohereWords(
		[]RawCohereWord{
			{StartMS: 0, EndMS: 300, Text: "early"},
			{StartMS: 350, EndMS: 450, Text: "   "},
			{StartMS: 400, EndMS: 700, Text: "kept"},
		},
		SpeechSpan{StartSample: 0, EndSample: 32000},
		32000,
		-200,
		&audioEnd,
	)
	if err != nil {
		t.Fatalf("PlaceCohereWords: %v", err)
	}
	want := []Word{
		{Text: "early", StartMS: 0, EndMS: 100},
		{Text: "kept", StartMS: 200, EndMS: 500},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPlaceCohereWordsWhollyPreZeroAndBeyondAudioEndReturnEmpty(t *testing.T) {
	// 1. Wholly pre-zero segment: offset -200 ms, [0, 1600) samples (100 ms) ->
	//    upper bound is -100 ms < floor 0 ms. Must emit no words (never negative).
	gotPreZero, err := PlaceCohereWords(
		[]RawCohereWord{{StartMS: 10, EndMS: 80, Text: "pre"}},
		SpeechSpan{StartSample: 0, EndSample: 1600},
		1600,
		-200,
		nil,
	)
	if err != nil {
		t.Fatalf("PlaceCohereWords(pre-zero): %v", err)
	}
	if len(gotPreZero) != 0 {
		t.Fatalf("wholly pre-zero segment emitted %+v, want empty", gotPreZero)
	}

	// 2. Segment starting past audioEndMS: base 2000 ms > audioEndMS 1500 ms.
	audioEnd := int64(1500)
	gotPastEnd, err := PlaceCohereWords(
		[]RawCohereWord{{StartMS: 0, EndMS: 200, Text: "late"}},
		SpeechSpan{StartSample: 32000, EndSample: 48000},
		16000,
		0,
		&audioEnd,
	)
	if err != nil {
		t.Fatalf("PlaceCohereWords(past-end): %v", err)
	}
	if len(gotPastEnd) != 0 {
		t.Fatalf("segment beyond audioEndMS emitted %+v, want empty", gotPastEnd)
	}
}

func TestFilterPresentAndOwnedWordsAppliesOffsetAndOwnershipWindows(t *testing.T) {
	offsetMS := 1000.0
	origin, err := PlacedFrame(offsetMS, CohereSampleRate)
	if err != nil {
		t.Fatalf("PlacedFrame: %v", err)
	}
	endWin := 2000.0
	mask, err := NewOwnershipFrameMask(
		[]OwnershipWindow{{StartMS: 1200, EndMS: &endWin}},
		CohereSampleRate,
		float64(origin)/16.0,
	)
	if err != nil {
		t.Fatalf("NewOwnershipFrameMask: %v", err)
	}
	// Presence is in track-relative 16 kHz samples: [0, 12800) = [0ms, 800ms) on track
	// = [1000ms, 1800ms) on session timeline.
	presence := []SampleRange{{Start: 0, End: 12800}}
	words := []Word{
		{Text: "before-own", StartMS: 1050, EndMS: 1150}, // track mid 100ms: present, not owned
		{Text: "both", StartMS: 1300, EndMS: 1500},       // track mid 400ms: present & owned
		{Text: "after-pres", StartMS: 1850, EndMS: 1950}, // track mid 900ms: owned, not present
	}
	got, err := FilterPresentAndOwnedWords(words, presence, mask, offsetMS)
	if err != nil {
		t.Fatalf("FilterPresentAndOwnedWords: %v", err)
	}
	if len(got) != 1 || got[0].Text != "both" {
		t.Fatalf("got %+v, want only [both]", got)
	}
}

func TestNormalizeSegmentQuotesDropsEmptyOrphanWordsAndEmptySegments(t *testing.T) {
	segs := []Segment{
		{
			SpeakerID: "me",
			StartMS:   100,
			EndMS:     500,
			Text:      `"Hello world" "`,
			Words: []Word{
				{Text: `"Hello`, StartMS: 100, EndMS: 200},
				{Text: `world"`, StartMS: 200, EndMS: 350},
				{Text: `"`, StartMS: 400, EndMS: 500},
			},
		},
		{
			SpeakerID: "other",
			StartMS:   600,
			EndMS:     700,
			Text:      `"`,
			Words:     []Word{{Text: `"`, StartMS: 600, EndMS: 700}},
		},
	}
	got := NormalizeSegmentQuotes(segs)
	if err := ValidateSegments(got); err != nil {
		t.Fatalf("ValidateSegments: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected empty orphan-quote segment to be dropped, got %+v", got)
	}
	if len(got[0].Words) != 2 || got[0].Words[0].Text != "“Hello" || got[0].Words[1].Text != "world”" {
		t.Fatalf("unexpected words: %+v", got[0].Words)
	}
	if got[0].StartMS != 100 || got[0].EndMS != 350 {
		t.Fatalf("segment bounds = [%d, %d], want [100, 350]", got[0].StartMS, got[0].EndMS)
	}
}

func TestMergeAndSortSegmentsSortsByStartThenEnd(t *testing.T) {
	a := []Segment{{SpeakerID: "a", StartMS: 100, EndMS: 400, Words: []Word{{Text: "long", StartMS: 100, EndMS: 400}}}}
	b := []Segment{{SpeakerID: "b", StartMS: 100, EndMS: 200, Words: []Word{{Text: "short", StartMS: 100, EndMS: 200}}}}
	merged := MergeAndSortSegments([][]Segment{a, b})
	if len(merged) != 2 || merged[0].SpeakerID != "b" || merged[1].SpeakerID != "a" {
		t.Fatalf("expected shorter endMs first on equal startMs, got %+v", merged)
	}
}

func TestDedupOverlappingWordsPreservesFourRapidRepetitions(t *testing.T) {
	// Four distinct non-overlapping "yes" words across a window seam must all
	// survive (the adjacent shifted-phrase run loop must not collapse repeated
	// identical words without temporal overlap).
	acc := []Word{
		{Text: "yes", StartMS: 26000, EndMS: 26100},
		{Text: "yes", StartMS: 26150, EndMS: 26250},
	}
	next := []Word{
		{Text: "yes", StartMS: 26300, EndMS: 26400},
		{Text: "yes", StartMS: 26450, EndMS: 26550},
	}
	got := dedupOverlappingWords(acc, next, false, 25800, 2200)
	want := append(append([]Word(nil), acc...), next...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dedupOverlappingWords(4 rapid yes) = %+v, want all 4 words %+v", got, want)
	}
}

func TestTranscriptionParityLongInputLinearWork(t *testing.T) {
	// Bug class #1 & #17 (D87/D88): exercise 100k words (11-hour scale) through
	// production AssembleSegments, NormalizeSegmentQuotes, and CohereLanguageEvidence
	// without wall-clock assertions.
	const n = 100_000
	words := make([]Word, n)
	for i := 0; i < n; i++ {
		txt := "word"
		if i%500 == 0 {
			txt = `"quoted`
		} else if i%500 == 1 {
			txt = `end"`
		}
		words[i] = Word{Text: txt, StartMS: int64(i * 400), EndMS: int64(i*400 + 300)}
	}
	segs := AssembleSegments("me", words, 0, 0)
	segs = NormalizeSegmentQuotes(segs)
	if CountWords(segs) != n {
		t.Fatalf("CountWords = %d, want %d", CountWords(segs), n)
	}
	rec := &recordingLIDScorer{}
	ev := newCohereLanguageEvidenceWithScorer(rec)
	ev.Add(0, words)
	_ = ev.Finish()
	wantBlocks := n / cohereLanguageBlockSize
	if n%cohereLanguageBlockSize >= cohereLanguageMinTokens {
		wantBlocks++
	}
	if len(rec.blocks) != wantBlocks {
		t.Fatalf("CohereLanguageEvidence blocks = %d, want %d", len(rec.blocks), wantBlocks)
	}
}
