package server

import (
	"bytes"
	"encoding/json"
	"strings"
)

// jsonReply digs the JSON out of a model's answer to an app that asked for
// JSON: a bare object, one inside ``` fences, or one with a sentence before
// or after it ("Here is the result: {…}"). ok is false when none is there.
func jsonReply(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if json.Valid([]byte(t)) {
		return t, true
	}
	if i := strings.Index(t, "```"); i >= 0 { // a fenced block, with or without a language
		body := t[i+3:]
		if nl := strings.IndexByte(body, '\n'); nl >= 0 && !strings.ContainsAny(body[:nl], "{[") {
			body = body[nl+1:]
		}
		if j := strings.Index(body, "```"); j >= 0 {
			body = body[:j]
		}
		if b := strings.TrimSpace(body); json.Valid([]byte(b)) {
			return b, true
		}
	}
	// the first value that starts with { or [ and parses, ignoring what follows it
	for i := 0; i < len(t); i++ {
		if t[i] != '{' && t[i] != '[' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(t[i:]))
		var raw json.RawMessage
		if dec.Decode(&raw) == nil {
			var b bytes.Buffer
			if json.Compact(&b, raw) == nil {
				return b.String(), true
			}
		}
	}
	return t, false
}
