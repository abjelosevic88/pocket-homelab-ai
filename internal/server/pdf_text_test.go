package server

import (
	"context"
	"os"
	"strings"
	"testing"
)

// POCKET_PDF=/path/to.pdf go test ./internal/server -run TestBuiltinPDFText -v
func TestBuiltinPDFText(t *testing.T) {
	path := os.Getenv("POCKET_PDF")
	if path == "" {
		t.Skip("POCKET_PDF not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text, err := builtinPDFText(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("no text")
	}
	t.Logf("%d bytes:\n%.1500s", len(text), text)
}

func TestBuiltinPDFTextBroken(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("not a pdf"), []byte("%PDF-1.4\n1 0 obj << /Type /Catalog >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF")} {
		if _, err := builtinPDFText(context.Background(), data); err == nil {
			t.Logf("no error for %q (empty text is fine)", data)
		}
	}
}
