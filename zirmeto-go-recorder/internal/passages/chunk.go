// Package passages implements the D119 search_passages retrieval contract.
package passages

import (
	"strings"
	"unicode/utf8"

	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/topics"
)

const asciiSpace = " \t\r\n\v\f"

type Passage struct {
	RecordingID string `json:"recording_id"`
	Ordinal     int    `json:"ordinal"`
	Speaker     string `json:"speaker"` // Original transcript speaker.
	Turns       []int  `json:"turns"`
	Positions   []int  `json:"positions"`
	Text        string `json:"text"`
	Start       int64  `json:"start"`
	End         int64  `json:"end"`
}

type Counter func(text string) int

// Chunk preserves source positions even across empty words and empty turns.
func Chunk(id string, items []portable.TranscriptItem, count Counter) []Passage {
	out := []Passage{}
	var group []int
	var turn int
	var end int64
	flush := func() {
		for len(group) > 0 {
			var text strings.Builder
			fit, boundary := 0, 0
			for fit < len(group) && fit < 120 {
				item := items[group[fit]]
				if fit > 0 {
					text.WriteByte(' ')
				}
				word := strings.Trim(item.Text, asciiSpace)
				text.WriteString(word)
				if count(text.String()) > topics.MaxTokens {
					break
				}
				fit++
				last, _ := utf8.DecodeLastRuneInString(word)
				if fit < len(group) && (strings.ContainsRune(".!?。！？", last) || items[group[fit]].StartMS-item.EndMS >= 2000) {
					boundary = fit
				}
			}
			cut := max(1, fit)
			if fit < len(group) && boundary > 0 {
				cut = boundary
			}
			pos := group[:cut:cut]
			p := Passage{RecordingID: id, Ordinal: len(out), Speaker: items[pos[0]].Speaker, Turns: []int{turn}, Positions: pos, Start: items[pos[0]].StartMS, End: items[pos[0]].EndMS}
			words := make([]string, 0, cut)
			for _, i := range pos {
				w := items[i]
				words = append(words, strings.Trim(w.Text, asciiSpace))
				p.Start = min(p.Start, w.StartMS)
				p.End = max(p.End, w.EndMS)
			}
			p.Text = strings.Join(words, " ")
			out = append(out, p)
			group = group[cut:]
		}
	}
	for i, w := range items {
		if i == 0 || w.Speaker != items[i-1].Speaker {
			flush()
			turn = i
		}
		if strings.Trim(w.Text, asciiSpace) == "" {
			continue
		}
		if len(group) > 0 && w.StartMS-end > 2000 {
			flush()
		}
		if len(group) == 0 {
			end = w.EndMS
		} else {
			end = max(end, w.EndMS)
		}
		group = append(group, i)
	}
	flush()
	return out
}
