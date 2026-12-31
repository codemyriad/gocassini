package portable

import (
	"encoding/json"
	"maps"
)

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

// Do not replace an existing private value of a different type, even JSON null.
func opaqueChild(parent map[string]any, key string) bool {
	_, exists := parent[key]
	return exists && object(parent, key) == nil
}

func knownStyle(value any) string {
	if value == "clean" || value == "verbatim" {
		return value.(string)
	}
	return ""
}

// Library schema 1 is the only version we understand. Preserve a newer
// application's domain in its entirety, even if it uses similar field names.
func libraryStyles(x map[string]any) map[string]any {
	native := object(x, "codemyriad.io")
	switch native["schema"] {
	case json.Number("1"), float64(1), 1:
		return native
	default:
		return nil
	}
}

// A native write-down owns all styles, even if an older writer omitted
// transcriptStyle. Portable files need no Library session or timing metadata.
func (m *Manifest) readStyles(allEmpty bool) {
	m.TranscriptStyles = map[string]string{}
	native := libraryStyles(m.X)
	if _, present := m.X["codemyriad.io"]; present && allEmpty {
		if object(object(native, "meeting"), "transcript")["status"] != "done" {
			return
		}
	}
	details := object(object(native, "meeting"), "recordingDetails")
	shared := object(m.X, "gocassini.com")
	_, hasNative := details["writingDown"]
	_, hasShared := shared["transcriptStylePayloads"]
	domain := native
	if !hasNative && hasShared {
		details = object(shared, "recordingDetails")
		domain = shared
	}
	writing := object(details, "writingDown")
	_, hasDigests := domain["transcriptStylePayloads"]
	_, hasID := writing["transcriptId"]
	bound := allEmpty || hasDigests || hasID
	styles := object(domain, "transcriptStyles")
	digests := object(domain, "transcriptStylePayloads")
	defaultID := defaultWordsID(m.Transcripts)
	for _, e := range m.Transcripts {
		if bound && (!sha256HexRE.MatchString(e.PayloadRef.SHA256) || digests[e.ID] != e.PayloadRef.SHA256) {
			continue
		}
		style := knownStyle(styles[e.ID])
		if e.ID == defaultID {
			if bound && writing["transcriptId"] != e.ID {
				continue
			}
			style = knownStyle(writing["transcriptStyle"])
		}
		if style != "" {
			m.TranscriptStyles[e.ID] = style
		}
	}
}

func hasIndexedWords(entries []TranscriptEntry) bool {
	for _, e := range entries {
		if e.WordCount > 0 {
			return true
		}
	}
	return false
}

// The index can omit counts or contain stale ones. A re-encoded body
// supersedes its hint only if both id and digest match the original.
// Appending a new version cannot promote an old placeholder into a result.
func originalHasWords(original, entries []TranscriptEntry) bool {
	reencoded := make(map[string]TranscriptEntry, len(entries))
	for _, e := range entries {
		reencoded[e.ID] = e
	}
	for _, prev := range original {
		count := prev.WordCount
		if e, ok := reencoded[prev.ID]; ok && prev.PayloadRef.SHA256 != "" && prev.PayloadRef.SHA256 == e.PayloadRef.SHA256 {
			count = e.WordCount
		}
		if count > 0 {
			return true
		}
	}
	return false
}

// A re-export can preserve styles for unchanged bodies. A new response must
// carry its own style, even when it replaces an existing version with the same id.
func (m *Manifest) stylesFor(entries []TranscriptEntry, inputs []TranscriptInput) (map[string]any, map[string]any) {
	old := make(map[string]string, len(m.Transcripts))
	for _, e := range m.Transcripts {
		old[e.ID] = e.PayloadRef.SHA256
	}
	prior := m.TranscriptStyles
	if len(old) > 0 {
		words := originalHasWords(m.Transcripts, entries)
		if words != hasIndexedWords(m.Transcripts) {
			checked := *m
			checked.readStyles(!words)
			prior = checked.TranscriptStyles
		}
	}
	supplied := map[string]string{}
	if len(old) == 0 && m.RecordingDetails != nil && m.RecordingDetails.WritingDown != nil {
		supplied[defaultWordsID(entries)] = m.RecordingDetails.WritingDown.TranscriptStyle
	}
	for _, in := range inputs {
		if in.Role != RoleDisplay && in.TranscriptStyle != nil {
			supplied[in.ID] = *in.TranscriptStyle
		}
	}
	styles, digests := map[string]any{}, map[string]any{}
	for _, e := range entries {
		value, ok := supplied[e.ID]
		if !ok && (len(old) == 0 || old[e.ID] == e.PayloadRef.SHA256) {
			value = prior[e.ID]
		}
		if style := knownStyle(value); style != "" {
			styles[e.ID], digests[e.ID] = style, e.PayloadRef.SHA256
		}
	}
	return styles, digests
}

// Copy only the objects we edit. The caller's prior result must survive
// even when encoding or publication fails.
func (m *Manifest) writeStyles(entries []TranscriptEntry, inputs []TranscriptInput) {
	styles, digests := m.stylesFor(entries, inputs)
	// Never duplicate the private style in public recording details.
	if m.RecordingDetails != nil && m.RecordingDetails.WritingDown != nil {
		details := *m.RecordingDetails
		writing := *details.WritingDown
		writing.TranscriptStyle = ""
		details.WritingDown = &writing
		m.RecordingDetails = &details
	}
	if len(m.opaqueX) > 0 || (len(m.Transcripts) > 0 && m.X == nil) {
		return // opaque private data or an explicitly sanitized export
	}
	native := libraryStyles(m.X)
	shared := object(m.X, "gocassini.com")
	nativeDetails := object(object(native, "meeting"), "recordingDetails")
	_, hasNative := nativeDetails["writingDown"]
	_, hasNativeStyles := native["transcriptStyles"]
	_, hasNativeBindings := native["transcriptStylePayloads"]
	sharedDetails := object(shared, "recordingDetails")
	sharedWriting := object(sharedDetails, "writingDown")
	_, hasSharedBindings := shared["transcriptStylePayloads"]
	_, hasSharedVersions := shared["transcriptStyles"]
	_, hasSharedDefault := sharedWriting["transcriptStyle"]
	_, hasSharedID := sharedWriting["transcriptId"]
	hasSharedStyles := hasSharedBindings || hasSharedVersions || hasSharedDefault || hasSharedID
	if len(styles) == 0 && !hasNative && !hasNativeStyles && !hasNativeBindings && !hasSharedStyles {
		return
	}
	m.X = maps.Clone(m.X)
	if m.X == nil {
		m.X = map[string]any{}
	}
	id := defaultWordsID(entries)
	if !hasNative && opaqueChild(m.X, "gocassini.com") {
		if hasNativeStyles || hasNativeBindings {
			m.pruneLegacyStyles(entries, styles, digests)
		}
		return
	}
	// The default can only be read from its write-down. Do not leave an
	// orphaned binding when an opaque value prevents writing that record.
	if (hasNative && opaqueChild(nativeDetails, "writingDown")) ||
		(!hasNative && (opaqueChild(shared, "recordingDetails") || opaqueChild(sharedDetails, "writingDown"))) {
		delete(styles, id)
		delete(digests, id)
	}
	if hasNative {
		private := cloneChild(m.X, "codemyriad.io")
		setVersionStyles(private, len(entries), styles, digests)
		details := cloneChild(cloneChild(private, "meeting"), "recordingDetails")
		if object(details, "writingDown") != nil {
			writing := cloneChild(details, "writingDown")
			delete(writing, "transcriptStyle")
			delete(writing, "transcriptId")
			if styles[id] != nil {
				writing["transcriptStyle"] = styles[id]
				writing["transcriptId"] = id
			}
		}
	} else if hasNativeStyles || hasNativeBindings {
		private := cloneChild(m.X, "codemyriad.io")
		delete(private, "transcriptStyles")
		delete(private, "transcriptStylePayloads")
	}
	if !hasSharedStyles && (hasNative || len(styles) == 0) {
		return
	}
	shared = cloneChild(m.X, "gocassini.com")
	if hasSharedStyles {
		clearSharedStyles(shared)
	}
	if !hasNative && len(styles) > 0 {
		setVersionStyles(shared, len(entries), styles, digests)
		if styles[id] != nil {
			writing := cloneChild(cloneChild(shared, "recordingDetails"), "writingDown")
			writing["transcriptId"], writing["transcriptStyle"] = id, styles[id]
		}
	}
	if len(shared) == 0 {
		delete(m.X, "gocassini.com")
	}
}

// A legacy map is readable without a write-down when the shared domain is
// opaque. Keep only unchanged alternate claims. Never create a new one here.
func (m *Manifest) pruneLegacyStyles(entries []TranscriptEntry, styles, digests map[string]any) {
	private := cloneChild(m.X, "codemyriad.io")
	legacy := object(private, "transcriptStyles")
	id := defaultWordsID(entries)
	for key, style := range styles {
		if key == id || legacy[key] != style || m.TranscriptStyles[key] != style {
			delete(styles, key)
			delete(digests, key)
		}
	}
	if _, bound := private["transcriptStylePayloads"]; !bound {
		digests = nil
	}
	setVersionStyles(private, len(entries), styles, digests)
}

func setVersionStyles(domain map[string]any, count int, styles, digests map[string]any) {
	delete(domain, "transcriptStyles")
	delete(domain, "transcriptStylePayloads")
	if len(digests) > 0 {
		domain["transcriptStylePayloads"] = digests
	}
	if count > 1 && len(styles) > 0 {
		domain["transcriptStyles"] = styles
	}
}

func clearSharedStyles(shared map[string]any) {
	delete(shared, "transcriptStyles")
	delete(shared, "transcriptStylePayloads")
	if object(object(shared, "recordingDetails"), "writingDown") == nil {
		return
	}
	details := cloneChild(shared, "recordingDetails")
	writing := cloneChild(details, "writingDown")
	delete(writing, "transcriptStyle")
	delete(writing, "transcriptId")
	if len(writing) == 0 {
		delete(details, "writingDown")
	}
	if len(details) == 0 {
		delete(shared, "recordingDetails")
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
