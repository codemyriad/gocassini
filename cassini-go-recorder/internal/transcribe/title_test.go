package transcribe

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecurringTopics(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"okay thank you, I think we should. Okay thank you, I think we should.", ""},
		{"allora sì va bene diciamo, allora sì va bene diciamo.", ""},
		{"[00:03] Mario Rossi: l’energia solare e AI safety.\nMario Rossi: dell'ENERGIA solare, AI Safety.", "energia solare · AI safety"},
		{"Blue boat, red train, Blue boat, red train, RED TRAIN", "red train · Blue boat"},
		{"Cloud budget review. cloud budget review. team lunch, team lunch.", "Cloud budget · team lunch"},
		{"release, budget. release, budget. release and budget. release and budget.", ""},
		{"we're late. we're late. echo echo echo. !!!", ""},
		{"API gateway, api gateway. Foo-bar systems. foo-bar systems.", "API gateway · Foo-bar systems"},
	} {
		if got := recurringTopics([]Segment{{Text: tc.text}}, "en"); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.text, got, tc.want)
		}
	}
	if got := recurringTopics([]Segment{{Text: "cloud"}, {Text: "storage"}, {Text: "cloud"}, {Text: "storage"}}, "en"); got != "" {
		t.Fatal(got)
	}
}

func TestTopicLanguageAndFiller(t *testing.T) {
	for _, tc := range []struct{ lang, text, want string }{
		{"de", "we discuss solar panels and solar panels", ""},
		{"fr", "je pense que nous devons, je pense que nous devons", ""},
		{"es", "creo que podemos, creo que podemos", ""},
		{"", "ich glaube wir müssen, ich glaube wir müssen", ""},
		{"und", "je pense que nous devons, je pense que nous devons", ""},
		{"", "creo que podemos, creo que podemos", ""},
		{"", "creo que con la empresa, creo que con la empresa", ""},
		{"", "je pense que la réunion, je pense que la réunion", ""},
		{"", "ik denk dat we moeten, ik denk dat we moeten", ""},
		{"", "oggi noi parliamo di energia solare e di energia solare", "energia solare"},
		{"", "Hai visto il budget marketing per il sito nuovo? Sì, ho fatto i conti. " +
			"Il budget marketing non è cambiato, ma per il sito nuovo serve più tempo.", "budget marketing · sito nuovo"},
		{"und", "Perché non hai mandato il file grande? Ho provato, ma il file grande è troppo pesante.", "file grande"},
		{"und", "you and the solar panels solar panels " + strings.Repeat("echo ", 18), "solar panels"},
		{"und", "you and the solar panels solar panels " + strings.Repeat("echo ", 19), ""},
		{"und", "we discuss solar panels and solar panels", "solar panels"},
		{"it-IT", "energia solare, energia solare", "energia solare"},
		{"en", "next week five minutes last week couple days John Smith. next week five minutes last week couple days John Smith.", ""},
		{"it", "settimana prossima cinque minuti. settimana prossima cinque minuti.", ""},
		{"en", strings.Repeat("okay ", 1000) + "solar panels, solar panels", ""},
	} {
		if got := recurringTopics([]Segment{{Text: tc.text}}, tc.lang); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.lang, got, tc.want)
		}
	}
}

func TestRecurringTopicsLongInput(t *testing.T) {
	for _, n := range []int{5000, 10000} {
		segments := make([]Segment, n)
		for i := range segments {
			segments[i].Text = "okay so we should discuss solar panels and solar panels"
		}
		if got := recurringTopics(segments, ""); got != "solar panels" {
			t.Fatal(got)
		}
	}
}

func TestTitleAfterTranscriptionWithoutSummary(t *testing.T) {
	requireFFMediaTools(t)
	stubModelEnsurers(t)
	words := fixedTimedWords(12)
	for i := range words {
		words[i].Text = []string{"solar", "panels", "and"}[i%3]
	}
	registerFixedBackend(t, "title-stub", words)
	for _, refine := range []bool{false, true} {
		var titles []string
		cfg := BuildConfig{
			Backend: "title-stub", Device: "cpu", ModelID: "stub-model", CacheDir: t.TempDir(), NumThreads: 1,
			SummaryLLM: LLMConfig{Disabled: true},
			SaveTitle:  func(topic string) bool { titles = append(titles, topic); return true },
		}
		want := []string{"solar panels"}
		if refine {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"Solar panel installation"}}]}`)
			}))
			defer server.Close()
			cfg.TitleLLM = LLMConfig{Model: "installed", BaseURL: server.URL}
			want = append(want, "Solar panel installation")
		}
		if err := BuildMeetingArtifact(t.Context(), filepath.Join("..", "..", "..", "harness", "media", "parakeet-smoke.mkv"), t.TempDir(), cfg, io.Discard); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(titles, want) {
			t.Fatalf("titles %q, want %q", titles, want)
		}
	}
}

func TestTitleModelRequiresExplicitLoopback(t *testing.T) {
	t.Setenv("LLM_BASE_URL", "http://127.0.0.1:8080")
	t.Setenv("LLM_MODEL", "shared")
	t.Setenv("CASSINI_TITLE_MODEL", "")
	t.Setenv("CASSINI_TITLE_BASE_URL", "")
	if localTitleModel(DefaultBuildConfig().TitleLLM) {
		t.Fatal("inherited shared config")
	}
	t.Setenv("CASSINI_TITLE_BASE_URL", "http://127.0.0.1:8080/v1")
	if localTitleModel(DefaultBuildConfig().TitleLLM) {
		t.Fatal("missing model")
	}
	t.Setenv("CASSINI_TITLE_MODEL", "installed")
	if !localTitleModel(DefaultBuildConfig().TitleLLM) {
		t.Fatal("explicit model ignored")
	}
	for _, base := range []string{"", "https://example.com", "http://127.0.0.1@example.com", "http://192.168.1.1", "file:///tmp/llm"} {
		if localTitleModel(LLMConfig{BaseURL: base, Model: "installed"}) {
			t.Fatal(base)
		}
	}
}

func TestCleanTitleReply(t *testing.T) {
	for _, reply := range []string{"<think>still thinking", "Thinking Process: choose words", "Meeting summary", "MEETING NOTES.", "Sintesi della riunione"} {
		if got := cleanTitleReply(reply); got != "" {
			t.Errorf("%q became %q", reply, got)
		}
	}
}

func TestLocalRefinement(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good/chat/completions":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), "solar panels") || !strings.Contains(string(b), "installed") ||
				!strings.Contains(string(b), `"chat_template_kwargs":{"enable_thinking":false}`) || !strings.Contains(string(b), `"max_tokens":42`) {
				t.Errorf("request %s", b)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"<think>private\nthoughts</think>\nSolar panel deployment"},"finish_reason":"stop"}]}`)
		case "/oversized/chat/completions":
			fmt.Fprint(w, strings.Repeat(" ", 65536), `{"choices":[{"message":{"content":"Solar panel deployment"}}]}`)
		case "/redirect/chat/completions":
			http.Redirect(w, r, "/good/chat/completions", 307)
		case "/truncated/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Solar panel"},"finish_reason":"length"}]}`)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Title\nexplanation"}}]}`)
		}
	}))
	defer server.Close()
	for path, want := range map[string]string{"good": "Solar panel deployment", "oversized": "", "redirect": "", "truncated": "", "bad": ""} {
		t.Setenv("CASSINI_TITLE_MODEL", "installed")
		t.Setenv("CASSINI_TITLE_BASE_URL", server.URL+"/"+path)
		t.Setenv("CASSINI_TITLE_MAX_TOKENS", "42")
		cfg := DefaultBuildConfig().TitleLLM
		if got := refineTitle(t.Context(), cfg, []Segment{{Text: "solar panels"}}, "en", "solar panels"); got != want {
			t.Errorf("%s: got %q", path, got)
		}
	}
}
