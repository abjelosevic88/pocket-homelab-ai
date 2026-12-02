package server

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// A scored Refine panel, after claude-octopus's /octo:refine: the judges
// score each version 0–100 against a rubric that is fixed for the whole
// panel, and the panel goes round by round (rewrite, verdicts) until their
// average reaches the target, two rounds in a row bring no better score, or
// the rounds allowed are used up. When it stops on anything but the target,
// the best-scored version becomes the current one again.

// panelRubricDefault is the rubric when the person gives none.
const panelRubricDefault = `1. Correct (20): no factual, technical or logical mistakes.
2. Complete (20): it covers what it has to; a reader would not hit a gap.
3. Workable (20): it can be carried out as written; the order and the dependencies are right.
4. Clear (20): someone without the background can follow it.
5. Risks (20): the serious risks are named and dealt with.`

var panelMaxRoundsByDepth = []int{2, 3, 5}

func scored(p *store.Panel) bool { return p.Kind == "refine" && p.Spec.Target > 0 }

// scoredRefine sets a new Refine panel up to be scored: only the first
// verdicts are planned; each round after them is added as it is needed.
func scoredRefine(p *store.Panel, target int, rubric string, depth int) {
	p.Spec.Target = min(max(target, 50), 100)
	p.Spec.Rubric = strings.TrimSpace(rubric)
	if p.Spec.Rubric == "" {
		p.Spec.Rubric = panelRubricDefault
	}
	if len(p.Spec.Rubric) > 6000 {
		p.Spec.Rubric = p.Spec.Rubric[:6000]
	}
	p.Spec.MaxRounds = panelMaxRoundsByDepth[depth]
	if len(p.Spec.Stages) > 1 {
		p.Spec.Stages = p.Spec.Stages[:1]
	}
}

// panelScoreNote is what judges and the editor are told about the scoring.
func panelScoreNote(p *store.Panel, editor bool) string {
	if editor {
		return fmt.Sprintf("\nThe judges score each version 0–100 against this rubric, and the panel stops when their average reaches %d. Aim the rewrite at the criteria that scored lowest, without losing what scored well:\n\n%s\n", p.Spec.Target, p.Spec.Rubric)
	}
	return fmt.Sprintf("\nScore it against this rubric. The rubric is fixed for the whole panel: do not change it, reweigh it or add criteria. Score each criterion with a short reason, then give the total on a line of its own, exactly like `Score: 73/100`. Score what is written, not what it could become; the target is %d, but do not round up to reach it.\n\n%s\n", p.Spec.Target, p.Spec.Rubric)
}

var panelScoreRe = regexp.MustCompile(`(?i)\bscore\W{0,4}[:=]\W{0,4}(\d{1,3}(?:\.\d+)?)\s*(?:/\s*100|%)?`)

// parseScore finds the total a judge gave (the last "Score: N/100").
func parseScore(text string) (int, bool) {
	m := panelScoreRe.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[len(m)-1][1], 64)
	if err != nil || f < 0 || f > 100 {
		return 0, false
	}
	return int(math.Round(f)), true
}

// scoreRound takes the scores of the verdicts just given and decides whether
// the panel goes on: another rewrite and verdicts, or the end (p.Spec.Stages
// is then left to end with this step). Only the last step planned decides; a
// round the person asked for keeps the steps it came with.
func (s *Server) scoreRound(ctx context.Context, p *store.Panel, seats []*store.PanelSeat) {
	answers, err := s.store.PanelAnswers(ctx, p.ID)
	if err != nil {
		return
	}
	label := map[int64]string{}
	for _, st := range seats {
		if !st.Chair {
			label[st.ID] = st.Label
		}
	}
	sc := store.PanelScore{Stage: p.Stage, Avg: -1, Each: []store.SeatScore{}}
	if cur := s.currentVersion(ctx, p); cur != nil {
		sc.Version = cur.N
	}
	sum := 0
	for _, a := range answers {
		if a.Stage != p.Stage || label[a.SeatID] == "" {
			continue
		}
		if n, ok := parseScore(a.Text); ok {
			sc.Each = append(sc.Each, store.SeatScore{Label: label[a.SeatID], Score: n})
			sum += n
		}
	}
	if len(sc.Each) > 0 {
		sc.Avg = math.Round(float64(sum)/float64(len(sc.Each))*10) / 10
	}
	p.Spec.Scores = append(p.Spec.Scores, sc)
	if p.Stage != len(p.Spec.Stages)-1 {
		return
	}
	rewrites := 0
	for _, st := range p.Spec.Stages {
		if st.Who == "chair" {
			rewrites++
		}
	}
	stop := ""
	switch {
	case sc.Avg >= float64(p.Spec.Target):
		stop = fmt.Sprintf("Reached %s of %d on version %d.", fmtScore(sc.Avg), p.Spec.Target, sc.Version)
	case stalled(p.Spec.Scores):
		stop = fmt.Sprintf("Stopped below the target of %d: two rounds in a row brought no better score.", p.Spec.Target)
	case rewrites >= p.Spec.MaxRounds:
		stop = fmt.Sprintf("Stopped below the target of %d after %d rewrites, the most at this depth (Another round goes on).", p.Spec.Target, rewrites)
	}
	if stop == "" {
		p.Spec.Stages = append(p.Spec.Stages,
			store.PanelStage{Name: fmt.Sprintf("Version %d", sc.Version+1), Who: "chair", Sees: "all", Prompt: fmt.Sprintf("These are the verdicts and scores on version %d (average %s, target %d). ", sc.Version, fmtScore(sc.Avg), p.Spec.Target) + panelRefineRewrite},
			store.PanelStage{Name: fmt.Sprintf("Scores on version %d", sc.Version+1), Who: "all", Sees: "revision", Prompt: panelRefineAgain})
		return
	}
	// below the target: the best version is the outcome
	if best := bestScore(p.Spec.Scores); best != nil && sc.Avg < float64(p.Spec.Target) && best.Version != sc.Version && best.Avg > sc.Avg {
		if list, err := s.store.PanelVersions(ctx, p.ID); err == nil {
			for _, v := range list {
				if v.N == best.Version {
					nv := &store.PanelVersion{Text: v.Text, Source: "restore", Note: fmt.Sprintf("Version %d scored best (%s)", v.N, fmtScore(best.Avg)), Stage: p.Stage}
					if s.addVersion(ctx, p, nv) == nil {
						stop += fmt.Sprintf(" Version %d scored best (%s), so it is the current one again (as version %d).", v.N, fmtScore(best.Avg), nv.N)
						p.Spec.EditorKnows = 0
					}
					break
				}
			}
		}
	}
	p.Spec.ScoreNote = stop
	s.log.Info("scored refine stops", "panel", p.ID, "why", stop)
}

// stalled: the last two rounds were each no better than every round before them.
func stalled(list []store.PanelScore) bool {
	if len(list) < 3 {
		return false
	}
	n := len(list)
	before := -1.0
	for _, sc := range list[:n-2] {
		before = math.Max(before, sc.Avg)
	}
	return list[n-2].Avg <= before && list[n-1].Avg <= math.Max(before, list[n-2].Avg)
}

func bestScore(list []store.PanelScore) *store.PanelScore {
	var best *store.PanelScore
	for i := range list {
		if list[i].Avg >= 0 && (best == nil || list[i].Avg > best.Avg) {
			best = &list[i]
		}
	}
	return best
}

func fmtScore(f float64) string {
	if f < 0 {
		return "no score"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}
