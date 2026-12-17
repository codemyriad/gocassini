package portable

import "maps"

func defaultWordsID(entries []TranscriptEntry) string {
	for _, e := range entries {
		if e.Default {
			return e.ID
		}
	}
	if len(entries) > 0 {
		return entries[0].ID
	}
	return ""
}

func object(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func knownStyle(value any) string {
	if value == "clean" || value == "verbatim" {
		return value.(string)
	}
	return ""
}

func (m *Manifest) readStyles() {
	private := object(m.X, "codemyriad.io")
	writing := object(object(object(private, "meeting"), "recordingDetails"), "writingDown")
	styles := object(private, "transcriptStyles")
	defaultID := defaultWordsID(m.Transcripts)
	m.TranscriptStyles = map[string]string{}
	for _, e := range m.Transcripts {
		style := knownStyle(styles[e.ID])
		if e.ID == defaultID {
			style = knownStyle(writing["transcriptStyle"])
		}
		if style != "" {
			m.TranscriptStyles[e.ID] = style
		}
	}
}

// Copy only the objects we edit. The caller's old default and unrelated
// extension members must survive even if encoding or publication fails.
func (m *Manifest) writeStyles(entries []TranscriptEntry) {
	// A sanitized re-export has explicitly discarded the extension.
	if len(m.Transcripts) > 0 && m.X == nil {
		return
	}
	id := defaultWordsID(entries)
	styles := map[string]any{}
	for _, e := range entries {
		if style := knownStyle(m.TranscriptStyles[e.ID]); style != "" {
			styles[e.ID] = style
		}
	}
	// A freshly built bundle has no previous index. Its primary decoder
	// supplied the default style together with its recognition profile.
	if m.RecordingDetails != nil && m.RecordingDetails.WritingDown != nil {
		details := *m.RecordingDetails
		writing := *details.WritingDown
		if len(m.Transcripts) == 0 {
			if style := knownStyle(writing.TranscriptStyle); style != "" {
				styles[id] = style
			}
		}
		// Never duplicate the private style in public recording details.
		writing.TranscriptStyle = ""
		details.WritingDown = &writing
		m.RecordingDetails = &details
	}
	if len(styles) == 0 && object(m.X, "codemyriad.io") == nil {
		return
	}
	m.X = maps.Clone(m.X)
	if m.X == nil {
		m.X = map[string]any{}
	}
	private := cloneChild(m.X, "codemyriad.io")
	delete(private, "transcriptStyles")
	if len(entries) > 1 && len(styles) > 0 {
		private["transcriptStyles"] = styles
	}
	if styles[id] != nil || object(object(object(private, "meeting"), "recordingDetails"), "writingDown") != nil {
		writing := cloneChild(cloneChild(cloneChild(private, "meeting"), "recordingDetails"), "writingDown")
		delete(writing, "transcriptStyle")
		if styles[id] != nil {
			writing["transcriptStyle"] = styles[id]
			if len(m.Transcripts) == 0 && m.RecordingDetails != nil && m.RecordingDetails.WritingDown != nil && m.RecordingDetails.WritingDown.RecognitionProfile != "" {
				writing["recognitionProfile"] = m.RecordingDetails.WritingDown.RecognitionProfile
			}
		}
	}
}

func cloneChild(parent map[string]any, key string) map[string]any {
	child := maps.Clone(object(parent, key))
	if child == nil {
		child = map[string]any{}
	}
	parent[key] = child
	return child
}
