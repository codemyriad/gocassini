package operator

import "testing"

func TestATopicEditIsPlannedFieldByField(t *testing.T) {
	str := func(s string) *string { return &s }
	merged := "tag_into"
	row := topicLibraryRow{TagID: "tag_x", Label: "Hiring", Definition: "Recruiting.", DefinitionSHA: topicDefinitionSHA("Recruiting."), Color: str("teal"), Status: topicStatusActive, Revision: 3}
	retired := row
	retired.Status, retired.MergedInto = topicStatusRetired, &merged
	for _, c := range []struct {
		name    string
		row     topicLibraryRow
		in      topicRequest
		kind    string
		rescore bool
		check   func(topicLibraryRow) bool
	}{
		{"nothing differs", row, topicRequest{Label: str(" Hiring "), Color: str("teal"), Definition: str("Recruiting.")}, "", false, nil},
		{"a new name", row, topicRequest{Label: str(" Hiring now ")}, "edit", false, func(a topicLibraryRow) bool { return a.Label == "Hiring now" }},
		{"a new icon", row, topicRequest{Icon: str("star")}, "edit", false, func(a topicLibraryRow) bool { return a.Icon != nil && *a.Icon == "star" }},
		{"a new definition", row, topicRequest{Label: str("Jobs"), Definition: str(" Open roles. ")}, "definition", true, func(a topicLibraryRow) bool {
			return a.Definition == "Open roles." && a.DefinitionSHA == topicDefinitionSHA("Open roles.") && a.Label == "Jobs"
		}},
		{"a retirement", row, topicRequest{Status: str(topicStatusRetired)}, "retire", false, func(a topicLibraryRow) bool { return a.Status == topicStatusRetired }},
		{"a restore", retired, topicRequest{Status: str(topicStatusActive)}, "restore", true, func(a topicLibraryRow) bool { return a.Status == topicStatusActive && a.MergedInto == nil }},
		{"a restore with a new definition", retired, topicRequest{Status: str(topicStatusActive), Definition: str("New.")}, "definition", true, nil},
		{"a retirement with a new name", row, topicRequest{Label: str("Old hiring"), Status: str(topicStatusRetired)}, "retire", false, nil},
	} {
		after, kind, rescore := planTopicEdit(c.row, c.in)
		if kind != c.kind || rescore != c.rescore {
			t.Errorf("%s: kind %q rescore %v, want %q %v", c.name, kind, rescore, c.kind, c.rescore)
		}
		if c.check != nil && !c.check(after) {
			t.Errorf("%s: after %+v", c.name, after)
		}
		if after.Revision != c.row.Revision || after.TagID != c.row.TagID {
			t.Errorf("%s: the revision and id are the caller's to set: %+v", c.name, after)
		}
	}
}
