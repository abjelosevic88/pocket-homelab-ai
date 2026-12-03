package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

// builtinPDFText reads a PDF's text without any outside program, for servers
// that have no pdftotext (the Athena VM had none: "PDF extraction is
// unavailable on this server"). Same bounds as pdftotext: first 100 pages,
// 180,000 bytes, 10 seconds. Pages come as plain text, without the layout.
func builtinPDFText(ctx context.Context, data []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	type result struct {
		text string
		full bool
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var res result
		defer func() {
			if p := recover(); p != nil { // the reader panics on some broken files
				res = result{err: fmt.Errorf("pdf reader: %v", p)}
			}
			done <- res
		}()
		res.text, res.full, res.err = readPDFPages(ctx, data)
	}()
	select {
	case <-ctx.Done():
		return "", errors.New("PDF could not be read in time; attach images or plain text")
	case res := <-done:
		if res.err != nil {
			return "", errors.New("PDF could not be read (it may be encrypted or damaged)")
		}
		return pdfTextResult(res.text, res.full), nil
	}
}

func readPDFPages(ctx context.Context, data []byte) (string, bool, error) {
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", false, err
	}
	out := &boundedOutput{limit: 180000}
	n := min(r.NumPage(), 100)
	for i := 1; i <= n && !out.full; i++ {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		text, err := p.GetPlainText(nil) // fonts per page: names like F1 differ between pages
		if err != nil {
			continue // one bad page shouldn't lose the rest
		}
		if i > 1 {
			out.Write([]byte("\f")) //nolint:errcheck // page break, like pdftotext
		}
		out.Write([]byte(strings.TrimRight(text, " \n"))) //nolint:errcheck
		out.Write([]byte("\n"))                           //nolint:errcheck
	}
	return out.b.String(), out.full, nil
}
