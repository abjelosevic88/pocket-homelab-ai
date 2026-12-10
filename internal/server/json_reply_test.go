package server

import "testing"

func TestJSONReply(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`:                 `{"a":1}`,
		"```json\n{\"a\":1}\n```": `{"a":1}`,
		"```\n[1,2]\n```":         `[1,2]`,
		"Here is the result:\n{\"a\": {\"b\": 2}}\n": `{"a":{"b":2}}`,
		"{\"a\":1}\n\nI sorted it by date.":          `{"a":1}`,
		"Sure. ```json\n{\"x\":true}``` Done.":       `{"x":true}`,
	} {
		got, ok := jsonReply(in)
		if !ok || got != want {
			t.Fatalf("%q → %q %v, want %q", in, got, ok, want)
		}
	}
	if _, ok := jsonReply("I could not find any items {sorry"); ok {
		t.Fatal("found JSON where there is none")
	}
}
