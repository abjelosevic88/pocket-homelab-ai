package server

import (
	"os"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func TestParseScore(t *testing.T) {
	for text, want := range map[string]int{
		"Correct 18/20\nScore: 73/100":       73,
		"**Score: 88/100**":                  88,
		"score = 91":                         91,
		"Score: 60/100 ... final Score: 64%": 64,
		"Total score: 79.6/100":              80,
	} {
		if got, ok := parseScore(text); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"no number here", "Score: 140/100"} {
		if _, ok := parseScore(text); ok {
			t.Errorf("%q: a score was found", text)
		}
	}
}

func TestStalled(t *testing.T) {
	sc := func(v ...float64) []store.PanelScore {
		out := []store.PanelScore{}
		for _, x := range v {
			out = append(out, store.PanelScore{Avg: x})
		}
		return out
	}
	for _, c := range []struct {
		list []float64
		want bool
	}{{[]float64{60, 70}, false}, {[]float64{60, 70, 80}, false}, {[]float64{70, 65, 68}, true}, {[]float64{70, 75, 74}, false}, {[]float64{60, 70, 70, 69}, true}} {
		if got := stalled(sc(c.list...)); got != c.want {
			t.Errorf("%v: %v", c.list, got)
		}
	}
}

// A scored Refine panel stops as soon as the judges reach the target, and
// otherwise goes round by round until the scores stop improving.
func TestScoredRefine(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, _ := person(t, s, h, "scored@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	start := func(material string) *store.Panel {
		var v struct {
			ID string `json:"id"`
		}
		c.want("POST", "/api/v1/panels", map[string]any{"kind": "refine", "material": material, "depth": "quick", "cwd": root, "target": 90,
			"seats": []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}},
			"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &v)
		return panelDone(t, s, v.ID)
	}
	// 95 on the original: done after the first verdicts, nothing rewritten
	p := start("SCORE-HIGH plan: do it.")
	if p.Status != "done" || len(p.Spec.Stages) != 1 || len(p.Spec.Scores) != 1 || p.Spec.Scores[0].Avg != 95 || p.Spec.Scores[0].Version != 1 || !strings.Contains(p.Spec.ScoreNote, "Reached 95 of 90 on version 1") {
		t.Fatalf("high: %+v %+v %q", p.Spec.Stages, p.Spec.Scores, p.Spec.ScoreNote)
	}
	if !strings.Contains(p.Spec.Rubric, "Correct (20)") || p.Spec.MaxRounds != 2 {
		t.Fatalf("rubric %q rounds %d", p.Spec.Rubric, p.Spec.MaxRounds)
	}
	// 60 every round: two rewrites, scored each time, then it stops below the target
	p = start("A plan: do it.")
	if p.Status != "done" || len(p.Spec.Scores) != 3 || len(p.Spec.Stages) != 5 || p.Spec.Scores[2].Version != 3 || !strings.Contains(p.Spec.ScoreNote, "below the target of 90") {
		t.Fatalf("low: %d stages, %+v %q (%s)", len(p.Spec.Stages), p.Spec.Scores, p.Spec.ScoreNote, p.Error)
	}
	if p.Spec.Stages[1].Who != "chair" || p.Spec.Stages[2].Name != "Scores on version 2" {
		t.Fatalf("stages %+v", p.Spec.Stages)
	}
}
