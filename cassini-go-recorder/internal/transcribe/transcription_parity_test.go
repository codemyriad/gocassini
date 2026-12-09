package transcribe

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func parityVectorDir() string {
	return filepath.Join("testdata", "transcription-parity")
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
			Expected []ParakeetWordItem `json:"expected"`
		} `json:"tokenAssemblyCases"`
		WindowOverlapCases []struct {
			ID              string             `json:"id"`
			SeamToleranceMS int64              `json:"seamToleranceMs"`
			Windows         []ParakeetWindow   `json:"windows"`
			Expected        []ParakeetWordItem `json:"expected"`
		} `json:"windowOverlapCases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal parakeet-policy-vectors.json: %v", err)
	}

	for _, tc := range doc.TokenAssemblyCases {
		t.Run("tokenAssembly/"+tc.ID, func(t *testing.T) {
			tokens := make([]ParakeetToken, len(tc.Tokens))
			rawToks := make([]string, len(tc.Tokens))
			rawTS := make([]float32, len(tc.Tokens))
			rawDur := make([]float32, len(tc.Tokens))
			for i, tok := range tc.Tokens {
				tokens[i] = ParakeetToken{Token: tok.Token, TS: tok.TS, Dur: tok.Dur}
				rawToks[i] = tok.Token
				rawTS[i] = tok.TS
				rawDur[i] = tok.Dur
			}

			// 1. Verify exact D16 reference helper.
			gotD16, err := AssembleParakeetWordsD16(tokens, tc.SegmentStartSample, tc.OffsetMS, tc.Speaker, tc.AudioEndMS)
			if err != nil {
				t.Fatalf("AssembleParakeetWordsD16: %v", err)
			}
			if !reflect.DeepEqual(gotD16, tc.Expected) {
				t.Fatalf("AssembleParakeetWordsD16 = %+v, want %+v", gotD16, tc.Expected)
			}

			// 2. Verify production tokensToWords + D55 placement matches to exact ms.
			segStartMS, err := WordMS(tc.OffsetMS, tc.SegmentStartSample)
			if err != nil {
				t.Fatalf("WordMS: %v", err)
			}
			prodWords := tokensToWords(rawToks, rawTS, rawDur)
			gotProd := make([]ParakeetWordItem, len(prodWords))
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
				gotProd[i] = ParakeetWordItem{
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
			got := DedupeParakeetWindows(tc.Windows, tc.SeamToleranceMS)
			if !reflect.DeepEqual(got, tc.Expected) {
				t.Fatalf("DedupeParakeetWindows = %+v, want %+v", got, tc.Expected)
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
			if got := SelectCohereProfile(rawProfile); got != tc.Expected {
				t.Fatalf("SelectCohereProfile(%q) = %q, want %q", rawProfile, got, tc.Expected)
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

func TestTranscriptionParityFormattingAndLanguageVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(parityVectorDir(), "formatting-and-language-vectors.json"))
	if err != nil {
		t.Fatalf("read formatting-and-language-vectors.json: %v", err)
	}
	var doc struct {
		QuoteNormalizationCases []struct {
			ID            string              `json:"id"`
			Items         []ParakeetWordItem  `json:"items"`
			ExpectedItems []ParakeetWordItem  `json:"expectedItems"`
			ExpectedTurns []ParityTurnSummary `json:"expectedTurns"`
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
			ID                    string                 `json:"id"`
			AssetAvailable        bool                   `json:"assetAvailable"`
			AssetSHA256           string                 `json:"assetSha256"`
			TrackBlockPredictions [][]LIDBlockPrediction `json:"trackBlockPredictions"`
			ExpectedLabel         string                 `json:"expectedLabel"`
		} `json:"lidAggregationCases"`
		DivergenceTraceCases []struct {
			ID        string          `json:"id"`
			CrossArch bool            `json:"crossArch"`
			Reference StageTrace      `json:"reference"`
			Candidate StageTrace      `json:"candidate"`
			Expected  StageDiffResult `json:"expected"`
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
			segs = NormalizeSegmentQuotes(segs)
			if err := ValidateSegments(segs); err != nil {
				t.Fatalf("ValidateSegments after NormalizeSegmentQuotes: %v", err)
			}
			gotItems := make([]ParakeetWordItem, 0, len(segs))
			for _, seg := range segs {
				for _, w := range seg.Words {
					gotItems = append(gotItems, ParakeetWordItem{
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
			gotTurns := GroupConsecutiveTurns(gotItems)
			if !reflect.DeepEqual(gotTurns, tc.ExpectedTurns) {
				t.Fatalf("turns = %+v, want %+v", gotTurns, tc.ExpectedTurns)
			}
		})
	}

	for _, tc := range doc.LIDTokenizationCases {
		t.Run("lidTok/"+tc.ID, func(t *testing.T) {
			words := make([]Word, len(tc.Words))
			for i, w := range tc.Words {
				words[i] = Word{Text: w.Text}
			}
			toks := TokenizeForLID(words)
			if !reflect.DeepEqual(toks, tc.ExpectedTokens) {
				t.Fatalf("tokens = %v, want %v", toks, tc.ExpectedTokens)
			}
			blocks := ChunkLIDBlocks(toks)
			gotLens := make([]int, len(blocks))
			for i, b := range blocks {
				gotLens[i] = len(b)
			}
			if len(gotLens) == 0 && len(tc.ExpectedBlockLengths) == 0 {
				return
			}
			if !reflect.DeepEqual(gotLens, tc.ExpectedBlockLengths) {
				t.Fatalf("block lengths = %v, want %v", gotLens, tc.ExpectedBlockLengths)
			}
		})
	}

	for _, tc := range doc.LIDAggregationCases {
		t.Run("lidAgg/"+tc.ID, func(t *testing.T) {
			got := AggregateLIDVotes(tc.TrackBlockPredictions, tc.AssetAvailable, tc.AssetSHA256)
			if got != tc.ExpectedLabel {
				t.Fatalf("AggregateLIDVotes = %q, want %q", got, tc.ExpectedLabel)
			}
		})
	}

	for _, tc := range doc.DivergenceTraceCases {
		t.Run("diff/"+tc.ID, func(t *testing.T) {
			got := DiffTranscriptionStages(tc.Reference, tc.Candidate, tc.CrossArch)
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

func TestTranscriptionParityLongInputLinearWork(t *testing.T) {
	// Bug class #1 & #17 (D87/D88): exercise 100k words (11-hour scale) through
	// D47 quote normalization, MergeAndSortSegments, and LID tokenization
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
	toks := TokenizeForLID(words)
	if len(toks) != n {
		t.Fatalf("TokenizeForLID = %d, want %d", len(toks), n)
	}
}
