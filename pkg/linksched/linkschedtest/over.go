package linkschedtest

import (
	"fmt"
	"strings"
	"time"
)

// keepNotes is how many bookings a report shows.
const keepNotes = 8

// OverBudget (Clarified 2027-01): while a budget holds, the report shows the bytes of all work that the budget did
// not let go (Interactive, Health, and work that already ran when the budget was set) above the rate times the
// time since it was set; a paused budget has rate 0. The judge counts the bytes from the trace and compares the
// count with each snapshot taken while a budget holds. A chunk counts when it is granted, the rest of the bytes of
// a piece when it ends; work nested under a grant counts as that grant does.

// floorClass says whether the class is Interactive or Health.
func (c Class) floorClass() bool { return c == Interactive || c == Health }

// bookOver counts n bytes of work w, if the budget that holds did not let it go.
func (j *judge) bookOver(w *work, n int64) {
	g := w.g
	if !j.budgetActive(g) || n <= 0 {
		return
	}
	root := w
	if w.nested {
		root = w.parent
	}
	var why string
	switch {
	case j.budgetByPlaces(g) && (w.aboveGen == g.budgetGen || root.aboveGen == g.budgetGen):
		why = "took a place above the limit"
		if w.aboveGen == g.budgetGen {
			why += ": " + w.aboveNote
		} else {
			why += ", its root: " + root.aboveNote
		}
	case j.budgetByPlaces(g) && (w.heldOverGen == g.budgetGen || root.heldOverGen == g.budgetGen):
		why = "ran at the set, when more places were held than the limit"
	case !j.budgetByBytes(g):
		return // the report counts only what the budget did not let go: without a total rate or pause, no bytes
	case j.effClass(w).floorClass():
		why = "floor class"
	case j.ranAtSet(w):
		why = "ran when the budget was set"
	case j.ranAtSet(root):
		why = "its root ran when the budget was set"
	default:
		return
	}
	g.overBytes += n
	under := ""
	if w.nested { // which grant the judge holds it under: the root, with its class, state and the time it ran at the set
		under = fmt.Sprintf(", nested own %v under id %d (class %v, state %v, ran at set %v)",
			w.class, w.parent.id, w.parent.class, w.parent.state, j.ranAtSet(w.parent))
	}
	g.overNotes = append(
		g.overNotes,
		fmt.Sprintf("%v: id %d %v %d bytes (%s%s)", j.now, w.id, j.effClass(w), n, why, under),
	)
	if len(g.overNotes) > keepNotes {
		g.overNotes = g.overNotes[len(g.overNotes)-keepNotes:]
	}
}

// checkOver compares the report of a snapshot, taken while a budget holds, with the bytes above the rate.
// budgetByBytes says whether the budget that holds counts bytes: a pause of the whole group or a rate for it. A pause
// or a limit of one class alone never makes the bytes of other classes over the budget.
func (j *judge) budgetByBytes(g *group) bool {
	return j.budgetActive(g) && (g.budget.Total.Paused || g.budget.Total.BytesPerSecond > 0)
}

// budgetByPlaces says whether the budget that holds has only a limit of places for the whole group: the report
// counts the bytes of the work that took a place above the limit.
func (j *judge) budgetByPlaces(g *group) bool {
	return j.budgetActive(g) && !j.budgetByBytes(g) && g.budget.Total.Places > 0
}

// checkOver compares the report of a snapshot, taken while a budget holds, with what the budget did not let go.
func (j *judge) checkOver(g *group, over int64) {
	if !j.budgetActive(g) {
		return
	}
	var rate int64
	if b := &g.budget; !b.Total.Paused {
		rate = max(b.Total.BytesPerSecond, 0)
	}
	elapsed := j.now - g.budgetAt
	allowed := rate * int64(elapsed) / int64(time.Second)
	want := max(g.overBytes-allowed, 0)
	if !j.budgetByBytes(g) && !j.budgetByPlaces(g) {
		want = 0 // neither a total rate nor a total pause nor a limit of places: nothing is over
	}
	slack := rate*int64(j.p.Slack)/int64(time.Second) + 1 // the report may differ by the time of a snapshot
	if over < want-slack || over > want+slack {
		j.violatef(
			RuleBudget,
			0,
			g.name,
			"OverBudget is %d, the trace gives %d: %d bytes beyond the rate over %v; budget %s; last bookings: %s",
			over,
			want,
			g.overBytes,
			elapsed,
			g.setNote,
			strings.Join(g.overNotes, "; "),
		)
	}
}
