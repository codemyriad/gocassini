package zirmeto

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"zirmeto-nc/internal/inspect"
)

// `zirmeto-nc topics help` is the written form of the contract with
// zirmeto-operator: it names every field the commands write, every event
// they print, and every reason behind exit 5. A field added to one of the
// output types must be described there.
func TestTopicsUsageNamesTheWholeContract(t *testing.T) {
	var usage bytes.Buffer
	printTopicsUsage(&usage)
	text := usage.String()
	for _, v := range []any{topicsPassagesHeader{}, topicsPassageLine{}, topicsVectorsHeader{}, topicsVectorLine{}, topicsTextInput{}} {
		typ := reflect.TypeOf(v)
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if name == "" || !strings.Contains(text, `"`+name+`"`) {
				t.Errorf("the usage does not name %s.%s (%q)", typ.Name(), typ.Field(i).Name, name)
			}
		}
	}
	for _, event := range []string{
		`{"unchanged":true, "embedKey", "speakerTermHashes"}`,
		`{"tooLong": "<id>", "tokens": N}`,
		`{"locked":true}`,
		`{"count":N}`,
	} {
		if !strings.Contains(strings.Join(strings.Fields(text), " "), event) {
			t.Errorf("the usage does not show the event %s", event)
		}
	}
	for _, flag := range []string{"--input", "--words", "--out", "--known-key", "--in", "--skip-too-long", "--threads", "--model-dir"} {
		if !strings.Contains(text, flag) {
			t.Errorf("the usage does not name %s", flag)
		}
	}
	reasons := []string{"transcript-has-no-words"}
	for _, err := range []error{inspect.ErrTranscriptIntegrity, inspect.ErrUnsupportedFormat, inspect.ErrNoDefaultTranscript, inspect.ErrNotPortableMeeting, errTopicsWordsFile} {
		reason := topicsTranscriptReason(fmt.Errorf("read: %w", err))
		if reason == "" {
			t.Fatalf("%v has no reason", err)
		}
		reasons = append(reasons, reason)
	}
	for _, reason := range reasons {
		if !strings.Contains(text, reason) {
			t.Errorf("the usage does not name the exit 5 reason %s", reason)
		}
	}
}
