package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A scan (or a photo saved as PDF) has no text for pdftotext to take out, so
// the agent used to get nothing and the upload was refused. Its pages are
// drawn as pictures instead (pdftoppm, poppler-utils) and kept next to the
// PDF in "<file>.pages"; a message carrying the PDF carries those pictures.
const (
	pdfPagesMax      = 20   // pages of one scan an agent gets
	pdfPageEdge      = 1600 // px on the long side: small print stays readable
	pdfSparsePerPage = 50   // fewer letters per page than this: a scan with a stamp or a "Scanned by …" line
	messagePagesMax  = 40   // page pictures in one message, over all its scans
)

// pdfTextNote ends the text of every PDF (pdfTextResult).
const pdfTextNote = "\n[PDF text only; first 100 pages at most. Layout, images and signatures are not verified.]"

// sparsePDFText: what pdftotext found is nothing, or too little to be the
// document (pages end with a form feed in its output).
func sparsePDFText(text string) bool {
	text, _, _ = strings.Cut(text, pdfTextNote)
	letters := 0
	for _, r := range text {
		if !unicode.IsSpace(r) {
			letters++
		}
	}
	pages := strings.Count(text, "\f")
	if pages < 1 {
		pages = 1
	}
	return letters < pdfSparsePerPage*pages
}

func pagesDir(path string) string { return path + ".pages" }

// renderPDFPages draws the first pages of the stored PDF as JPEGs and returns
// how many there are, and how many pages the PDF has (0: not known). No
// pictures when pdftoppm is missing or cannot read the file.
func renderPDFPages(ctx context.Context, path string) (drawn, total int) {
	pdftoppm := popplerTool("pdftoppm")
	if pdftoppm == "" {
		return 0, 0
	}
	dir := pagesDir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, 0
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// Pictures only: pdftoppm runs no JavaScript and fetches nothing.
	cmd := exec.CommandContext(ctx, pdftoppm, "-f", "1", "-l", strconv.Itoa(pdfPagesMax), "-scale-to", strconv.Itoa(pdfPageEdge),
		"-jpeg", "-jpegopt", "quality=80", path, filepath.Join(dir, "p"))
	if err := cmd.Run(); err != nil {
		os.RemoveAll(dir) // a half-written page is no page
		return 0, 0
	}
	drawn = len(uploadPages(path))
	if drawn == 0 {
		os.RemoveAll(dir)
		return 0, 0
	}
	total = pdfPageCount(ctx, path)
	if total < drawn {
		total = drawn
		if drawn == pdfPagesMax {
			total = 0 // there may be more; pdfinfo did not say
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "total"), []byte(strconv.Itoa(total)), 0o600)
	return drawn, total
}

// popplerTool finds one of poppler's programs: on the PATH, or next to
// pdftotext (a server may have only that one linked into the PATH). "" when
// it is not installed.
func popplerTool(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	text, err := exec.LookPath("pdftotext")
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(text); err == nil {
		text = real
	}
	p := filepath.Join(filepath.Dir(text), name)
	if st, err := os.Stat(p); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
		return ""
	}
	return p
}

// pdfPageCount asks pdfinfo (poppler-utils, like pdftoppm); 0 when it cannot say.
func pdfPageCount(ctx context.Context, path string) int {
	pdfinfo := popplerTool("pdfinfo")
	if pdfinfo == "" {
		return 0
	}
	out, err := exec.CommandContext(ctx, pdfinfo, path).Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "Pages:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(rest))
			return n
		}
	}
	return 0
}

// uploadPages lists the page pictures of a stored scan, in page order (none
// for every other upload).
func uploadPages(path string) []string {
	entries, err := os.ReadDir(pagesDir(path)) // sorted by name; pdftoppm pads the numbers
	if err != nil {
		return nil
	}
	var pages []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jpg") {
			pages = append(pages, filepath.Join(pagesDir(path), e.Name()))
		}
	}
	return pages
}

// uploadPagesTotal is how many pages the scan has (0: not known).
func uploadPagesTotal(path string) int {
	b, err := os.ReadFile(filepath.Join(pagesDir(path), "total"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// pagesOf reads "pages 1–20 of 34", "its 3 pages", "its page".
func pagesOf(drawn, total int) string {
	switch {
	case total > drawn:
		return fmt.Sprintf("pages 1–%d of %d", drawn, total)
	case total == 0 && drawn == pdfPagesMax:
		return fmt.Sprintf("its first %d pages", drawn)
	case drawn == 1:
		return "its page"
	}
	return fmt.Sprintf("its %d pages", drawn)
}

// scanNote tells the person what happens to a scan they attached ("" for
// every other upload).
func scanNote(path string) string {
	drawn := len(uploadPages(path))
	if drawn == 0 {
		return ""
	}
	total := uploadPagesTotal(path)
	note := "A scan with no text inside: " + pagesOf(drawn, total) + " go to the agent as pictures."
	if drawn == 1 {
		note = "A scan with no text inside: its page goes to the agent as a picture."
	}
	if total > drawn || (total == 0 && drawn == pdfPagesMax) {
		note += " The rest is left out; split the PDF to send more."
	}
	return note
}

// scanText is what the agent reads in place of a scan's text: where its pages
// are among the message's pictures (first, last: 1-based), then the little
// text there was.
func scanText(path, extracted string, first, last int) string {
	drawn := last - first + 1
	where := fmt.Sprintf("pictures %d–%d of this message, in page order", first, last)
	if drawn == 1 {
		where = fmt.Sprintf("picture %d of this message", first)
	}
	note := "[Scanned PDF with little or no text layer: read it from the page pictures. " + upperFirst(pagesOf(drawn, uploadPagesTotal(path))) + " = " + where + ".]"
	if strings.TrimSpace(extracted) == "" {
		return note
	}
	return note + "\nThe text layer it does have:\n" + extracted
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
