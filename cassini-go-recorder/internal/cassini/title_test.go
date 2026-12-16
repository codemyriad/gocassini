package cassini

import (
	"io"
	"path/filepath"
	"testing"
)

func TestBundleTitleOwnership(t *testing.T) {
	bundle, err := PrepareMeetingBundle(filepath.Join(t.TempDir(), "test.meeting"))
	if err != nil {
		t.Fatal(err)
	}
	save := bundleTitleWriter(bundle, "2026-03-11T00:00:00", io.Discard)
	if !save("") {
		t.Fatal("draft")
	}
	meta, err := readMeetingManifest(bundle.ManifestPath)
	if err != nil || meta.Title != "2026-03-11" || meta.TitleSource != "automatic" {
		t.Fatalf("%+v %v", meta, err)
	}
	if !save("Solar panels") {
		t.Fatal("refinement")
	}
	meta, err = readMeetingManifest(bundle.ManifestPath)
	if err != nil || meta.Title != "Solar panels" || meta.TitleDate != "" {
		t.Fatalf("%+v %v", meta, err)
	}
	for _, source := range []string{"user", ""} {
		meta.Title, meta.TitleSource = "Original", source
		if err := writeMeetingManifest(bundle, meta); err != nil {
			t.Fatal(err)
		}
		if save("Late result") || bundleTitleWriter(bundle, "", io.Discard)("New draft") {
			t.Fatal("overwrote original")
		}
	}
}

func TestNoLocalTitleDate(t *testing.T) {
	bundle, err := PrepareMeetingBundle(filepath.Join(t.TempDir(), "test.meeting"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []string{"", "2026-03-12T01:00:00Z", "2026-02-31T12:00:00"} {
		save := bundleTitleWriter(bundle, stamp, io.Discard)
		if !save("") {
			t.Fatal("blocked refinement")
		}
		meta, err := readMeetingManifest(bundle.ManifestPath)
		if err != nil || meta.Title != "" || meta.TitleSource != "" || meta.TitleDate != "" {
			t.Fatalf("%+v %v", meta, err)
		}
	}
	meta, err := readMeetingManifest(bundle.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	meta.TitleSource = "external"
	if err := writeMeetingManifest(bundle, meta); err != nil {
		t.Fatal(err)
	}
	if bundleTitleWriter(bundle, "", io.Discard)("Late result") {
		t.Fatal("ignored external ownership")
	}
}

func TestPackTitleOwnership(t *testing.T) {
	requireFFMediaTools(t)
	dir := t.TempDir()
	root := writeAnnotateBundle(t, dir, "meeting", 0)
	b := MeetingBundle{RootDir: root, ManifestPath: filepath.Join(root, "cassini.json")}
	meta, err := readMeetingManifest(b.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	meta.Title, meta.TitleDate, meta.TitleSource = "2026-03-11", "2026-03-11", "automatic"
	if err := writeMeetingManifest(b, meta); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, title, source string
		args                []string
	}{
		{"auto", "Board room · 2026-03-11", "automatic", []string{"--room-name", " Board  room "}},
		{"import", "Original", "user", []string{"--title", "Original"}},
	} {
		out := packAnnotateBundle(t, root, filepath.Join(dir, tc.name+".opus"), tc.args...)
		m := decodePortableManifestFromOpus(t, out).Meeting
		if m.Title != tc.title || m.TitleSource != tc.source || readOpusTitleTag(t, out) != tc.title {
			t.Fatalf("%+v", m)
		}
	}
	meta.Title, meta.TitleDate = "  ", ""
	if err := writeMeetingManifest(b, meta); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "blank.opus")
	if err := packMeetingBundle(t.Context(), root, out, portablePackOptions{Title: "  ", RoomName: "Board room"}); err != nil {
		t.Fatal(err)
	}
	if m := decodePortableManifestFromOpus(t, out).Meeting; m.Title != "Board room" || m.TitleSource != "" {
		t.Fatalf("%+v", m)
	}
}
