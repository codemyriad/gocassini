package passages

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	_ "modernc.org/sqlite"
	"zirmeto-nc/internal/portable"
	"zirmeto-nc/internal/topics"
)

// Recording is a verified source snapshot. Visible is provided afresh by
// the trusted caller, never reconstructed from previously cached rows.
type Recording struct {
	Metadata
	PayloadSHA256 string
	Items         []portable.TranscriptItem
}

type generation struct {
	key      string
	rows     []Passage
	vectors  []*Codes
	firstRow int64
}
type Model interface {
	EmbedTexts(context.Context, string, []string) ([]topics.Embedding, error)
}

// Index belongs to one library. A private
// in-memory SQLite connection keeps the derived data out of archives and
// backups. Closing the worker discards the whole cache.
type Index struct {
	mu          sync.Mutex // Protects the FTS transaction and its generation map.
	inference   sync.Mutex // Concurrent requests can still use FTS while a build runs.
	buildCtx    context.Context
	cancel      context.CancelFunc
	db          *sql.DB
	generations map[string]*generation
	nextRow     int64
}

func NewIndex(ctx context.Context) (*Index, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "CREATE VIRTUAL TABLE words USING fts5(text)"); err != nil {
		db.Close()
		return nil, err
	}
	buildCtx, cancel := context.WithCancel(ctx)
	return &Index{db: db, buildCtx: buildCtx, cancel: cancel, generations: map[string]*generation{}, nextRow: 1}, nil
}
func (s *Index) Close() error {
	s.cancel()
	s.WaitForInference()
	return s.db.Close()
}

// WaitForInference waits for the current model operation to release its session.
func (s *Index) WaitForInference() {
	s.inference.Lock()
	s.inference.Unlock()
}
func embedKey(payload, revision, chunker, recipe string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{payload, revision, chunker, recipe}, "\n"))))
}

// sync replaces changed generations and forgets entries outside this
// snapshot in one transaction. nextRow only advances after commit.
func (s *Index) sync(ctx context.Context, visible map[string]Recording, revision string, count Counter) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	next := make(map[string]*generation, len(visible))
	rowID := s.nextRow
	for id, g := range s.generations {
		r, ok := visible[id]
		if ok && g.key == embedKey(r.PayloadSHA256, revision, "turn-1", topics.EmbedRecipeVersion) {
			next[id] = g
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM words WHERE rowid>=? AND rowid<?", g.firstRow, g.firstRow+int64(len(g.rows))); err != nil {
			return err
		}
	}
	insert, err := tx.PrepareContext(ctx, "INSERT INTO words(rowid,text) VALUES (?,?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	for id, r := range visible {
		if next[id] != nil {
			continue
		}
		g := &generation{key: embedKey(r.PayloadSHA256, revision, "turn-1", topics.EmbedRecipeVersion), rows: Chunk(id, r.Items, count), firstRow: rowID}
		for _, p := range g.rows {
			if _, err := insert.ExecContext(ctx, rowID, p.Text); err != nil {
				return err
			}
			rowID++
		}
		next[id] = g
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.generations, s.nextRow = next, rowID
	return nil
}

// Populate a bounded batch at a time. A failed or interrupted build never
// exposes a partially populated set of passage vectors.
func (s *Index) embed(ctx context.Context, id string, g *generation, count Counter, model Model) ([]*Codes, error) {
	codes := make([]*Codes, len(g.rows))
	for first := 0; first < len(g.rows); first += topics.MaxBatchRows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		current := s.generations[id] == g
		s.mu.Unlock()
		if !current {
			return nil, nil // Replaced or removed while another batch ran.
		}
		var texts []string
		var positions []int
		for i := first; i < min(first+topics.MaxBatchRows, len(g.rows)); i++ {
			if count(g.rows[i].Text) <= topics.MaxTokens {
				texts = append(texts, g.rows[i].Text)
				positions = append(positions, i)
			}
		}
		if len(texts) == 0 {
			continue
		}
		embeddings, err := model.EmbedTexts(ctx, topics.PassagePrefix, texts)
		if err != nil {
			return nil, err
		}
		if len(embeddings) != len(texts) {
			return nil, fmt.Errorf("model returned %d rows for %d passages", len(embeddings), len(texts))
		}
		for j, e := range embeddings {
			codes[positions[j]] = Quantize(e.Vector)
		}
	}
	return codes, nil
}

// SearchPassages takes the current visible source snapshots on every call.
// A nil model requests lexical retrieval (download, suspension, or rebuild).
func (s *Index) SearchPassages(ctx context.Context, query string, f Filters, limit int, visible map[string]Recording, revision string, tok topics.TokenCounter, model Model) ([]Hit, error) {
	query = strings.Trim(query, asciiSpace)
	count := func(text string) int {
		// The byte upper bound avoids encoding prefixes that definitely fit.
		if bound := len(topics.PassagePrefix) + 2 + len(text); tok == nil || bound <= topics.MaxTokens {
			return bound
		}
		return len(tok.Encode(topics.PassagePrefix, text))
	}
	if tok == nil {
		revision = "provisional-lexical"
		model = nil
	}
	s.mu.Lock()
	if err := s.sync(ctx, visible, revision, count); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	// sync always installs a new map; the old map remains an immutable snapshot.
	snapshot := s.generations
	lexical, err := s.lexical(ctx, query)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if query == "" || len(visible) == 0 {
		return []Hit{}, nil
	}

	var queryCodes *Codes
	if model != nil && s.inference.TryLock() {
		missing := make(map[string]*generation)
		for id, g := range snapshot {
			if f.includes(id, visible[id].Date) && g.vectors == nil {
				missing[id] = g
			}
		}
		if len(missing) > 0 {
			// Transfer the inference lock to the build. This request and later
			// requests can return lexical hits while its native session runs.
			go s.build(missing, count, model)
		} else {
			defer s.inference.Unlock()
			if len(tok.Encode(topics.DefinitionPrefix, query)) <= topics.MaxTokens {
				embedding, err := model.EmbedTexts(ctx, topics.DefinitionPrefix, []string{query})
				if err == nil && len(embedding) == 1 {
					queryCodes = Quantize(embedding[0].Vector)
				}
			}
		}
	}
	var rows []*candidate
	for id, r := range visible {
		if !f.includes(id, r.Date) {
			continue
		}
		g := snapshot[id]
		speakers := r.speakers()
		for i, p := range g.rows {
			c := speakers.candidate(p, f.Speaker)
			if c == nil {
				continue
			}
			if score, ok := lexical[g.firstRow+int64(i)]; ok {
				c.lexical = &score
			}
			if queryCodes != nil && g.vectors != nil && g.vectors[i] != nil {
				score := cosine(queryCodes, g.vectors[i])
				c.dense = &score
			}
			if c.lexical != nil || c.dense != nil {
				rows = append(rows, c)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	rows = slices.DeleteFunc(rows, func(row *candidate) bool { id := row.hit.RecordingID; return s.generations[id] != snapshot[id] })
	s.mu.Unlock()
	return fuse(rows, limit), nil
}

// build owns the inference lock. Only complete, still-current generations
// become searchable. A busy runtime defers the remaining work to a later request.
func (s *Index) build(missing map[string]*generation, count Counter, model Model) {
	defer s.inference.Unlock()
	for id, g := range missing {
		codes, err := s.embed(s.buildCtx, id, g, count, model)
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.generations[id] == g && s.buildCtx.Err() == nil {
			g.vectors = codes
		}
		s.mu.Unlock()
	}
}

func (s *Index) lexical(ctx context.Context, query string) (map[int64]float64, error) {
	// Keep combining accents with their base letters so FTS5 can fold them.
	words := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	if len(words) == 0 {
		return nil, nil
	}
	for i, w := range words {
		words[i] = `"` + w + `"`
	}
	rows, err := s.db.QueryContext(ctx, "SELECT rowid,rank FROM words WHERE words MATCH ?", strings.Join(words, " OR "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := map[int64]float64{}
	for rows.Next() {
		var id int64
		var rank float64
		if err := rows.Scan(&id, &rank); err != nil {
			return nil, err
		}
		scores[id] = -rank
	}
	return scores, rows.Err()
}
