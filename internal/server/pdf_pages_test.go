package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// drawnPDF is a PDF whose pages hold a drawing and no text, as a scan does.
func drawnPDF(pages int) []byte {
	var b strings.Builder
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	kids := ""
	for i := 0; i < pages; i++ {
		kids += fmt.Sprintf("%d 0 R ", 3+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, pages))
	for i := 0; i < pages; i++ {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents %d 0 R >>", 4+2*i))
		stream := "0.2 0.4 0.8 rg 100 300 300 200 re f"
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return []byte(b.String())
}

func needPoppler(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pdftotext"); err != nil || popplerTool("pdftoppm") == "" {
		t.Skip("poppler (pdftotext, pdftoppm) is not installed")
	}
}

func TestSparsePDFText(t *testing.T) {
	page := strings.Repeat("Invoice line with an amount 1.234,56\n", 4)
	for _, c := range []struct {
		text string
		want bool
	}{
		{"", true},
		{"Scanned by CamScanner\f" + pdfTextNote, true},
		{"CamScanner\fCamScanner\fCamScanner\f" + pdfTextNote, true},
		{page + "\f" + pdfTextNote, false},
		{page + "\f" + page + "\f" + pdfTextNote, false},
		{page + "\f" + strings.Repeat("\f", 9) + pdfTextNote, true}, // one page of text in front of nine scanned ones
	} {
		if got := sparsePDFText(c.text); got != c.want {
			t.Errorf("sparsePDFText(%.30q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// A scan used to be refused ("No readable text found"). It is kept now, with
// its pages as pictures next to it, and they go when the upload goes.
func TestScannedPDFKeepsItsPagesAsPictures(t *testing.T) {
	needPoppler(t)
	s, h, _ := testServer(t)
	_, u := person(t, s, h, "scan@example.test", "admin", true)
	ctx := context.Background()

	up, err := s.saveUpload(ctx, u.ID, "contract.pdf", drawnPDF(3))
	if err != nil {
		t.Fatal(err)
	}
	pages := uploadPages(up.Path)
	if len(pages) != 3 || uploadPagesTotal(up.Path) != 3 || up.Mime != "application/pdf" || up.ExtractedText != "" {
		t.Fatalf("pages %v of %d, upload %+v", pages, uploadPagesTotal(up.Path), up)
	}
	if data, _ := os.ReadFile(pages[0]); len(data) < 3 || string(data[:3]) != "\xff\xd8\xff" {
		t.Fatalf("page 1 is not a JPEG (%d bytes)", len(data))
	}
	if note := scanNote(up.Path); !strings.Contains(note, "its 3 pages go to the agent as pictures") {
		t.Fatalf("note %q", note)
	}
	if text := scanText(up.Path, "", 2, 4); !strings.Contains(text, "Its 3 pages = pictures 2–4 of this message") {
		t.Fatalf("text for the agent %q", text)
	}
	s.removeUploadFile(up.Path)
	if _, err := os.Stat(pagesDir(up.Path)); !os.IsNotExist(err) {
		t.Fatalf("page pictures outlived the upload: %v", err)
	}

	// more pages than an agent gets: the first ones, and the note says so
	long, err := s.saveUpload(ctx, u.ID, "archive.pdf", drawnPDF(pdfPagesMax+3))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(uploadPages(long.Path)); n != pdfPagesMax {
		t.Fatalf("%d pages drawn, want %d", n, pdfPagesMax)
	}
	if note := scanNote(long.Path); !strings.Contains(note, fmt.Sprintf("pages 1–%d of %d", pdfPagesMax, pdfPagesMax+3)) || !strings.Contains(note, "left out") {
		t.Fatalf("note %q", note)
	}
	// a PDF with its text stays a text document
	if text := scanNote(filepath.Join(t.TempDir(), "none.pdf")); text != "" {
		t.Fatalf("note for no scan %q", text)
	}
}

// The message that carries a scan carries its pages as pictures, and tells
// the agent which pictures they are.
func TestScannedPDFReachesTheAgentAsPictures(t *testing.T) {
	needPoppler(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "scansend@example.test", "admin", true)
	argsPath := fakeClaude(t, s, root)
	inputsPath := filepath.Join(root, "inputs.jsonl")
	argJSON, _ := json.Marshal(argsPath)
	inputJSON, _ := json.Marshal(inputsPath)
	script := `#!/usr/bin/env python3
import sys, json
if sys.argv[1:2] == ['auth']:
    print('{}')
    sys.exit(0)
json.dump(sys.argv[1:], open(` + string(argJSON) + `, 'w'))
for line in sys.stdin:
    msg = json.loads(line)
    if msg.get('type') != 'user':
        continue
    with open(` + string(inputJSON) + `, 'a') as out:
        out.write(json.dumps(msg) + '\n')
    print(json.dumps({'type':'system','subtype':'init','session_id':'scan-session'}), flush=True)
    print(json.dumps({'type':'result','subtype':'success','is_error':False}), flush=True)
`
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	up, err := s.saveUpload(context.Background(), u.ID, "contract.pdf", drawnPDF(2))
	if err != nil {
		t.Fatal(err)
	}
	th := thread(t, s, u.ID, root)
	defer s.rt.stop(th.ID)
	c.want("POST", "/api/v1/threads/"+th.ID+"/messages", map[string]any{"text": "What does it say?", "upload_ids": []string{up.ID}}, 200, nil)

	var msg struct {
		Message struct {
			Content []struct {
				Type   string
				Text   string
				Source struct {
					MediaType string `json:"media_type"`
				}
			}
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(inputsPath)
		if line, _, ok := strings.Cut(string(data), "\n"); ok && json.Unmarshal([]byte(line), &msg) == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent got no message")
		}
		time.Sleep(10 * time.Millisecond)
	}
	images, text := 0, ""
	for _, block := range msg.Message.Content {
		if block.Type == "image" && block.Source.MediaType == "image/jpeg" {
			images++
		}
		text += block.Text
	}
	if images != 2 || !strings.Contains(text, "What does it say?") || !strings.Contains(text, "contract.pdf") || !strings.Contains(text, "Its 2 pages = pictures 1–2 of this message") {
		t.Fatalf("%d pictures, text %q", images, text)
	}
}

// A scan attached to a panel's question: its pages join the pictures (after
// the person's own), as many as a panel has room for.
func TestScannedPDFInAPanelBecomesPictures(t *testing.T) {
	needPoppler(t)
	s, h, _ := testServer(t)
	_, u := person(t, s, h, "scanpanel@example.test", "admin", true)
	ctx := context.Background()
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")
	pic, err := s.saveUpload(ctx, u.ID, "icon.png", png)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := s.saveUpload(ctx, u.ID, "contract.pdf", drawnPDF(2))
	if err != nil {
		t.Fatal(err)
	}
	text, pictures, used, err := s.panelFiles(ctx, u, []string{scan.ID, pic.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(pictures) != 3 || pictures[0] != pic.ID || len(used) != 1 || !strings.Contains(text, "## Attached file: contract.pdf") || !strings.Contains(text, "its pages 1–2 are pictures 2–3 attached to the question") {
		t.Fatalf("pictures %v, used %d, text %q", pictures, len(used), text)
	}
	if page, err := s.store.GetUpload(ctx, u.ID, pictures[1]); err != nil || page.Mime != "image/jpeg" || page.Name != "contract page 1.jpg" {
		t.Fatalf("page picture %+v: %v", page, err)
	}
	if _, err := s.panelImages(ctx, u, pictures); err != nil {
		t.Fatal(err)
	}
	// more pages than there is room for: the first ones, and the panel is told
	long, err := s.saveUpload(ctx, u.ID, "archive.pdf", drawnPDF(panelImagesMax+2))
	if err != nil {
		t.Fatal(err)
	}
	text, pictures, _, err = s.panelFiles(ctx, u, []string{long.ID})
	if err != nil || len(pictures) != panelImagesMax || !strings.Contains(text, "the pages after those are not included") {
		t.Fatalf("%d pictures, text %q: %v", len(pictures), text, err)
	}
}
