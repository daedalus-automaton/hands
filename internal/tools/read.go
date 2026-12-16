package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The read caps (§2.3): whole-file preferred over small ranges — the
// round-trip is the cost, not the content — bounded per call, the cut always
// declared with the place to continue.
const (
	readLineMax = 2000
	readByteMax = 256 << 10 // 256 KiB of output per call
)

type readTool struct{ res *Resolver }

func newRead(res *Resolver) Tool { return readTool{res: res} }

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"` // 1-based first line; default 1
	Limit  int    `json:"limit"`  // max lines; default and ceiling readLineMax
}

func (t readTool) Def() (string, json.RawMessage) {
	return "read", json.RawMessage(`{
  "description": "Read a text file relative to the worktree root (skill files may use their absolute path). Whole file by default, up to ` + strconv.Itoa(readLineMax) + ` lines / ` + strconv.Itoa(readByteMax/1024) + ` KiB per call; the result always states where to continue. Secret and lock files, binaries, and non-regular files are refused.",
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to read, relative to the worktree root."},
    "offset": {"type": "integer", "description": "1-based line to start at. Default 1."},
    "limit": {"type": "integer", "description": "Maximum lines to return. Default ` + strconv.Itoa(readLineMax) + `."}
  },
  "required": ["path"]
}`)
}

func (t readTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[readArgs](args)
	if !ok || a.Path == "" {
		return `error: arguments must be a JSON object like {"path": "main.go", "offset": 1, "limit": 500}`
	}
	path, err := t.res.ResolveRead(a.Path)
	if err != nil {
		return toolText(err)
	}
	if err := statRegular(path); err != nil {
		return toolText(err)
	}
	f, err := os.Open(path)
	if err != nil {
		return toolText(err)
	}
	defer f.Close()
	if binary := sniffBinary(f); binary {
		return toolText(refuse(RefuseBinary, a.Path, "%s is binary (NUL in the first bytes) — tools read text only", a.Path))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return toolText(err)
	}
	return readLines(a, f)
}

// readLines streams the file from the requested offset under the caps,
// ending with the declaration of where to continue.
func readLines(a readArgs, f *os.File) string {
	r := bufio.NewReaderSize(f, 64*1024)
	offset := max(a.Offset, 1)
	seen, err := seekLines(r, offset)
	if errors.Is(err, errPastEnd) {
		return fmt.Sprintf("error: %s has %d lines — offset %d is past the end", a.Path, seen, offset)
	}
	if err != nil {
		return toolText(fmt.Errorf("read %s: %w", a.Path, err))
	}
	out, at, next, byteCut := emitLines(r, offset, readLimit(a.Limit))
	switch {
	case byteCut:
		out.WriteString(fmt.Sprintf("[stopped at the %d-byte cap at line %d — continue with offset %d]", readByteMax, at, next))
	case at < offset: // the seek proved line offset-1 exists; nothing does after it
		return fmt.Sprintf("error: %s ends at line %d — offset %d is past the end", a.Path, at, offset)
	case peeked(r): // content remains past the limit
		out.WriteString(fmt.Sprintf("[showing lines %d–%d — file continues; next read: offset %d]", offset, at, at+1))
	default:
		out.WriteString(fmt.Sprintf("[lines %d–%d; end of file]", offset, at))
	}
	return out.String()
}

// errPastEnd marks a seek whose offset lies past the file's last line.
var errPastEnd = errors.New("offset past end")

// peeked reports whether any byte remains unread.
func peeked(r *bufio.Reader) bool {
	_, err := r.Peek(1)
	return err == nil
}

// seekLines advances over offset-1 lines, draining them. On early end it
// returns the last line the file has and errPastEnd.
func seekLines(r *bufio.Reader, offset int) (int, error) {
	for line := 1; line < offset; line++ {
		if _, _, err := nextLine(r, 0); err != nil {
			if errors.Is(err, io.EOF) {
				return line - 1, errPastEnd
			}
			return line - 1, err
		}
	}
	return offset - 1, nil
}

// readLimit clamps the requested line cap.
func readLimit(limit int) int {
	if limit > 0 {
		return min(limit, readLineMax)
	}
	return readLineMax
}

// emitLines writes up to limit lines under the byte cap. It returns the
// output, the line where the cap stopped (partial, in an inside-line cut),
// the first line not shown at all, and whether the cap ended the output.
func emitLines(r *bufio.Reader, offset, limit int) (out *strings.Builder, at, next int, cut bool) {
	var b strings.Builder
	emitted := 0
	last := offset - 1
	for i := 0; i < limit; i++ {
		if readByteMax-emitted-1 <= 0 { // no line fits — at one byte short an empty line would, but the cut is declared and the continuation recovers it
			if _, err := r.Peek(1); err != nil {
				return &b, last, last, false // the cap is exactly spent and the file ends here
			}
			return &b, last + 1, last + 1, true
		}
		line, lineCut, err := nextLine(r, readByteMax-emitted-1)
		if err != nil {
			break // end of file, no more lines
		}
		if lineCut {
			b.WriteString(line)
			b.WriteByte('\n')
			return &b, last + 1, last + 2, true
		}
		b.WriteString(line)
		b.WriteByte('\n')
		emitted += len(line) + 1
		last++
	}
	return &b, last, last + 1, false
}

// nextLine reads one line of any length with bounded memory: ReadSlice
// peels the line in buffer-sized chunks, storing at most room bytes and
// draining the rest (cut reports a drained remainder). It returns io.EOF
// only when the reader is exhausted before any content.
func nextLine(r *bufio.Reader, room int) (line string, cut bool, err error) {
	var b strings.Builder
	total := 0
	for {
		frag, err := r.ReadSlice('\n')
		body := frag
		if len(body) > 0 && body[len(body)-1] == '\n' {
			body = body[:len(body)-1]
		}
		total += len(body)
		if free := room - b.Len(); free > 0 {
			if free < len(body) {
				body = body[:free]
			}
			b.Write(body)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && len(frag) == 0 && b.Len() == 0 {
			return "", false, err // clean end before any content
		}
		return b.String(), b.Len() < total, nil
	}
}

// cutUTF8 trims s to at most n bytes without splitting a rune.
func cutUTF8(s string, n int) []byte {
	for n < len(s) && !utf8.RuneStart(s[n]) {
		n++
	}
	var buf bytes.Buffer
	buf.WriteString(s[:n])
	return buf.Bytes()
}
