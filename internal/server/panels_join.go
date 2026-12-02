package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// Participants who join a panel later. They go through the steps they
// missed (what the others wrote is not asked again: their answers are kept
// and handed over as usual), and the summary writer writes the outcome once
// more with everyone in it. The earlier outcome stays as a step of its own.
// A panel that is still at work pauses for a moment while they are added;
// its participants keep working. In a Refine panel the newcomers judge the
// current version in another round.

type panelJoin struct {
	Seats []store.PanelSeatSpec `json:"seats"`
	// Chair: another summary writer from now on (nil = the one it has).
	Chair *store.PanelSeatSpec `json:"chair"`
	// Note: what the person wants the summary writer to weigh this time.
	Note string `json:"note"`
}

func (s *Server) handlePanelJoin(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	var in panelJoin
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	p := s.panel(w, r)
	if p == nil {
		return
	}
	np, err := s.joinPanel(r.Context(), userFrom(r.Context()), p.ID, in)
	if err != nil {
		s.fail(w, err, "join panel")
		return
	}
	writeJSON(w, http.StatusOK, s.viewPanel(r.Context(), np, true))
}

// joinPanel adds participants (and maybe another summary writer) to a panel
// and sets it going again.
func (s *Server) joinPanel(ctx context.Context, u *store.User, id string, in panelJoin) (*store.Panel, error) {
	if !u.MayRun() {
		return nil, errForbidden("an admin has not allowed you to run agents on this server")
	}
	if len(in.Seats) == 0 && in.Chair == nil {
		return nil, badRequest("Pick who joins")
	}
	p, err := s.store.GetPanel(ctx, u.ID, id)
	if err != nil {
		return nil, err
	}
	if hasVersions(p) && p.Status == "running" {
		return nil, errConflict("The panel is in the middle of a round; add them when it is done, or stop it first")
	}
	for i := range in.Seats {
		sp := &in.Seats[i]
		sp.Role = strings.TrimSpace(sp.Role)
		if len(sp.Role) > 80 {
			sp.Role = sp.Role[:80]
		}
		if panelWorktreeKind(p.Kind) && sp.HostID != p.Spec.HostID {
			return nil, badRequest("For " + p.Spec.KindName + " every participant has to run on the machine the project folder is on")
		}
		if err := s.checkSeat(ctx, u, *sp); err != nil {
			return nil, badRequest(providerName(sp.Provider) + ": " + err.Error())
		}
		if used, _, ok := s.rt.loginUsed(seatLimitsKey(*sp), s.seatModelNames(ctx, *sp)...); ok && used >= 0.999 {
			return nil, badRequest(providerName(sp.Provider) + ": its plan limit is used up")
		}
	}
	if in.Chair != nil {
		in.Chair.Role = ""
		if panelWorktreeKind(p.Kind) && in.Chair.HostID != p.Spec.HostID {
			return nil, badRequest("The judge has to run on the machine the project folder is on, to read the results")
		}
		if err := s.checkSeat(ctx, u, *in.Chair); err != nil {
			return nil, badRequest("The summary writer (" + providerName(in.Chair.Provider) + "): " + err.Error())
		}
	}

	// a panel at work stops for the moment it takes (its participants carry
	// on with what they were asked); whatever happens below, it goes on after
	if err := s.pausePanel(id); err != nil {
		return nil, err
	}
	defer s.goPanel(id) // runs after the unlock below: nothing to do for a panel that is not running
	unlock := s.lockPanel(id)
	defer unlock()
	p, err = s.store.GetPanel(ctx, u.ID, id)
	if err != nil {
		return nil, err
	}
	if hasVersions(p) {
		if p.Status == "running" {
			return nil, errConflict("The panel is in the middle of a round; add them when it is done, or stop it first")
		}
		if chat, _ := s.store.PanelChat(ctx, p.ID); panelChatWorking(chat) {
			return nil, errConflict("The editor is still answering in the chat; wait for it first")
		}
	}
	seats, err := s.store.PanelSeats(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	members, next, idx := 0, 'A', 0
	var chair *store.PanelSeat // the summary writer it has now
	for _, st := range seats {
		idx = max(idx, st.Idx+1)
		if st.Chair {
			if seatActive(st) {
				chair = st
			}
			continue
		}
		members++
		if l := []rune(st.Label); len(l) == 1 && l[0] >= next {
			next = l[0] + 1
		}
	}
	if int(next-'A')+len(in.Seats) > panelMaxSeats {
		return nil, badRequest(fmt.Sprintf("A panel has at most %d participants (A to %c)", panelMaxSeats, 'A'+panelMaxSeats-1))
	}
	if p.Kind == "debate" && len(in.Seats)%2 == 1 {
		return nil, badRequest("Add two at a time to a debate: one for each side")
	}
	chairStage := -1
	for i, sg := range p.Spec.Stages {
		if sg.Who == "chair" {
			chairStage = i
		}
	}
	if chairStage < 0 && len(in.Seats) == 0 {
		return nil, badRequest("This panel has no summary writer to change")
	}

	joined := []string{}
	for i, sp := range in.Seats {
		if sides := panelSides(p.Kind); len(sides) > 0 {
			sp.Role = sides[(members+i)%len(sides)]
		}
		st := &store.PanelSeat{PanelID: p.ID, Idx: idx, Label: string(next), PanelSeatSpec: sp, Asked: -1, State: "waiting"}
		if err := s.store.AddPanelSeat(ctx, st); err != nil {
			return nil, err
		}
		joined = append(joined, "Participant "+st.Label)
		idx++
		next++
	}
	// another summary writer: the one before keeps what it wrote, and writes no more
	newChair := in.Chair != nil && (chair == nil || !sameSeatSpec(chair.PanelSeatSpec, *in.Chair))
	if newChair {
		if chair != nil {
			chair.State = "replaced"
			if err := s.store.SavePanelSeat(ctx, chair); err != nil {
				return nil, err
			}
		}
		nc := &store.PanelSeat{PanelID: p.ID, Idx: idx, Chair: true, PanelSeatSpec: *in.Chair, Asked: -1, State: "waiting"}
		if err := s.store.AddPanelSeat(ctx, nc); err != nil {
			return nil, err
		}
		chair = nc
	}
	s.log.Info("panel: participants joined", "panel", p.ID, "joined", len(in.Seats), "new_chair", newChair, "status", p.Status)

	if hasVersions(p) { // a Refine panel: they judge the current version, the editor rewrites it
		if err := s.panelRoundLocked(ctx, p, in.Note); err != nil {
			return nil, err
		}
		s.panelChanged(p)
		return p, nil
	}

	// the outcome is written again when the summary writer has written it (or
	// is at it): the last summary step once more, everyone in it
	written := false
	if chairStage >= 0 {
		answers, err := s.store.PanelAnswers(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, st := range seats {
			if st.Chair && st.Asked >= chairStage {
				written = true
			}
			for _, a := range answers {
				if a.SeatID == st.ID && st.Chair && a.Stage == chairStage {
					written = true
				}
			}
		}
	}
	if written {
		sg := p.Spec.Stages[chairStage]
		again := sg
		var why []string
		if len(joined) > 0 {
			why = append(why, "New participants joined the panel after it was written: "+strings.Join(joined, ", ")+". Their answers are below with everyone else's.")
		}
		if newChair && len(seats) > 0 {
			why = append(why, "You take over writing this from the one who wrote it before.")
		}
		if note := strings.TrimSpace(in.Note); note != "" {
			why = append(why, "The person asks for this time: "+tailHead(note, 4000))
		}
		again.Prompt = strings.Join(why, " ") + " Write it again in full, counting everyone (votes, who holds which view), so it replaces the earlier one.\n\n" + sg.Prompt
		// the earlier one keeps its place as a step, named after who it covered
		p.Spec.Stages[chairStage].Name = sg.Name + " · " + seatSpan(seats)
		p.Spec.Stages = append(p.Spec.Stages, again)
		p.Result = ""
	}
	p.Stage = 0 // from the start: whoever answered a step already is not asked it again
	p.Status, p.Error, p.FinishedAt, p.StageAt = "running", "", "", store.Now()
	p.Spec.ChairSwap = false
	if err := s.store.SavePanel(ctx, p); err != nil {
		return nil, err
	}
	s.panelChanged(p)
	return p, nil
}

// pausePanel stops a panel's run in this process without stopping its
// participants (they keep working on what they were asked).
func (s *Server) pausePanel(id string) error {
	panelRunsMu.Lock()
	run := panelRuns[panelKey{s, id}]
	panelRunsMu.Unlock()
	if run == nil {
		return nil
	}
	run.cancel()
	select {
	case <-run.done:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the panel did not pause in time; try again")
	}
}

func sameSeatSpec(a, b store.PanelSeatSpec) bool {
	return a.Provider == b.Provider && a.Model == b.Model && a.Effort == b.Effort && a.AccountID == b.AccountID && a.HostID == b.HostID && a.HostHome == b.HostHome
}

// seatSpan names the participants an earlier summary step covered: "A–E",
// or "A, B, D" with gaps.
func seatSpan(seats []*store.PanelSeat) string {
	letters := []rune{}
	for _, st := range seats {
		if st.Chair || len(st.Label) != 1 || st.State == "failed" || st.State == "skipped" {
			continue
		}
		letters = append(letters, []rune(st.Label)[0])
	}
	if len(letters) == 0 {
		return "before"
	}
	run := true
	for i := 1; i < len(letters); i++ {
		if letters[i] != letters[i-1]+1 {
			run = false
		}
	}
	if run && len(letters) > 2 {
		return string(letters[0]) + "–" + string(letters[len(letters)-1])
	}
	out := make([]string, len(letters))
	for i, l := range letters {
		out[i] = string(l)
	}
	return strings.Join(out, ", ")
}
