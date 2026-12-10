package server

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// Pictures pasted into a panel's question go to every participant as its own
// copy with the first message; the panel keeps the originals (not cleaned up
// as unsent) until it is deleted.
func TestPanelPicturesReachEveryone(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "pics@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")
	pic, err := s.saveUpload(ctx, u.ID, "icon.png", png)
	if err != nil {
		t.Fatal(err)
	}
	seats := []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}}

	var started struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "Redesign it", "depth": "quick", "seats": seats, "upload_ids": []string{pic.ID}}, 201, &started)
	p := panelDone(t, s, started.ID)
	if len(p.Spec.Images) != 1 || p.Spec.Images[0].ID != pic.ID || p.Spec.Images[0].Name != "icon.png" {
		t.Fatalf("panel images %+v", p.Spec.Images)
	}
	ps, _ := s.store.PanelSeats(ctx, p.ID)
	copies := map[string]bool{}
	for _, st := range ps {
		ups := s.store.UploadsOfThread(ctx, st.ThreadID)
		if len(ups) != 1 || ups[0].ID == pic.ID {
			t.Fatalf("participant %s pictures %+v", st.Label, ups)
		}
		copies[ups[0].ID] = true
		items, _ := s.store.ListItems(ctx, st.ThreadID)
		if len(items) == 0 || !strings.Contains(items[0].Body, "A picture comes with this message") {
			t.Fatalf("first message of %s: %+v", st.Label, items)
		}
	}
	if len(copies) != len(ps) {
		t.Fatalf("copies %v", copies)
	}
	// the original is not an unsent upload to clean up
	orphans, _ := s.store.OrphanUploads(ctx, store.FormatTime(time.Now().Add(time.Hour)))
	for _, o := range orphans {
		if o.ID == pic.ID {
			t.Fatal("the panel's picture would be cleaned up")
		}
	}
	// an attached picture cannot start a second panel
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "Again", "depth": "quick", "seats": seats, "upload_ids": []string{copiesKey(copies)}}, 400, nil)

	// running it again takes the pictures along, as the new panel's own copies
	var again struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels/"+p.ID+"/again", nil, 201, &again)
	p2 := panelDone(t, s, again.ID)
	if len(p2.Spec.Images) != 1 || p2.Spec.Images[0].ID == pic.ID || p2.Spec.Images[0].Name != "icon.png" {
		t.Fatalf("again: panel images %+v", p2.Spec.Images)
	}
	// changing it first: the start sheet gets fresh copies to send with the new question
	var copied []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	c.want("POST", "/api/v1/panels/"+p.ID+"/pictures", nil, 200, &copied)
	if len(copied) != 1 || copied[0].ID == pic.ID || copied[0].Name != "icon.png" || copied[0].URL == "" {
		t.Fatalf("picture copies %+v", copied)
	}
	var edited struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "Redesign it, rounder", "depth": "quick", "seats": seats, "upload_ids": []string{copied[0].ID}}, 201, &edited)
	p3 := panelDone(t, s, edited.ID)
	if len(p3.Spec.Images) != 1 || p3.Spec.Images[0].ID != copied[0].ID {
		t.Fatalf("edited: panel images %+v", p3.Spec.Images)
	}

	if err := s.deletePanel(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, other := range []*store.Panel{p2, p3} {
		if _, err := s.store.GetUpload(ctx, u.ID, other.Spec.Images[0].ID); err != nil {
			t.Fatalf("deleting the first panel took panel %s's picture: %v", other.ID, err)
		}
	}
	if _, err := s.store.GetUpload(ctx, u.ID, pic.ID); err == nil {
		t.Fatal("the panel's picture outlived it")
	}
	if _, err := os.Stat(pic.Path); !os.IsNotExist(err) {
		t.Fatalf("picture file left: %v", err)
	}
}

func copiesKey(m map[string]bool) string {
	for k := range m {
		return k
	}
	return ""
}

// A file attached to a panel's question (a PDF, a Word file, a text file)
// joins the material as its text, the same for every participant; the
// upload goes once the panel has it. A picture beside it stays a picture.
func TestPanelFilesJoinTheMaterial(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "files@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	doc, err := s.saveUpload(ctx, u.ID, "Izvod.md", []byte("JIB 4405080580007, sjediste Banja Luka"))
	if err != nil {
		t.Fatal(err)
	}
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")
	pic, err := s.saveUpload(ctx, u.ID, "logo.png", png)
	if err != nil {
		t.Fatal(err)
	}
	seats := []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}}
	var started struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "brainstorm", "question": "Ideas for the website", "depth": "quick", "seats": seats, "upload_ids": []string{doc.ID, pic.ID}}, 201, &started)
	p := panelDone(t, s, started.ID)
	if !strings.Contains(p.Material, "## Attached file: Izvod.md") || !strings.Contains(p.Material, "4405080580007") {
		t.Fatalf("material %q", p.Material)
	}
	if len(p.Spec.Images) != 1 || p.Spec.Images[0].ID != pic.ID {
		t.Fatalf("pictures %+v", p.Spec.Images)
	}
	if _, err := s.store.GetUpload(ctx, u.ID, doc.ID); err == nil {
		t.Fatal("the file's upload was kept after its text joined the material")
	}
	// it cannot be used twice
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "Again", "depth": "quick", "seats": seats, "upload_ids": []string{doc.ID}}, 400, nil)
	// only a file, no question: still a panel
	doc2, _ := s.saveUpload(ctx, u.ID, "plan.txt", []byte("Refine this plan"))
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "refine", "depth": "quick", "seats": seats, "upload_ids": []string{doc2.ID}}, 201, &started)
	if p := panelDone(t, s, started.ID); !strings.Contains(p.Material, "Refine this plan") {
		t.Fatalf("refine material %q", p.Material)
	}
}
