// Package session is hands's durable conversation store (§2.2, D3): a
// single SQLite database — ~/.config/hands/hands.db, WAL mode, one DB for
// all sessions — that holds every conversation, failed rounds included.
// Rows are the truth: one INSERT per completed message on arrival, and a
// resume rebuilds the conversation by replaying that session's rows in seq
// order (§5.2, §5.3). JSONL (Export) is the grep/probe lens, never the
// storage form.
package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver (D3)

	"github.com/daedalus-automaton/hands/protocol"
)

// DefaultPath is the store's fixed home (§2.2, D3).
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "hands", "hands.db"), nil
}

// ErrNoSession marks a UUID that is not a session token in this store.
var ErrNoSession = errors.New("no such session")

// schema is applied at Open; every statement is idempotent.
const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	uuid    TEXT PRIMARY KEY,
	created INTEGER NOT NULL, -- unix milliseconds, mirrors the UUIDv7 timestamp
	meta    TEXT NOT NULL,    -- caller-supplied JSON, opaque to the store
	parent_round_id TEXT      -- set on child sessions (spec 002, Q3): the spawning parent round's id
);
CREATE TABLE IF NOT EXISTS messages (
	session TEXT NOT NULL REFERENCES sessions(uuid),
	seq     INTEGER NOT NULL, -- 0-based, gapless per session: replay order (D10)
	kind    TEXT NOT NULL,    -- denormalized from payload for direct SQL inspection
	payload TEXT NOT NULL,    -- JSON-encoded protocol.Message
	PRIMARY KEY (session, seq)
);
CREATE TABLE IF NOT EXISTS compactions (
	session  TEXT NOT NULL REFERENCES sessions(uuid),
	from_seq INTEGER NOT NULL, -- first folded message seq, inclusive
	to_seq   INTEGER NOT NULL, -- last folded message seq, inclusive
	summary  TEXT NOT NULL,    -- JSON-encoded protocol.Message replayed in the span's place
	PRIMARY KEY (session, to_seq)
);`

// Store is the hands.db session store. It is safe for concurrent use;
// every write is a single atomic statement.
type Store struct {
	db *sql.DB
}

// Open opens (creating, with its parent directory, if needed) the store at
// path and applies its schema. WAL mode, foreign keys, and the busy timeout
// ride the DSN because they are per-connection settings: a pragma executed
// after Open would only reach one of the pool's connections.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	// Pre-create 0600 before the driver touches the file: the store keeps
	// every conversation — prompts and tool output included — outside the
	// tool jail, and must never land world-readable (sql.Open would default
	// to 0644; the WAL and shm files inherit the mode while open).
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	f.Close()
	dsn := "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	return s, nil
}

// migrate brings a store written by an older build up to the current
// schema, one idempotent step per change. SQLite has no ADD COLUMN IF NOT
// EXISTS, so each step checks table_info first; the CREATE TABLE above
// already carries the column for a fresh store.
func (s *Store) migrate(ctx context.Context) error {
	return s.addColumn(ctx, "sessions", "parent_round_id")
}

// addColumn adds one nullable column to an existing table, or does nothing
// when a previous run already added it.
func (s *Store) addColumn(ctx context.Context, table, column string) error {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return fmt.Errorf("migrate %s.%s: %w", table, column, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s TEXT", table, column)); err != nil {
		return fmt.Errorf("migrate %s.%s: %w", table, column, err)
	}
	return nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// NewSession opens a fresh conversation and returns its token: a UUIDv7
// (NewUUID) that is the sessions primary key and the only handle callers
// persist (§2.2). meta is opaque caller JSON stored with the row; nil
// stores {}.
func (s *Store) NewSession(ctx context.Context, meta json.RawMessage) (string, error) {
	return s.newSession(ctx, "", meta)
}

// NewChildSession opens a fresh conversation linked to the round that
// spawned it (spec 002, Q3): the child round is an ordinary session —
// gapless seq, replay, export — whose row records the parent round's id.
func (s *Store) NewChildSession(ctx context.Context, parentRound string, meta json.RawMessage) (string, error) {
	if strings.TrimSpace(parentRound) == "" {
		return "", fmt.Errorf("new child session: a parent round id is required")
	}
	return s.newSession(ctx, parentRound, meta)
}

// newSession inserts the sessions row; parentRound empty means an
// ordinary session, stored as NULL.
func (s *Store) newSession(ctx context.Context, parentRound string, meta json.RawMessage) (string, error) {
	if len(meta) == 0 {
		meta = json.RawMessage("{}")
	} else if !json.Valid(meta) {
		return "", fmt.Errorf("new session: meta must be valid JSON, got %s", meta)
	}
	var parent any
	if parentRound != "" {
		parent = parentRound
	}
	id := NewUUID()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (uuid, created, meta, parent_round_id) VALUES (?, ?, ?, ?)`,
		id, time.Now().UnixMilli(), string(meta), parent)
	if err != nil {
		return "", fmt.Errorf("new session: %w", err)
	}
	return id, nil
}

// SessionRow is one listing row of `hands sessions` (§2.2): the token,
// when the conversation opened, its opaque meta, and how many messages it
// carries.
type SessionRow struct {
	UUID     string          `json:"uuid"`
	Created  time.Time       `json:"created"`
	Meta     json.RawMessage `json:"meta"`
	Messages int64           `json:"messages"`
}

// List returns every stored session, newest first. UUIDv7 tokens sort by
// creation time, so the store's primary key orders listings for free.
func (s *Store) List(ctx context.Context) ([]SessionRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.uuid, s.created, s.meta, COUNT(m.seq)
		 FROM sessions s LEFT JOIN messages m ON m.session = s.uuid
		 GROUP BY s.uuid, s.created, s.meta
		 ORDER BY s.created DESC, s.uuid DESC`)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []SessionRow
	for rows.Next() {
		var r SessionRow
		var ms int64
		var meta string
		if err := rows.Scan(&r.UUID, &ms, &meta, &r.Messages); err != nil {
			return nil, fmt.Errorf("list sessions: %w", err)
		}
		r.Created = time.UnixMilli(ms).UTC()
		r.Meta = json.RawMessage(meta)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Append inserts one completed message on arrival (§5.2) — the store never
// holds a partially streamed turn — assigning the session's next gapless
// seq, which it returns. The session must exist (NewSession); an unknown
// token fails on the foreign key.
func (s *Store) Append(ctx context.Context, session string, msg protocol.Message) (int64, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return 0, fmt.Errorf("append to %s: %w", session, err)
	}
	var seq int64
	err = s.db.QueryRowContext(ctx,
		`INSERT INTO messages (session, seq, kind, payload)
		 VALUES (?, (SELECT COALESCE(MAX(seq) + 1, 0) FROM messages WHERE session = ?), ?, ?)
		 RETURNING seq`,
		session, session, string(msg.Kind), payload).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("append to %s: %w", session, err)
	}
	return seq, nil
}

// Compact records a compaction row (§5.2): the message span [from, to]
// (inclusive seqs) folds into summary, an already-completed message the
// caller distilled with the session's own model. Both endpoints must name
// stored messages of the session, and the span must not overlap an existing
// compaction — any other span would make Replay silently drop rows and
// break the byte-identical resume contract, so it is refused here, at write
// time. Original rows stay; Replay applies the row instead of the span.
func (s *Store) Compact(ctx context.Context, session string, from, to int64, summary protocol.Message) error {
	if from > to {
		return fmt.Errorf("compact %s: from_seq %d > to_seq %d", session, from, to)
	}
	payload, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("compact %s: %w", session, err)
	}
	// One atomic statement: the row lands only when the span sits on stored
	// messages and overlaps no existing compaction (overlap test:
	// existing.from <= new.to AND existing.to >= new.from).
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO compactions (session, from_seq, to_seq, summary)
		 SELECT ?, ?, ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM compactions
		                   WHERE session = ? AND from_seq <= ? AND to_seq >= ?)
		   AND EXISTS (SELECT 1 FROM messages WHERE session = ? AND seq = ?)
		   AND EXISTS (SELECT 1 FROM messages WHERE session = ? AND seq = ?)`,
		session, from, to, payload,
		session, to, from,
		session, from,
		session, to)
	if err != nil {
		return fmt.Errorf("compact %s: %w", session, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("compact %s: %w", session, err)
	}
	if n == 0 {
		return fmt.Errorf("compact %s: span [%d, %d] refused: %w", session, from, to, s.spanFault(ctx, session, from, to))
	}
	return nil
}

// spanFault names why a compaction span was refused; it runs only on the
// error path, after the insert's single-statement guard has already
// rejected the row.
func (s *Store) spanFault(ctx context.Context, session string, from, to int64) error {
	if err := s.hasSession(ctx, session); err != nil {
		return err
	}
	var overlap int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM compactions WHERE session = ? AND from_seq <= ? AND to_seq >= ?`,
		session, to, from).Scan(&overlap); err != nil {
		return fmt.Errorf("compact %s: %w", session, err)
	}
	if overlap > 0 {
		return fmt.Errorf("overlaps %d existing compaction span(s)", overlap)
	}
	return errors.New("from_seq and to_seq must name stored messages of this session")
}

// Replay rebuilds a conversation for resume (§2.2, §5.3): the session's
// messages in seq order with compaction rows applied — the summary message
// stands where its span began, the span's rows are skipped. Payloads
// round-trip as stored, so the reconstruction is byte-identical to the live
// conversation. An unknown token is ErrNoSession, never an empty history.
func (s *Store) Replay(ctx context.Context, session string) ([]protocol.Message, error) {
	rows, comps, err := s.load(ctx, session)
	if err != nil {
		return nil, err
	}
	// Compaction spans are disjoint (Compact's guard) and sorted by to_seq,
	// so one forward walk suffices: a row past a span's to_seq leaves that
	// span behind, a row at or after its from_seq is folded (the summary
	// emitted exactly at from_seq), anything else is emitted as stored.
	out := make([]protocol.Message, 0, len(rows))
	ci := 0
	for _, r := range rows {
		if ci < len(comps) && r.seq > comps[ci].to {
			ci++
		}
		if ci < len(comps) && r.seq >= comps[ci].from {
			if r.seq == comps[ci].from {
				out = append(out, comps[ci].summary)
			}
			continue
		}
		out = append(out, r.msg)
	}
	return out, nil
}

// Export writes the session's JSONL view (§2.2, D3) to w: one JSON object
// per store row, messages in seq order with each compaction row directly
// after the message at its to_seq — the raw rows, not the Replay view.
// Message lines are {"seq":N, ...protocol.Message fields}; compaction lines
// are {"from_seq":N,"to_seq":N,"summary":{...}}.
func (s *Store) Export(ctx context.Context, w io.Writer, session string) error {
	rows, comps, err := s.load(ctx, session)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	write := func(v any) error {
		if err := enc.Encode(v); err != nil {
			return fmt.Errorf("export %s: %w", session, err)
		}
		return nil
	}
	ci := 0
	for _, r := range rows {
		if err := write(lineMessage{Seq: r.seq, Message: r.msg}); err != nil {
			return err
		}
		for ci < len(comps) && comps[ci].to == r.seq {
			if err := write(lineCompaction{FromSeq: comps[ci].from, ToSeq: comps[ci].to, Summary: comps[ci].summary}); err != nil {
				return err
			}
			ci++
		}
	}
	return nil
}

// lineMessage is one messages-table row of the JSONL view: the row's seq
// with its protocol.Message fields inlined.
type lineMessage struct {
	Seq int64 `json:"seq"`
	protocol.Message
}

// lineCompaction is one compactions-table row of the JSONL view.
type lineCompaction struct {
	FromSeq int64            `json:"from_seq"`
	ToSeq   int64            `json:"to_seq"`
	Summary protocol.Message `json:"summary"`
}

// msgRow is one messages-table row with its payload decoded.
type msgRow struct {
	seq int64
	msg protocol.Message
}

// compRow is one compactions-table row with its summary decoded.
type compRow struct {
	from, to int64
	summary  protocol.Message
}

// hasSession reports ErrNoSession unless the token names a stored session.
func (s *Store) hasSession(ctx context.Context, session string) error {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE uuid = ?`, session).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%q: %w", session, ErrNoSession)
	case err != nil:
		return fmt.Errorf("check %s: %w", session, err)
	}
	return nil
}

// load verifies the token names a session and returns its message rows in
// seq order plus its compaction rows ordered for Replay and Export.
func (s *Store) load(ctx context.Context, session string) ([]msgRow, []compRow, error) {
	if err := s.hasSession(ctx, session); err != nil {
		return nil, nil, err
	}
	rows, err := s.loadMessages(ctx, session)
	if err != nil {
		return nil, nil, err
	}
	comps, err := s.loadCompactions(ctx, session)
	if err != nil {
		return nil, nil, err
	}
	return rows, comps, nil
}

// scanRows runs query — its single ? is the session token — and applies
// decode to every row, wrapping failures with the what/session context.
func (s *Store) scanRows(ctx context.Context, session, what, query string, decode func(*sql.Rows) error) error {
	rs, err := s.db.QueryContext(ctx, query, session)
	if err != nil {
		return fmt.Errorf("load %s %s: %w", what, session, err)
	}
	defer rs.Close()
	for rs.Next() {
		if err := decode(rs); err != nil {
			return fmt.Errorf("load %s %s: %w", what, session, err)
		}
	}
	if err := rs.Err(); err != nil {
		return fmt.Errorf("load %s %s: %w", what, session, err)
	}
	return nil
}

func (s *Store) loadMessages(ctx context.Context, session string) ([]msgRow, error) {
	var rows []msgRow
	err := s.scanRows(ctx, session, "messages",
		`SELECT seq, payload FROM messages WHERE session = ? ORDER BY seq`,
		func(rs *sql.Rows) error {
			var r msgRow
			var payload []byte
			if err := rs.Scan(&r.seq, &payload); err != nil {
				return err
			}
			if err := json.Unmarshal(payload, &r.msg); err != nil {
				return fmt.Errorf("corrupt payload at seq %d: %w", r.seq, err)
			}
			rows = append(rows, r)
			return nil
		})
	return rows, err
}

func (s *Store) loadCompactions(ctx context.Context, session string) ([]compRow, error) {
	var comps []compRow
	err := s.scanRows(ctx, session, "compactions",
		`SELECT from_seq, to_seq, summary FROM compactions WHERE session = ? ORDER BY to_seq`,
		func(rs *sql.Rows) error {
			var c compRow
			var summary []byte
			if err := rs.Scan(&c.from, &c.to, &summary); err != nil {
				return err
			}
			if err := json.Unmarshal(summary, &c.summary); err != nil {
				return fmt.Errorf("corrupt summary for [%d, %d]: %w", c.from, c.to, err)
			}
			comps = append(comps, c)
			return nil
		})
	return comps, err
}
