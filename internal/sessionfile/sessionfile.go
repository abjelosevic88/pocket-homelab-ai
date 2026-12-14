// Package sessionfile works on a Claude Code session file where it lives.
// A rewind of a conversation on another machine needs two things from its
// file: which of its lines are a person's messages, and a copy of the file
// up to one of them. pocket-hold does both there (Main), so that the file,
// megabytes after a day's work, never crosses the connection.
package sessionfile

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Line is a line of a session file, with where it starts.
type Line struct {
	Offset int64
	Data   []byte
}

const maxLine = 64 << 20

func scanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	return sc
}

// canBePrompt: the line may be a message somebody sent (what a tool gave
// back, the far larger part of a file, is not). Which of these lines really
// are messages is for the reader of the lines to say.
func canBePrompt(line []byte) bool {
	var m struct {
		Type       string `json:"type"`
		Attachment struct {
			Type string `json:"type"`
		} `json:"attachment"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	switch m.Type {
	case "user":
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Message.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type == "tool_result" {
					return false
				}
			}
		}
		return true
	case "attachment":
		return m.Attachment.Type == "queued_command"
	}
	return false
}

// Prompts writes the lines of r that can be a person's message, each as
// "<where it starts> <the line>", and last "end <size of r>": without that
// last line the answer is not whole.
func Prompts(r io.Reader, w io.Writer) error {
	out := bufio.NewWriter(w)
	sc := scanner(r)
	var offset int64
	for sc.Scan() {
		line := sc.Bytes()
		if canBePrompt(line) {
			fmt.Fprintf(out, "%d ", offset)
			out.Write(line)
			out.WriteByte('\n')
		}
		offset += int64(len(line) + 1)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	fmt.Fprintf(out, "end %d\n", offset)
	return out.Flush()
}

// ErrIncomplete: what Prompts wrote did not arrive whole.
var ErrIncomplete = errors.New("the list of messages is incomplete")

// ReadPrompts reads what Prompts wrote.
func ReadPrompts(r io.Reader) (lines []Line, end int64, err error) {
	sc := scanner(r)
	for sc.Scan() {
		at, rest, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			return nil, 0, ErrIncomplete
		}
		if at == "end" {
			if end, err = strconv.ParseInt(rest, 10, 64); err != nil || end < 0 {
				return nil, 0, ErrIncomplete
			}
			return lines, end, nil
		}
		offset, err := strconv.ParseInt(at, 10, 64)
		if err != nil || offset < 0 {
			return nil, 0, ErrIncomplete
		}
		lines = append(lines, Line{Offset: offset, Data: []byte(rest)})
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	return nil, 0, ErrIncomplete
}

// CopyPrefix writes the first limit bytes of r, a session file from its
// start, to w as session id: every row keeps its message ids and parent
// links (resume and embedded images need them) and gets the new session id.
func CopyPrefix(r io.Reader, w io.Writer, limit int64, id string) error {
	sc := scanner(io.LimitReader(r, limit))
	sid, _ := json.Marshal(id)
	for sc.Scan() {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return err
		}
		row["sessionId"] = sid
		data, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if _, err := w.Write(append(data, '\n')); err != nil {
			return err
		}
	}
	return sc.Err()
}

// ValidID: id can name a session file (no path in it).
func ValidID(id string) bool {
	return id != "" && !strings.ContainsAny(id, `/\.`)
}

// Cut makes the session id next to the session file src: its first limit
// bytes. The file is new (never over another one) and private.
func Cut(src string, limit int64, id string) (err error) {
	if !ValidID(id) {
		return errors.New("bad session id")
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	path := filepath.Join(filepath.Dir(src), id+".jsonl")
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		if err != nil {
			os.Remove(path)
		}
	}()
	if err = CopyPrefix(f, out, limit, id); err != nil {
		return err
	}
	return out.Close()
}

// Main is pocket-hold's "claude-prompts FILE" (Prompts to stdout) and
// "claude-cut FILE BYTES ID" (Cut).
func Main(args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "pocket-hold "+args[0]+":", err)
		return 1
	}
	switch {
	case len(args) == 2 && args[0] == "claude-prompts":
		f, err := os.Open(args[1])
		if err != nil {
			return fail(err)
		}
		defer f.Close()
		if err := Prompts(f, os.Stdout); err != nil {
			return fail(err)
		}
		return 0
	case len(args) == 4 && args[0] == "claude-cut":
		limit, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil || limit <= 0 {
			return fail(errors.New("bad size"))
		}
		if err := Cut(args[1], limit, args[3]); err != nil {
			return fail(err)
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: pocket-hold claude-prompts FILE | claude-cut FILE BYTES ID")
	return 2
}
