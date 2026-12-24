package transcribe

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

// Stage 1.4 (D56) silent-track detection constants (contract/TRANSCRIPTION-PARITY.md §1.4).
const (
	D56FrameMS   = 32
	D56MinFrames = 32
)

// D56TrackSpan is one physical file span at its stored/decoded sample rate
// and channel layout (measured before downmix and before resampling).
type D56TrackSpan struct {
	Rate     int
	Channels int
	Samples  []float64
}

// D56FrameSamples returns floor(rate * 32 / 1000), the sample frame length
// of one 32 ms D56 frame at rate.
func D56FrameSamples(rate int) (int, error) {
	if rate <= 0 {
		return 0, fmt.Errorf("invalid sample rate for D56: %d", rate)
	}
	samples := rate * D56FrameMS / 1000
	if samples <= 0 {
		return 0, fmt.Errorf("sample rate too low for D56 32 ms frame: %d", rate)
	}
	return samples, nil
}

// CountNonZeroD56Frames counts complete non-overlapping 32 ms frames containing
// at least one non-zero sample on any channel, stopping once limit is reached.
// Trailing partial frames (< floor(rate * 32 / 1000) sample frames) are ignored.
func CountNonZeroD56Frames(interleaved []float64, rate, channels, limit int) (int, error) {
	if channels <= 0 {
		return 0, fmt.Errorf("invalid channel count for D56: %d", channels)
	}
	if limit <= 0 {
		return 0, fmt.Errorf("invalid limit for D56: %d", limit)
	}
	frameSamples, err := D56FrameSamples(rate)
	if err != nil {
		return 0, err
	}
	frameLen := frameSamples * channels
	wholeFrames := len(interleaved) / frameLen
	found := 0
	for idx := 0; idx < wholeFrames; idx++ {
		base := idx * frameLen
		for _, s := range interleaved[base : base+frameLen] {
			if s != 0 {
				found++
				if found >= limit {
					return found, nil
				}
				break
			}
		}
	}
	return found, nil
}

// IsTrackSilentD56 reports whether a track entry has fewer than minFrames (32)
// non-zero 32 ms source frames summed across its physical span files (D56).
func IsTrackSilentD56(spans []D56TrackSpan, minFrames int) (bool, error) {
	if minFrames <= 0 {
		minFrames = D56MinFrames
	}
	found := 0
	for _, span := range spans {
		n, err := CountNonZeroD56Frames(span.Samples, span.Rate, span.Channels, minFrames-found)
		if err != nil {
			return false, err
		}
		found += n
		if found >= minFrames {
			return false, nil
		}
	}
	return true, nil
}

// countNonZeroD56PCM16LEStream counts complete non-overlapping 32 ms frames
// from a native-rate, native-channel s16le PCM stream, stopping early once
// limit non-zero frames are found. Trailing partial frames are ignored.
func countNonZeroD56PCM16LEStream(r io.Reader, rate, channels, limit int) (int, error) {
	if channels <= 0 {
		return 0, fmt.Errorf("invalid channel count for D56: %d", channels)
	}
	if limit <= 0 {
		return 0, fmt.Errorf("invalid limit for D56: %d", limit)
	}
	frameSamples, err := D56FrameSamples(rate)
	if err != nil {
		return 0, err
	}
	frameBytes := frameSamples * channels * 2
	buf := make([]byte, frameBytes)
	found := 0
	for {
		n, err := io.ReadFull(r, buf)
		if n == frameBytes {
			for i := 0; i < frameBytes; i += 2 {
				if buf[i] != 0 || buf[i+1] != 0 {
					found++
					if found >= limit {
						return found, nil
					}
					break
				}
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return found, nil
		}
		if err != nil {
			return found, err
		}
	}
}

// countStreamNonZeroD56Frames decodes one MKV stream at its stored/decoded
// native sample rate and channel count (before downmix and before resampling)
// and counts up to limit non-zero 32 ms frames.
func countStreamNonZeroD56Frames(ctx context.Context, mkvPath string, stream AudioStream, limit int) (int, error) {
	rate := stream.SampleRate
	channels := stream.Channels
	if rate <= 0 || channels <= 0 {
		return 0, fmt.Errorf("stream %d has unknown native geometry (rate=%d channels=%d)", stream.Index, rate, channels)
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-v", "error",
		"-i", mkvPath,
		"-map", fmt.Sprintf("0:%d", stream.Index),
		"-vn", "-sn", "-dn",
		"-f", "s16le",
		"pipe:1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("open D56 pipe for stream %d: %w", stream.Index, err)
	}
	var stderr boundedBuffer
	stderr.limit = 4096
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start ffmpeg D56 probe for stream %d: %w", stream.Index, err)
	}

	found, readErr := countNonZeroD56PCM16LEStream(stdout, rate, channels, limit)
	reachedLimit := readErr == nil && found >= limit
	if reachedLimit || readErr != nil {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = stdout.Close()
		_ = cmd.Wait()
		if readErr != nil {
			return found, readErr
		}
		return found, nil
	}
	if err := cmd.Wait(); err != nil {
		return found, fmt.Errorf("ffmpeg D56 probe for stream %d: %w (%s)", stream.Index, err, truncate(stderr.String(), 400))
	}
	return found, nil
}

// countStreamNonZeroD56FramesFn is a test seam for D56 pipeline tests.
var countStreamNonZeroD56FramesFn = countStreamNonZeroD56Frames

// filterAudibleStreamsD56 excludes tracks with fewer than 32 non-zero 32 ms
// source frames (D56, contract/TRANSCRIPTION-PARITY.md §1.4) before recognition
// and returns the audible streams alongside the excluded silent track ids.
// Unreadable streams are kept audible rather than hidden as silent.
func filterAudibleStreamsD56(ctx context.Context, mkvPath string, streams []AudioStream, stdout io.Writer) ([]AudioStream, []string) {
	if len(streams) == 0 {
		return nil, nil
	}
	type trackGroup struct {
		id      string
		streams []AudioStream
	}
	var groups []trackGroup
	byID := make(map[string]int, len(streams))
	for _, s := range streams {
		id := s.SpeakerID
		if id == "" {
			id = fmt.Sprintf("stream-%d", s.Index)
		}
		if idx, ok := byID[id]; ok {
			groups[idx].streams = append(groups[idx].streams, s)
		} else {
			byID[id] = len(groups)
			groups = append(groups, trackGroup{id: id, streams: []AudioStream{s}})
		}
	}

	silentSet := make(map[string]bool)
	var silentTracks []string
	for _, g := range groups {
		found := 0
		unreadable := false
		for _, s := range g.streams {
			if ctx.Err() != nil {
				unreadable = true
				break
			}
			n, err := countStreamNonZeroD56FramesFn(ctx, mkvPath, s, D56MinFrames-found)
			if err != nil {
				// Contract §1.4: an unreadable stream keeps the track rather than
				// hiding it as silent.
				unreadable = true
				break
			}
			found += n
			if found >= D56MinFrames {
				break
			}
		}
		if !unreadable && found < D56MinFrames {
			silentSet[g.id] = true
			silentTracks = append(silentTracks, g.id)
			if stdout != nil {
				fmt.Fprintf(stdout, "  excluding D56-silent track %s (%d/%d non-zero 32ms frames)\n", g.id, found, D56MinFrames)
			}
		}
	}

	audible := make([]AudioStream, 0, len(streams))
	for _, s := range streams {
		id := s.SpeakerID
		if id == "" {
			id = fmt.Sprintf("stream-%d", s.Index)
		}
		if !silentSet[id] {
			audible = append(audible, s)
		}
	}
	return audible, silentTracks
}
