package talk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zirmeto-nc/pkg/core/session"
	"zirmeto-nc/pkg/core/store"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

func TestSessionArtifactBootAndClose(t *testing.T) {
	tmp := t.TempDir()
	finalOutput := filepath.Join(tmp, "meeting.mkv")
	artifact, err := newSessionCaptureArtifact(finalOutput, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	if artifact == nil {
		t.Fatalf("expected artifact")
	}

	if _, err := os.Stat(artifact.sessionPath); err != nil {
		t.Fatalf("session metadata missing: %v", err)
	}
	if _, err := os.Stat(artifact.eventsPath); err != nil {
		t.Fatalf("events log missing: %v", err)
	}
	summary := artifact.summary()
	if !summary.Enabled {
		t.Fatal("expected artifact enabled")
	}

	if err := artifact.close(); err != nil {
		t.Fatalf("close artifact: %v", err)
	}
}

func TestSessionArtifactUsesAnchoredMonotonicTimelineAcrossStreams(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "anchored-timeline.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	monoBaseNS := uint64(artifact.monoOrigin.UnixNano())
	if got := artifact.sessionMeta.StartedMonoNS; got != monoBaseNS {
		t.Fatalf("started monotonic timestamp lost its Unix-ns anchor: got=%d want=%d", got, monoBaseNS)
	}
	wallStart, err := time.Parse(time.RFC3339Nano, artifact.sessionMeta.StartedWallUTC)
	if err != nil {
		t.Fatalf("parse started wall time: %v", err)
	}
	if wallStart.UnixNano() != artifact.monoOrigin.UnixNano() {
		t.Fatalf("wall start was not preserved separately: got=%s origin=%s", wallStart, artifact.monoOrigin)
	}
	if uint64(wallStart.UnixNano()) != artifact.sessionMeta.StartedMonoNS {
		t.Fatalf("wall and monotonic anchors disagree: wall=%d mono=%d", wallStart.UnixNano(), artifact.sessionMeta.StartedMonoNS)
	}

	desc := trackDescriptor{
		kind:      "audio",
		codec:     "audio/opus",
		clockRate: 48000,
	}
	desc.mid = "first"
	firstID, err := artifact.openStream("sid-1", "user-1", "Alice", desc, 1001, 111, artifact.monoOrigin.Add(2*time.Second))
	if err != nil {
		t.Fatalf("open first stream: %v", err)
	}
	desc.mid = "second"
	secondID, err := artifact.openStream("sid-2", "user-2", "Bob", desc, 1002, 111, artifact.monoOrigin.Add(5*time.Second))
	if err != nil {
		t.Fatalf("open second stream: %v", err)
	}

	artifact.mu.Lock()
	streams := append([]session.PacketStream(nil), artifact.sessionMeta.PacketStreams...)
	logicalTracks := append([]session.LogicalTrack(nil), artifact.sessionMeta.LogicalTracks...)
	artifact.mu.Unlock()
	if len(streams) != 2 || len(logicalTracks) != 2 {
		t.Fatalf("unexpected timeline metadata: streams=%d logical_tracks=%d", len(streams), len(logicalTracks))
	}
	if got, want := streams[0].StartMonoNS, monoBaseNS+uint64(2*time.Second); got != want {
		t.Fatalf("first stream start: got=%d want=%d", got, want)
	}
	if got, want := streams[1].StartMonoNS-streams[0].StartMonoNS, uint64(3*time.Second); got != want {
		t.Fatalf("cross-stream offset changed: got=%d want=%d", got, want)
	}
	if logicalTracks[0].CreatedMonoNS != streams[0].StartMonoNS || logicalTracks[1].CreatedMonoNS != streams[1].StartMonoNS {
		t.Fatalf("logical-track creation times do not share stream timeline: tracks=%v streams=%v", logicalTracks, streams)
	}
	// CI/rejoin tooling records phase boundaries as Unix nanoseconds outside the
	// recorder process. The stable session clock must remain comparable to them.
	externalBoundaryNS := monoBaseNS + uint64(4*time.Second)
	if streams[0].StartMonoNS >= externalBoundaryNS || streams[1].StartMonoNS <= externalBoundaryNS {
		t.Fatalf("external boundary did not separate streams: boundary=%d streams=%v", externalBoundaryNS, streams)
	}

	packet := &rtp.Packet{
		Header:  rtp.Header{SequenceNumber: 1, Timestamp: 960, SSRC: 1002, PayloadType: 111},
		Payload: []byte{0x01, 0x02},
	}
	// Write the later observation first. Each stream must still retain its
	// true position on the common session clock, rather than inheriting a
	// process/write-order timestamp from another stream.
	if err := artifact.writeRTP(secondID, packet, artifact.monoOrigin.Add(7*time.Second)); err != nil {
		t.Fatalf("write second stream: %v", err)
	}
	packet.SSRC = 1001
	if err := artifact.writeRTP(firstID, packet, artifact.monoOrigin.Add(6*time.Second)); err != nil {
		t.Fatalf("write first stream: %v", err)
	}
	if err := artifact.closeStream(firstID, "test", artifact.monoOrigin.Add(8*time.Second)); err != nil {
		t.Fatalf("close first stream: %v", err)
	}
	if err := artifact.closeStream(secondID, "test", artifact.monoOrigin.Add(8*time.Second)); err != nil {
		t.Fatalf("close second stream: %v", err)
	}

	readRecv := func(streamID string) uint64 {
		t.Helper()
		reader, openErr := store.OpenReader(filepath.Join(artifact.streamsDir, streamID+".rtplog"))
		if openErr != nil {
			t.Fatalf("open %s: %v", streamID, openErr)
		}
		defer func() { _ = reader.Close() }()
		record, readErr := reader.Next()
		if readErr != nil {
			t.Fatalf("read %s: %v", streamID, readErr)
		}
		return record.RecvMonoNS
	}
	firstRecv := readRecv(firstID)
	secondRecv := readRecv(secondID)
	if got, want := secondRecv-firstRecv, uint64(time.Second); got != want {
		t.Fatalf("cross-stream receive offset changed by write order: got=%d want=%d", got, want)
	}
}

func TestSessionArtifactMonotonicMappingUsesElapsedTime(t *testing.T) {
	// time.Now and Add retain Go's hidden monotonic reading. This is the same
	// shape as production arrival timestamps and makes Sub immune to a wall
	// clock correction while the anchor remains Unix-ns compatible.
	origin := time.Now()
	monoBaseNS := uint64(origin.UnixNano())
	artifact := &sessionCaptureArtifact{monoOrigin: origin, monoBaseNS: monoBaseNS}
	if got, want := artifact.monoNS(origin.Add(1250*time.Millisecond)), monoBaseNS+uint64(1250*time.Millisecond); got != want {
		t.Fatalf("elapsed monotonic mapping: got=%d want=%d", got, want)
	}
	if got := artifact.monoNS(origin.Add(-time.Second)); got != monoBaseNS {
		t.Fatalf("pre-origin timestamp should use the session anchor: got=%d want=%d", got, monoBaseNS)
	}
}

func TestSessionArtifactHelpers(t *testing.T) {
	if got := sanitizeSessionPathPart("a/b\\c"); got != "a_b_c" {
		t.Fatalf("sanitize session path part: got=%q", got)
	}
	if got := parseFmtp("maxplaybackrate=64000;stereo=1"); got["maxplaybackrate"] != "64000" || got["stereo"] != "1" {
		t.Fatalf("parseFmtp got=%v", got)
	}
	if got := logicalTrackKey("sid-1", "Video", "stream", ""); got == "" {
		t.Fatalf("expected logicalTrackKey")
	}
	if got := inferSource("audio"); got != "audio" {
		t.Fatalf("inferSource audio: got=%q", got)
	}
	if got := inferSource("video"); got != "camera" {
		t.Fatalf("inferSource video: got=%q", got)
	}
}

func TestSessionArtifactStreamCloseBuildsIndex(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "recording.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}

	if _, err := os.Stat(artifact.eventsPath); err != nil {
		t.Fatalf("expected events file: %v", err)
	}

	streamID := "s_000001"
	streamPath := filepath.Join(artifact.streamsDir, streamID+".rtplog")
	header := store.StreamHeader{
		StreamID:    streamID,
		Codec:       "audio/opus",
		ClockRate:   48000,
		Direction:   "recvonly",
		StartMonoNS: uint64(time.Now().UnixNano()),
	}
	w, err := store.NewWriter(streamPath, header)
	if err != nil {
		t.Fatalf("create writer: %v", err)
	}
	artifact.streams[streamID] = &sessionCaptureStream{
		kind: "audio",
		stream: session.PacketStream{
			StreamID: streamID,
		},
		writer:    w,
		logPath:   streamPath,
		indexPath: streamPath + ".idx",
	}
	artifact.mu.Lock()
	artifact.sessionMeta.PacketStreams = append(artifact.sessionMeta.PacketStreams, session.PacketStream{
		StreamID: streamID,
	})
	artifact.mu.Unlock()

	pkt := &rtp.Packet{
		Header: rtp.Header{
			SequenceNumber: 1,
			Timestamp:      1000,
			SSRC:           1234,
		},
		Payload: []byte{0x01, 0x02},
	}
	if err := artifact.writeRTP(streamID, pkt, time.Now()); err != nil {
		t.Fatalf("write packet: %v", err)
	}
	if err := artifact.closeStream(streamID, "test", time.Now()); err != nil {
		t.Fatalf("close stream: %v", err)
	}

	reader, err := store.OpenReader(streamPath)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	if _, err := reader.Next(); err != nil {
		t.Fatalf("read first record: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close reader: %v", err)
	}

	if _, err := os.Stat(streamPath + ".idx"); err != nil {
		t.Fatalf("expected idx file: %v", err)
	}

	summary := artifact.summary()
	if summary.ActiveStreamCount != 0 {
		t.Fatalf("expected no active streams, got=%d", summary.ActiveStreamCount)
	}
	if summary.PacketCount != 1 {
		t.Fatalf("expected one packet, got=%d", summary.PacketCount)
	}

	data, err := os.ReadFile(artifact.eventsPath)
	if err != nil {
		t.Fatalf("read events file: %v", err)
	}
	if len(data) == 0 {
		t.Fatalf("expected session event log output")
	}
}

func TestSessionArtifactWriteRTCP(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "rtcp.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}

	streamID := "s_000001"
	streamPath := filepath.Join(artifact.streamsDir, streamID+".rtplog")
	header := store.StreamHeader{
		StreamID:    streamID,
		Codec:       "video/vp8",
		ClockRate:   90000,
		Direction:   "recvonly",
		StartMonoNS: uint64(time.Now().UnixNano()),
	}
	w, err := store.NewWriter(streamPath, header)
	if err != nil {
		t.Fatalf("create writer: %v", err)
	}
	artifact.streams[streamID] = &sessionCaptureStream{
		kind: "audio",
		stream: session.PacketStream{
			StreamID: streamID,
		},
		writer:    w,
		logPath:   streamPath,
		indexPath: streamPath + ".idx",
	}
	artifact.mu.Lock()
	artifact.sessionMeta.PacketStreams = append(artifact.sessionMeta.PacketStreams, session.PacketStream{
		StreamID: streamID,
	})
	artifact.mu.Unlock()

	if err := artifact.writeRTCP(streamID, []rtcp.Packet{
		&rtcp.PictureLossIndication{SenderSSRC: 1234, MediaSSRC: 5678},
	}, time.Now()); err != nil {
		t.Fatalf("write rtcp: %v", err)
	}
	if err := artifact.closeStream(streamID, "test", time.Now()); err != nil {
		t.Fatalf("close stream: %v", err)
	}

	reader, err := store.OpenReader(streamPath)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer func() {
		_ = reader.Close()
	}()
	record, err := reader.Next()
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	if record.Kind != store.KindRTCP {
		t.Fatalf("expected rtcp record kind, got=%d", record.Kind)
	}
	if len(record.WireBytes) == 0 {
		t.Fatalf("expected rtcp bytes")
	}
}

func TestSessionArtifactWriteRTPAndRTCPClampMonotonicRecvNS(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "monotonic.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}

	streamID := "s_000001"
	streamPath := filepath.Join(artifact.streamsDir, streamID+".rtplog")
	header := store.StreamHeader{
		StreamID:    streamID,
		Codec:       "video/vp8",
		ClockRate:   90000,
		Direction:   "recvonly",
		StartMonoNS: uint64(time.Now().UnixNano()),
	}
	w, err := store.NewWriter(streamPath, header)
	if err != nil {
		t.Fatalf("create writer: %v", err)
	}
	artifact.streams[streamID] = &sessionCaptureStream{
		kind: "audio",
		stream: session.PacketStream{
			StreamID: streamID,
		},
		writer:    w,
		logPath:   streamPath,
		indexPath: streamPath + ".idx",
	}
	artifact.mu.Lock()
	artifact.sessionMeta.PacketStreams = append(artifact.sessionMeta.PacketStreams, session.PacketStream{
		StreamID: streamID,
	})
	artifact.mu.Unlock()

	base := time.Unix(0, 1_000_000_000)
	pkt := &rtp.Packet{
		Header: rtp.Header{
			SequenceNumber: 1,
			Timestamp:      1000,
			SSRC:           1234,
			PayloadType:    96,
		},
		Payload: []byte{0x10, 0x00, 0x00, 0x00},
	}
	if err := artifact.writeRTP(streamID, pkt, base.Add(5*time.Millisecond)); err != nil {
		t.Fatalf("write rtp: %v", err)
	}
	if err := artifact.writeRTCP(streamID, []rtcp.Packet{
		&rtcp.PictureLossIndication{SenderSSRC: 1, MediaSSRC: 2},
	}, base); err != nil {
		t.Fatalf("write rtcp: %v", err)
	}
	if err := artifact.closeStream(streamID, "test", time.Now()); err != nil {
		t.Fatalf("close stream: %v", err)
	}

	reader, err := store.OpenReader(streamPath)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer func() {
		_ = reader.Close()
	}()

	first, err := reader.Next()
	if err != nil {
		t.Fatalf("read first record: %v", err)
	}
	second, err := reader.Next()
	if err != nil {
		t.Fatalf("read second record: %v", err)
	}
	if second.RecvMonoNS <= first.RecvMonoNS {
		t.Fatalf("non-monotonic recv ns: first=%d second=%d", first.RecvMonoNS, second.RecvMonoNS)
	}
}

func TestSessionArtifactOpenStreamTracksPacketIdentity(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "identity.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	desc := trackDescriptor{
		kind:      "audio",
		codec:     "audio/opus",
		mid:       "mid-audio",
		rid:       "",
		clockRate: 48000,
		fmtp:      map[string]string{"minptime": "10"},
	}
	streamID, err := artifact.openStream("sid-1", "user-1", "Alice", desc, 4321, 111, time.Unix(0, 123456789))
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}

	artifact.mu.Lock()
	if len(artifact.sessionMeta.PacketStreams) != 1 {
		artifact.mu.Unlock()
		t.Fatalf("expected one packet stream, got=%d", len(artifact.sessionMeta.PacketStreams))
	}
	stream := artifact.sessionMeta.PacketStreams[0]
	artifact.mu.Unlock()

	if stream.StreamID != streamID {
		t.Fatalf("unexpected stream id: got=%q want=%q", stream.StreamID, streamID)
	}
	if stream.PrimarySSRC != 4321 {
		t.Fatalf("unexpected primary ssrc: got=%d", stream.PrimarySSRC)
	}
	if stream.PT != 111 {
		t.Fatalf("unexpected pt: got=%d", stream.PT)
	}
	if stream.ClockRate != 48000 {
		t.Fatalf("unexpected clock rate: got=%d", stream.ClockRate)
	}
	if stream.FmtpSnapshot["minptime"] != "10" {
		t.Fatalf("unexpected fmtp snapshot: %v", stream.FmtpSnapshot)
	}
}

func TestSessionArtifactOpenStreamReusesLogicalTrackAcrossSegments(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "segments.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	desc := trackDescriptor{
		kind:      "video",
		codec:     "video/vp8",
		mid:       "mid-video",
		rid:       "h",
		clockRate: 90000,
	}
	firstID, err := artifact.openStream("sid-2", "user-2", "Bob", desc, 5001, 96, time.Unix(0, 1000))
	if err != nil {
		t.Fatalf("open first stream: %v", err)
	}
	if err := artifact.closeStream(firstID, "segment-rotate:ssrc:5001->5002", time.Unix(0, 2000)); err != nil {
		t.Fatalf("close first stream: %v", err)
	}
	secondID, err := artifact.openStream("sid-2", "user-2", "Bob", desc, 5002, 96, time.Unix(0, 3000))
	if err != nil {
		t.Fatalf("open second stream: %v", err)
	}
	if firstID == secondID {
		t.Fatalf("expected different stream ids, got same=%s", firstID)
	}

	artifact.mu.Lock()
	streams := append([]session.PacketStream(nil), artifact.sessionMeta.PacketStreams...)
	artifact.mu.Unlock()
	if len(streams) != 2 {
		t.Fatalf("expected two packet streams, got=%d", len(streams))
	}
	if streams[0].LTID != streams[1].LTID {
		t.Fatalf("expected shared logical track id, got=%q and %q", streams[0].LTID, streams[1].LTID)
	}
	if streams[0].PrimarySSRC == streams[1].PrimarySSRC {
		t.Fatalf("expected ssrc churn across segments")
	}

	eventsRaw, err := os.ReadFile(artifact.eventsPath)
	if err != nil {
		t.Fatalf("read events file: %v", err)
	}
	eventsText := string(eventsRaw)
	if !strings.Contains(eventsText, "\"type\":\"stream_opened\"") {
		t.Fatalf("expected stream_opened event in events log")
	}
	if !strings.Contains(eventsText, "\"type\":\"stream_closed\"") {
		t.Fatalf("expected stream_closed event in events log")
	}
	if !strings.Contains(eventsText, "segment-rotate:ssrc:5001") {
		t.Fatalf("expected stream_closed rotation reason in events log")
	}
}

func TestSessionArtifactOpenStreamUsesMappedParticipantID(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "participants.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	desc := trackDescriptor{
		kind:      "video",
		codec:     "video/vp8",
		mid:       "mid-video",
		rid:       "",
		clockRate: 90000,
	}
	if _, err := artifact.openStream("sid-10", "user-42", "Alice", desc, 1111, 96, time.Unix(0, 1000)); err != nil {
		t.Fatalf("open first stream: %v", err)
	}
	if _, err := artifact.openStream("sid-11", "user-42", "Alice", desc, 1112, 96, time.Unix(0, 2000)); err != nil {
		t.Fatalf("open second stream: %v", err)
	}

	artifact.mu.Lock()
	participants := append([]session.Participant(nil), artifact.sessionMeta.Participants...)
	logicalTracks := append([]session.LogicalTrack(nil), artifact.sessionMeta.LogicalTracks...)
	artifact.mu.Unlock()

	if len(participants) != 1 {
		t.Fatalf("expected single participant entry for mapped id, got=%d", len(participants))
	}
	if participants[0].PID != "user-42" {
		t.Fatalf("unexpected participant id: got=%q", participants[0].PID)
	}
	if participants[0].Display != "Alice" {
		t.Fatalf("unexpected participant display: got=%q", participants[0].Display)
	}
	if len(logicalTracks) != 1 {
		t.Fatalf("expected one logical track, got=%d", len(logicalTracks))
	}
	if logicalTracks[0].ParticipantID != "user-42" {
		t.Fatalf("logical track participant_id mismatch: got=%q", logicalTracks[0].ParticipantID)
	}
}

func TestSessionArtifactUpdateParticipantDisplayReplacesPlaceholder(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "participant-upgrade.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	desc := trackDescriptor{
		kind:      "audio",
		codec:     "audio/opus",
		mid:       "mid-audio",
		clockRate: 48000,
	}
	if _, err := artifact.openStream("sid-20", "user-20", "", desc, 1111, 111, time.Unix(0, 1000)); err != nil {
		t.Fatalf("open stream: %v", err)
	}

	if err := artifact.updateParticipantDisplay("sid-20", "user-20", "Laurie Bream"); err != nil {
		t.Fatalf("update participant display: %v", err)
	}

	artifact.mu.Lock()
	participants := append([]session.Participant(nil), artifact.sessionMeta.Participants...)
	artifact.mu.Unlock()

	if len(participants) != 1 {
		t.Fatalf("expected one participant, got=%d", len(participants))
	}
	if participants[0].Display != "Laurie Bream" {
		t.Fatalf("unexpected participant display: got=%q", participants[0].Display)
	}

	raw, err := os.ReadFile(artifact.sessionPath)
	if err != nil {
		t.Fatalf("read session json: %v", err)
	}
	if !strings.Contains(string(raw), "Laurie Bream") {
		t.Fatalf("expected persisted participant display in session json")
	}
}

func TestIsPlaceholderParticipantName(t *testing.T) {
	tests := []struct {
		name    string
		display string
		ids     []string
		want    bool
	}{
		{
			name:    "empty display is placeholder",
			display: "",
			ids:     []string{"user-1"},
			want:    true,
		},
		{
			name:    "whitespace display is placeholder",
			display: "   ",
			ids:     []string{"user-1"},
			want:    true,
		},
		{
			name:    "full participant-pid is placeholder",
			display: "participant-user-1",
			ids:     []string{"user-1"},
			want:    true,
		},
		{
			name:    "synthetic short ID participant-sXHFMabV is placeholder when remoteSessionID matches",
			display: "participant-sXHFMabV",
			ids:     []string{"9de480c78effa50443d6aca4944d6997d7722d79", "sXHFMabV7NOPjrF_VqGx8qzQ_jEnMozJrLpHrYliUxY1h1-HAaptquQgfCW78K3IXg"},
			want:    true,
		},
		{
			name:    "raw actor ID as display is placeholder",
			display: "9de480c78effa50443d6aca4944d6997d7722d79",
			ids:     []string{"9de480c78effa50443d6aca4944d6997d7722d79"},
			want:    true,
		},
		{
			name:    "real guest name Lisa is not placeholder",
			display: "Lisa",
			ids:     []string{"9de480c78effa50443d6aca4944d6997d7722d79", "sXHFMabV7NOPjrF_VqGx8qzQ_jEnMozJrLpHrYliUxY1h1-HAaptquQgfCW78K3IXg"},
			want:    false,
		},
		{
			name:    "real user name Alice is not placeholder",
			display: "Alice",
			ids:     []string{"alice"},
			want:    false,
		},
		{
			name:    "real guest name Mark is not placeholder",
			display: "Mark",
			ids:     []string{"1fd2cfb4ad0f235b10a39780db1f83c2956a8c4f"},
			want:    false,
		},
		{
			name:    "user named participant-bob is not placeholder when IDs do not match bob",
			display: "participant-bob",
			ids:     []string{"9de480c78effa50443d6aca4944d6997d7722d79", "sXHFMabV7NOPjrF_VqGx8qzQ_jEnMozJrLpHrYliUxY1h1-HAaptquQgfCW78K3IXg"},
			want:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isPlaceholderParticipantName(tc.display, tc.ids...)
			if got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestSessionArtifactUpdateParticipantDisplayReplacesSyntheticShortIDPlaceholder(t *testing.T) {
	tmp := t.TempDir()
	artifactPath := filepath.Join(tmp, "synthetic-placeholder-upgrade.mkv")
	artifact, err := newSessionCaptureArtifact(artifactPath, "https://example.test/call/room", "room-token", "recorder", true)
	if err != nil {
		t.Fatalf("create artifact: %v", err)
	}
	defer func() {
		_ = artifact.close()
	}()

	desc := trackDescriptor{
		kind:      "audio",
		codec:     "audio/opus",
		mid:       "mid-audio",
		clockRate: 48000,
	}

	// Stream opens before display name is known, using synthetic shortID name
	remoteSessionID := "sXHFMabV7NOPjrF_VqGx8qzQ"
	participantID := "9de480c78effa50443d6aca4944d6997d7722d79"
	syntheticName := "participant-sXHFMabV"

	if _, err := artifact.openStream(remoteSessionID, participantID, syntheticName, desc, 1111, 111, time.Unix(0, 1000)); err != nil {
		t.Fatalf("open stream: %v", err)
	}

	// Participant display name arrives late (e.g. guest entered "Lisa" in Talk UI)
	if err := artifact.updateParticipantDisplay(remoteSessionID, participantID, "Lisa"); err != nil {
		t.Fatalf("update participant display: %v", err)
	}

	artifact.mu.Lock()
	participants := append([]session.Participant(nil), artifact.sessionMeta.Participants...)
	artifact.mu.Unlock()

	if len(participants) != 1 {
		t.Fatalf("expected one participant, got=%d", len(participants))
	}
	if participants[0].Display != "Lisa" {
		t.Fatalf("unexpected participant display: got=%q, want %q", participants[0].Display, "Lisa")
	}

	raw, err := os.ReadFile(artifact.sessionPath)
	if err != nil {
		t.Fatalf("read session json: %v", err)
	}
	if !strings.Contains(string(raw), `"display": "Lisa"`) {
		t.Fatalf("expected persisted participant display in session json: %s", string(raw))
	}
}

func TestSessionArtifactPersistsRecordingLocalTimeAtStart(t *testing.T) {
	// Recorder tests can leave asynchronous logging in flight. Changing the
	// global time.Local races with those readers, even without t.Parallel.
	// Start a fresh process whose timezone is set before Go initializes it.
	const childEnv = "CASSINI_TEST_RECORDING_TIME_CHILD"
	if os.Getenv(childEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSessionArtifactPersistsRecordingLocalTimeAtStart$")
		cmd.Env = append(os.Environ(), childEnv+"=1", "TZ=Etc/GMT-2")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("recording timezone subprocess: %v\n%s", err, output)
		}
		return
	}
	if _, offset := time.Now().Zone(); offset != 2*60*60 {
		t.Fatalf("expected UTC+2 recording timezone, got offset %d", offset)
	}
	artifact, err := newSessionCaptureArtifact(filepath.Join(t.TempDir(), "meeting.mkv"), "", "room", "recorder", false)
	if err != nil {
		t.Fatal(err)
	}
	defer artifact.close()
	raw, err := os.ReadFile(artifact.sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved session.Session
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	start, err := time.Parse(time.RFC3339Nano, saved.StartedWallUTC)
	if err != nil {
		t.Fatal(err)
	}
	want := start.In(time.Local).Format("2006-01-02T15:04:05")
	if saved.RecordedAtLocal != want {
		t.Fatalf("recorded local time = %q, want %q", saved.RecordedAtLocal, want)
	}
}
