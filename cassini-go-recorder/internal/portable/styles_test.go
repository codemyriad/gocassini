package portable

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestClearUnboundPortableStyleFields(t *testing.T) {
	m := Manifest{X: map[string]any{
		"gocassini.com": map[string]any{
			"transcriptStyles": map[string]any{"old": "clean"},
			"recordingDetails": map[string]any{"writingDown": map[string]any{"transcriptId": "old", "transcriptStyle": "clean"}},
			"notes":            "keep",
		},
	}}
	m.writeStyles(nil, nil)
	if !reflect.DeepEqual(m.X["gocassini.com"], map[string]any{"notes": "keep"}) {
		t.Fatalf("stale style facts on rewrite: %#v", m.X)
	}
}

func TestEmptyResultEvidence(t *testing.T) {
	raw, err := os.ReadFile("../transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		EmptyResultCases []struct {
			ID, DefaultID, SelectedID string
			Payloads                  map[string]string
			X                         map[string]any
			Expected                  struct{ State, Style string }
		}
	}
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors.EmptyResultCases) != 17 {
		t.Fatal("empty result cases", err)
	}
	words := sampleBody("spk_0")
	words.Language = "und"
	for _, tc := range vectors.EmptyResultCases {
		t.Run(tc.ID, func(t *testing.T) {
			inputs := []TranscriptInput{
				{ID: "t1", Default: tc.DefaultID == "t1", Body: words},
				{ID: "t2", Default: tc.DefaultID == "t2", Body: words},
			}
			encoded, err := EncodePublishedManifest(basePublishedManifest(), inputs, 0)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(encoded.Main.JSON, &doc); err != nil {
				t.Fatal(err)
			}
			index := doc["transcripts"].([]any)
			for _, row := range index {
				entry := row.(map[string]any)
				id := entry["id"].(string)
				if object(entry, "payloadRef")["sha256"] != tc.Payloads[id] {
					t.Fatalf("body hash mismatch for %s", id)
				}
			}
			doc["x"] = tc.X
			expectStyle := func(t *testing.T, m Manifest) {
				t.Helper()
				if got := m.TranscriptStyles[tc.SelectedID]; got != tc.Expected.Style {
					t.Errorf("selected %s style %q, want %q (%s)", tc.SelectedID, got, tc.Expected.Style, tc.Expected.State)
				}
			}
			for _, counts := range []string{"explicit", "omitted", "stale"} {
				t.Run(counts, func(t *testing.T) {
					facts := index[0].(map[string]any)
					for _, row := range index {
						entry := row.(map[string]any)
						delete(entry, "wordCount")
						if counts == "explicit" {
							entry["wordCount"] = 0
						}
					}
					if counts == "stale" {
						facts["wordCount"] = 1
					}
					before, err := DecodePublishedManifest(mustStyleJSON(t, doc))
					if err != nil {
						t.Fatal(err)
					}
					// When the index lies, only the matching timed bodies can correct it.
					if counts != "stale" {
						expectStyle(t, before)
					}
					// Neither a lossless rewrite nor appending a new version can
					// make an unfinished recording into a completed result.
					extra := TranscriptInput{ID: "t3", Body: sampleBody("spk_0", "new")}
					for _, bodies := range [][]TranscriptInput{inputs, append(inputs, extra)} {
						out, err := EncodePublishedManifest(before, bodies, 0)
						if err != nil {
							t.Fatal(err)
						}
						after, err := DecodePublishedManifest(out.Main.JSON)
						if err != nil {
							t.Fatal(err)
						}
						expectStyle(t, after)
					}
				})
			}
		})
	}
}

func TestMissingCountsOnNonemptyLegacyDocument(t *testing.T) {
	first := sampleBody("spk_0", "saved")
	inputs := []TranscriptInput{{ID: "original", Default: true, Body: first}}
	out, err := EncodePublishedManifest(basePublishedManifest(), inputs, 0)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Main.JSON, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc["transcripts"].([]any)[0].(map[string]any), "wordCount")
	doc["x"] = map[string]any{"codemyriad.io": map[string]any{
		"schema": 1, "meeting": map[string]any{"recordingDetails": map[string]any{
			"writingDown": map[string]any{"transcriptStyle": "verbatim"},
		}},
	}}
	m, err := DecodePublishedManifest(mustStyleJSON(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []bool{false, true} {
		if changed {
			inputs[0].Body = sampleBody("spk_0", "replacement")
		}
		repacked, err := EncodePublishedManifest(m, inputs, 0)
		if err != nil {
			t.Fatal(err)
		}
		after, err := DecodePublishedManifest(repacked.Main.JSON)
		if err != nil {
			t.Fatal(err)
		}
		want := "verbatim"
		if changed {
			want = ""
		}
		if got := after.TranscriptStyles["original"]; got != want {
			t.Errorf("changed=%t style %q, want %q", changed, got, want)
		}
	}
}

func TestPortableFileStyleVectors(t *testing.T) {
	raw, err := os.ReadFile("../transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		PortableFileCases []struct {
			ID, DefaultID      string
			Payloads, Expected map[string]string
			X                  map[string]any
		}
	}
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors.PortableFileCases) != 14 {
		t.Fatal("file vectors", err)
	}
	for _, tc := range vectors.PortableFileCases {
		t.Run(tc.ID, func(t *testing.T) {
			m := Manifest{X: tc.X}
			for id, sha := range tc.Payloads {
				m.Transcripts = append(m.Transcripts, TranscriptEntry{ID: id, Default: id == tc.DefaultID, PayloadRef: PayloadRef{SHA256: sha}})
			}
			m.readStyles(false)
			for id, want := range tc.Expected {
				if got := m.TranscriptStyles[id]; got != want {
					t.Errorf("%s = %q, want %q", id, got, want)
				}
			}
		})
	}
}

// The shared fixtures project only the index and D127 members of private
// metadata. Exercise the same resolver and writer used by the Opus packer.
func TestPortableWriteCases(t *testing.T) {
	type index struct {
		DefaultID string
		Payloads  map[string]string
		X         map[string]any
	}
	entries := func(doc index) []TranscriptEntry {
		var result []TranscriptEntry
		for id, digest := range doc.Payloads {
			result = append(result, TranscriptEntry{ID: id, Default: id == doc.DefaultID, PayloadRef: PayloadRef{SHA256: digest}})
		}
		return result
	}
	var vectors struct {
		PortableWriteCases []struct {
			ID            string
			Before, After index
			Action        struct {
				Op, ID, Style string
				NativeWrite   map[string]any
			}
		}
	}
	raw, err := os.ReadFile("../transcribe/testdata/transcription-parity/d127/cohere-policy-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors.PortableWriteCases) != 8 {
		t.Fatal("writer vectors", err)
	}
	for _, tc := range vectors.PortableWriteCases {
		t.Run(tc.ID, func(t *testing.T) {
			m := Manifest{X: tc.Before.X, Transcripts: entries(tc.Before)}
			m.readStyles(false)
			a := tc.Action
			var inputs []TranscriptInput
			switch a.Op {
			case "firstRename":
				m.X["codemyriad.io"] = map[string]any{"schema": float64(1), "meeting": map[string]any{}}
			case "strip":
				m.X = nil
			case "reencode":
				kept := m.TranscriptStyles[a.ID]
				inputs = []TranscriptInput{{ID: a.ID, TranscriptStyle: &kept}}
			case "put":
				inputs = []TranscriptInput{{ID: a.ID, TranscriptStyle: &a.Style}}
				if a.NativeWrite != nil {
					meeting := object(libraryStyles(m.X), "meeting")
					meeting["recordingDetails"] = map[string]any{"writingDown": a.NativeWrite}
				}
			case "switch", "remove": // the new default or removed entry is in the new index
			default:
				t.Fatal(a.Op)
			}
			before := mustStyleJSON(t, m.X)
			old := m.X
			m.writeStyles(entries(tc.After), inputs)
			if !bytes.Equal(before, mustStyleJSON(t, old)) {
				t.Fatal("writer changed the previous result")
			}
			if len(m.X) == 0 && len(tc.After.X) == 0 {
				return
			}
			if !reflect.DeepEqual(m.X, tc.After.X) {
				t.Fatalf("got %s, expected %s", mustStyleJSON(t, m.X), mustStyleJSON(t, tc.After.X))
			}
		})
	}
}

func TestPortableStyleBeforeLibraryAdoption(t *testing.T) {
	m := basePublishedManifest()
	m.X = map[string]any{"gocassini.com": map[string]any{"notes": []any{"keep"}, "recovery": map[string]any{"offsetsAssumedZero": true}}, "example.org": map[string]any{"large": json.Number("9007199254740993")}}
	m.RecordingDetails = &RecordingDetails{WritingDown: &WritingDownDetails{RecognitionProfile: "cohere-vad-final-v1", TranscriptStyle: "clean"}}
	m.TranscriptStyles = map[string]string{"b": "verbatim"}
	inputs := []TranscriptInput{{ID: "a", Default: true, Body: sampleBody("spk_0", "first")}, {ID: "b", Body: sampleBody("spk_0", "second")}}
	save := func(previous Manifest) Manifest {
		t.Helper()
		before, _ := json.Marshal(previous)
		out, err := EncodePublishedManifest(previous, inputs, 0)
		if err != nil {
			t.Fatal(err)
		}
		after, _ := json.Marshal(previous)
		if !bytes.Equal(before, after) {
			t.Fatal("modified the previous manifest")
		}
		if !bytes.Contains(out.Main.JSON, []byte("9007199254740993")) {
			t.Error("lost precise integer")
		}
		got, err := DecodePublishedManifest(out.Main.JSON)
		if err != nil {
			t.Fatal(err)
		}
		shared := object(got.X, "gocassini.com")
		if object(shared, "recovery")["offsetsAssumedZero"] != true || !reflect.DeepEqual(shared["notes"], []any{"keep"}) {
			t.Fatal("lost notes or recovery")
		}
		return got
	}
	m = save(m)
	if _, ok := m.X["codemyriad.io"]; ok {
		t.Error("invented Library session")
	}
	if m.TranscriptStyles["a"] != "clean" || m.TranscriptStyles["b"] != "verbatim" {
		t.Fatal(m.TranscriptStyles)
	}
	inputs[0].Default, inputs[1].Default = false, true
	m = save(m)
	if m.TranscriptStyles["a"] != "clean" || m.TranscriptStyles["b"] != "verbatim" {
		t.Fatal(m.TranscriptStyles)
	}
	// Same id, new words from an unsupported decoder. The old style must disappear.
	inputs[1].Body = sampleBody("spk_0", "replacement")
	m = save(m)
	if m.TranscriptStyles["a"] != "clean" || m.TranscriptStyles["b"] != "" {
		t.Fatal(m.TranscriptStyles)
	}
	inputs = inputs[1:]
	m = save(m)
	if len(m.TranscriptStyles) != 0 || bytes.Contains(mustStyleJSON(t, m.X), []byte("transcriptStyle")) {
		t.Fatal(m.X)
	}
}

func mustStyleJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNonObjectPrivateMetadataDoesNotHideWords(t *testing.T) {
	inputs := []TranscriptInput{{ID: "a", Default: true, Body: sampleBody("spk_0", "hello")}}
	base, err := EncodePublishedManifest(basePublishedManifest(), inputs, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"[]", "\"unknown\"", "9876543210987654321", "null", "false"} {
		raw := append([]byte("{\"x\":"+private+","), base.Main.JSON[1:]...)
		m, err := DecodePublishedManifest(raw)
		if err != nil || len(m.Transcripts) != 1 || len(m.TranscriptStyles) != 0 {
			t.Fatalf("private %s: %v, words %v styles %v", private, err, m.Transcripts, m.TranscriptStyles)
		}
		write := func(want string) {
			t.Helper()
			out, err := EncodePublishedManifest(m, inputs, 0)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(out.Main.JSON, &fields); err != nil || string(fields["x"]) != want {
				t.Fatalf("private %s, want %s: %v", fields["x"], want, err)
			}
		}
		inputs[0].TranscriptStyle = nil
		write(private)
		style := "clean"
		inputs[0].TranscriptStyle = &style
		write(private)
		m.X = nil
		write("")
	}
}

func TestStylesPreserveOpaqueSharedValues(t *testing.T) {
	style := "clean"
	inputs := []TranscriptInput{{ID: "a", Default: true, Body: sampleBody("spk_0", "words"), TranscriptStyle: &style}}
	for _, value := range []any{"future", nil, false, []any{1}} {
		for _, path := range [][]string{{}, {"recordingDetails"}, {"recordingDetails", "writingDown"}} {
			m := basePublishedManifest()
			domain := value
			for i := len(path) - 1; i >= 0; i-- {
				domain = map[string]any{path[i]: domain}
			}
			m.X = map[string]any{"gocassini.com": domain}
			out, err := EncodePublishedManifest(m, inputs, 0)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodePublishedManifest(out.Main.JSON)
			if err != nil {
				t.Fatal(err)
			}
			current, ok := got.X["gocassini.com"]
			for _, key := range path {
				parent, valid := current.(map[string]any)
				if !valid {
					t.Fatalf("lost parent for %q in %v: %#v", key, path, current)
				}
				current, ok = parent[key]
			}
			if !ok || !bytes.Equal(mustStyleJSON(t, current), mustStyleJSON(t, value)) {
				t.Errorf("opaque %v changed from %v to %v", path, value, current)
			}
			if got.TranscriptStyles["a"] != "" {
				t.Error("a style was inferred from opaque data")
			}
			shared := object(got.X, "gocassini.com")
			if shared["transcriptStylePayloads"] != nil || shared["transcriptStyles"] != nil {
				t.Errorf("orphaned default style in %v: %#v", path, shared)
			}
		}
	}
}

func TestOpaqueSharedStyleDoesNotResurrectAnOldAlternate(t *testing.T) {
	for _, shared := range []any{nil, "private", false, []any{1}} {
		native := map[string]any{"schema": 1, "meeting": map[string]any{},
			"transcriptStyles": map[string]any{"b": "clean", "c": "verbatim"}}
		m := Manifest{X: map[string]any{"codemyriad.io": native, "gocassini.com": shared},
			Transcripts: []TranscriptEntry{{ID: "a", Default: true}, {ID: "b"}, {ID: "c"}}}
		m.readStyles(false)
		if m.TranscriptStyles["b"] != "clean" || m.TranscriptStyles["c"] != "verbatim" {
			t.Fatal("invalid legacy fixture")
		}
		unsupported := ""
		m.writeStyles(m.Transcripts, []TranscriptInput{{ID: "b", TranscriptStyle: &unsupported}})
		m.readStyles(false)
		if m.TranscriptStyles["b"] != "" || m.TranscriptStyles["c"] != "verbatim" {
			t.Errorf("stale or lost alternate: %#v", m.TranscriptStyles)
		}
		if !reflect.DeepEqual(m.X["gocassini.com"], shared) || object(native, "transcriptStyles")["b"] != "clean" {
			t.Fatal("changed private data or mutated the caller")
		}
	}
}

func TestOpaqueLibraryValueSurvivesWritingSharedStyle(t *testing.T) {
	for _, opaque := range []any{nil, "private", false, []any{1}} {
		m := basePublishedManifest()
		m.X = map[string]any{"codemyriad.io": opaque}
		style := "clean"
		out, err := EncodePublishedManifest(m, []TranscriptInput{{ID: "a", Default: true, Body: sampleBody("spk_0", "ok"), TranscriptStyle: &style}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodePublishedManifest(out.Main.JSON)
		if err != nil {
			t.Fatal(err)
		}
		value, ok := got.X["codemyriad.io"]
		if !ok || !bytes.Equal(mustStyleJSON(t, value), mustStyleJSON(t, opaque)) || got.TranscriptStyles["a"] != "clean" {
			t.Errorf("private library or style lost: %#v", got.X)
		}
	}
}

func TestPortableSingleStyleAndOpaqueLibrary(t *testing.T) {
	future := map[string]any{"schema": 2, "transcriptStyles": map[string]any{"a": "verbatim"}, "meeting": map[string]any{"recordingDetails": map[string]any{"writingDown": map[string]any{"transcriptStyle": "verbatim"}}}}
	m := basePublishedManifest()
	m.X = map[string]any{"codemyriad.io": future}
	style := "clean"
	inputs := []TranscriptInput{{ID: "a", Default: true, Body: sampleBody("spk_0", "first"), TranscriptStyle: &style}}
	encode := func() Manifest {
		t.Helper()
		out, err := EncodePublishedManifest(m, inputs, 0)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodePublishedManifest(out.Main.JSON)
		if err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	m = encode()
	if got := m.TranscriptStyles["a"]; got != "clean" {
		t.Fatal(got)
	}
	if !bytes.Equal(mustStyleJSON(t, future), mustStyleJSON(t, m.X["codemyriad.io"])) {
		t.Fatal("changed a future Library")
	}
	if _, present := object(m.X, "gocassini.com")["transcriptStyles"]; present {
		t.Fatal("single version emitted a map")
	}
	inputs[0].Body = sampleBody("spk_0", "replacement")
	style = "verbatim"
	m = encode()
	if got := m.TranscriptStyles["a"]; got != "verbatim" {
		t.Fatal(got)
	}
	style = ""
	m = encode()
	if m.TranscriptStyles["a"] != "" {
		t.Fatal("same bytes from an unsupported decoder retained a style")
	}
	m.X = nil
	m.RecordingDetails = &RecordingDetails{WritingDown: &WritingDownDetails{TranscriptStyle: "verbatim"}}
	m = encode()
	if m.X != nil || len(m.TranscriptStyles) > 0 || m.RecordingDetails.WritingDown.TranscriptStyle != "" {
		t.Fatal("sanitized export leaked private style")
	}
}
