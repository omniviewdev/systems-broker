#!/usr/bin/env bash
# Breaks the scheduler in many ways, one at a time, and shows that the tests turn red.
# Run it from the root of the module, through the runner of the machine:
#
#   bash pkg/linksched/testdata/mutations.sh
#
# A mutation that the tests do not catch ends the script with a failure.
set -u
pkg=pkg/linksched
# The seeds of the judge: those of 1 to 40 whose run on the unchanged tree is green (a seed with a soft
# finding beyond its margin proves nothing); a mutant must turn a green tree red.
if [ -z "${LINKSCHED_ONLY:-}" ] && [ -z "${DRYRUN:-}" ]; then
	red=$(LINKSCHED_ONLY=$(seq -s, 1 40) go test -count=1 -run '^TestJudgeSeeds$' -v ./$pkg/ 2>&1 |
		grep -oE -- '--- FAIL: TestJudgeSeeds/seed[0-9]+' | grep -oE '[0-9]+$' | sort -un)
	LINKSCHED_ONLY=$(seq 1 40 | grep -vxF -f <(printf '%s\n' $red) | paste -sd,)
	export LINKSCHED_ONLY
	echo "seeds $LINKSCHED_ONLY (left out, red on the unchanged tree: $(echo $red))"
fi
survived=0

mutate() { # name file old new [reallink]: with reallink, the scaled real link test runs too
	local name=$1 file=$pkg/$2 old=$3 new=$4 also=${5:-}
	cp "$file" "$file.orig"
	OLD=$old NEW=$new /usr/bin/perl -0777 -i -pe '$c += s/\Q$ENV{OLD}\E/$ENV{NEW}/; END { exit($c ? 0 : 3) }' "$file"
	local rc=$?
	if [ $rc -ne 0 ] || cmp -s "$file" "$file.orig"; then # the mutation must change the file
		mv "$file.orig" "$file"
		echo "ERROR    $name: the text to change was not found (perl $rc), the file is unchanged"
		survived=1
		return
	fi
	if [ -n "${DRYRUN:-}" ]; then # only look whether the text is still there
		mv "$file.orig" "$file"
		echo "found    $name"
		return
	fi
	if ! go test -count=1 -run '^$' ./$pkg/ >/dev/null 2>&1; then # a mutant that does not build proves nothing
		mv "$file.orig" "$file"
		echo "ERROR    $name: the mutant does not build"
		survived=1
		return
	fi
	local out
	out=$(go test -count=1 -timeout 200s ./$pkg/ 2>&1)
	rc=$?
	if [ $rc -eq 0 ] && [ "$also" = reallink ]; then # pacing shows in the time of a real transfer
		out=$(go test -count=1 -timeout 300s -run '^TestRealLink$' ./$pkg/reallink/ 2>&1)
		rc=$?
	fi
	if [ $rc -eq 0 ]; then
		echo "SURVIVED $name"
		survived=1
	else
		first=$(printf '%s\n' "$out" | grep -E '^\s*--- FAIL|judge:|panic:|timed out|stuck|FAIL' | head -2 | tr -s ' ' | cut -c1-150 | paste -sd'|')
		echo "RED      $name :: $first"
	fi
	mv "$file.orig" "$file"
}

if [ -z "${DRYRUN:-}" ] && ! go test -count=1 -timeout 300s ./$pkg/ >/dev/null 2>&1; then
	echo "ERROR    the unchanged tree is red: no mutation can prove anything"
	exit 2
fi

mutate "share ignored" sched.go 'func (s *Scheduler) shareFirst(g *group, adm *[numClasses]bool, top Class, now time.Time) Class {' $'func (s *Scheduler) shareFirst(g *group, adm *[numClasses]bool, top Class, now time.Time) Class {\n\tif true {\n\t\treturn 0\n\t}'
mutate "end of a budget ignored" sched.go 'return g.hasBud && now.Before(g.budget.Until)' 'return g.hasBud'
mutate "lost wakeup after a cancel" sched.go $'\t\ts.move(w, gFreed)\n\t\ts.dispatchAll(w.g)' $'\t\ts.move(w, gFreed)'
mutate "place not returned after a panic" do.go $'\tdefer gr.doneAuto()\n\treturn fn(gr.Context())' $'\tv, err := fn(gr.Context())\n\tgr.doneAuto()\n\treturn v, err'
mutate "a raise of nested work is ignored" grant.go $'\t\tw.ownClass = c\n\t\tw.class = nestedClass(w)' $'\t\tw.class = nestedClass(w)'
mutate "places lowered on a good link" sched.go 'limit := cp.places' 'limit := cp.places - 1'
mutate "last place not kept for the floor" sched.go 'return !cp.floorOn || limit < 2 || g.runLower < limit-1' 'return true'
mutate "Interactive and Health not in turn" sched.go $'		c = ClassInteractive\n		if g.ihLast == ClassInteractive {\n			c = ClassHealth\n		}' $'		c = ClassInteractive'
mutate "MaxWait ignored" sched.go $'	at, ok := c.limit()\n	if !ok {' $'	at, ok := c.limit()\n	if !ok || true {'
mutate "Close leaves the waiters" sched.go $'\t\tif !g.gone {\n\t\t\ts.closeGroup(g)\n\t\t}' $'\t\t_ = g'
mutate "a place freed twice" grant.go $'\tif w.state == gHolding {\n\t\ts.freePlace(w, now)\n\t}\n\ts.leaveChunk(w, ErrDone)' $'\ts.freePlace(w, now)\n\ts.leaveChunk(w, ErrDone)'
mutate "one bad sample in a row is enough" config.go 'defBadInRow      = 3' 'defBadInRow      = 1'
mutate "the good time ignored" link.go 'at.Sub(l.goodSince) >= s.tun.GoodTime' 'true'
mutate "samples never expire" link.go 'return g.lk.hasSample && maxAge > 0 && now.Sub(g.lk.lastSample) >= maxAge' 'return false'
mutate "callers of one read do not join" do.go 'if w = s.joins[key]; w != nil && w.state != gDone && len(w.members) > 0 {' 'if w = s.joins[key]; false {'
mutate "a grant held long is not reported" misc.go $'\t\ts.tr.heldLong(h.g.name, h.class, held)\n\t\tif s.obs != nil {\n\t\t\ts.outbox = append(s.outbox, obsEvent{g: h.g.name, c: h.class, held: held})\n\t\t}' $'\t\t_ = held'
mutate "the places of a budget ignored" sched.go 'if n := b.Total.Places; n > 0 && n < limit {' 'if n := b.Total.Places; false && n > 0 && n < limit {'
mutate "a chunk of the floor is paced" budget.go $'	case c.floorClass():\n		return now\n	case g.budgetActive(now):' $'	case g.budgetActive(now):'
mutate "the stale mark never set on notice" link.go 'if st.Link == g.pub.Link && st.Old == g.pub.Old && st.Budget == g.pub.Budget {' 'if st.Link == g.pub.Link && st.Budget == g.pub.Budget {'
mutate "a place is not given to higher class first" sched.go $'\t\t\tif top == 0 {\n\t\t\t\ttop = c\n\t\t\t}' $'\t\t\ttop = c'
mutate "a view change does not judge waiting work again" views.go $'	for w := s.resHead; w != nil; {\n		next := w.rnext\n		s.requeue(w, now)\n		w = next\n	}' $'	_ = now'
mutate "the level of the class never rises" sched.go 'q.level = max(q.level, kq.counter) // the piece begins' 'q.level = 0 // the piece begins'
mutate "a key that begins to wait ignores the level" queue.go 'kq.counter = max(kq.counter, q.level)' 'kq.counter = max(kq.counter, 0)'
mutate "the key with the highest counter goes first" queue.go 'k.counter < best.counter ||' 'k.counter > best.counter ||'
mutate "equal counters: the key that waits shortest goes first" queue.go 'k.head(wantFront).qseq < best.head(wantFront).qseq' 'k.head(wantFront).qseq > best.head(wantFront).qseq'
mutate "the estimate is not counted at the grant" sched.go 'kq.counter = satAdd(kq.counter, w.charged)' 'kq.counter = kq.counter'
mutate "the true cost is not taken at the end" grant.go 'max(satAdd(kq.counter, max(cost-w.charged, 0))+min(cost-w.charged, 0), 0)' 'kq.counter'
mutate "the exit needs a good sample of each signal that was bad" link.go 'l.goodMask&l.badMask == l.badMask:' 'true:'
mutate "budget places of a class ignored" sched.go 'if n := b.PerClass[c].Places; n > 0 && g.run[c] >= n {' 'if n := b.PerClass[c].Places; false && n > 0 && g.run[c] >= n {'
mutate "a paused total ignored" sched.go 'if b.Total.Paused || b.PerClass[c].Paused {' 'if b.PerClass[c].Paused {'
mutate "work that ran when the budget was set not counted" budget.go 'counts = w.class.floorClass() || ranAtSet' 'counts = w.class.floorClass() || ranAtSet && false'
mutate "the rate of a budget not subtracted from OverBudget" budget.go 'return int64(max(float64(g.budBytes)-allowed, 0))' 'return int64(max(float64(g.budBytes)-allowed*0, 0))'
mutate "buffered bytes are evidence for the gentle start" budget.go 'p.moved <= unsentBytes' 'false' reallink
mutate "the gentle start goes above the threshold" budget.go 'rate = min(rate, s.unmeasuredCap())' 'rate = rate + 0' reallink
mutate "a group with freed work is dropped" sched.go 'g.granted() > 0 || ' ''
mutate "a transfer is not paced in Constrained" budget.go $'	case c == ClassBulk && g.lk.state == StateConstrained:\n		return laterOf(now, g.pace.bulk)' $'	case false:'
mutate "nested cost not booked to the key of the parent" grant.go 'kq.counter = satAdd(kq.counter, max(cost-w.chunked, 0)) // its chunks counted at once' 'kq.counter += 0 // its chunks counted at once'
mutate "nested work ignores the group" grant.go 'pg.g.name != r.Group ||' ''
mutate "a new budget keeps the old pace" budget.go 'gr.pace.total, gr.pace.class = time.Time{}, [numClasses]time.Time{}' '_ = gr'
mutate "a view change does not start waiting work" views.go $'\t\tif !g.gone {\n\t\t\ts.dispatchAll(g)\n\t\t}' $'\t\t_ = g'
mutate "visibility lowers Interactive" views.go 'if (c.class == ClassView || c.class == ClassBackground) && len(c.res) > 0 {' 'if len(c.res) > 0 {'
mutate "a transfer does not give way to Interactive and Health" budget.go 'return c != 0 && c < w.class' 'return c != 0 && c < w.class && c >= ClassView'
mutate "a paced transfer keeps its place" budget.go $'\tif w.state == gHolding {\n\t\ts.freePlace(w, now)\n\t}\n\ts.move(w, gPacing)' $'\ts.move(w, gPacing)'
mutate "RunTimeout counts the time without a place" grant.go $'\tif w.runEnt != nil {\n\t\ts.delTimer(w.runEnt)' $'\tif false {\n\t\ts.delTimer(w.runEnt)'
mutate "the first 64 KiB of a transfer are paced" budget.go 'satAdd(w.chunked, n) <= unsentBytes' 'false' reallink
mutate "a crossing chunk is paced for all its bytes" budget.go 'n = min(n, satAdd(w.chunked, n)-unsentBytes)' 'n = n + 0' reallink
mutate "chunks do not follow the pace while unmeasured" grant.go $'\t\tw.chunked >= unsentBytes {' $'\t\tw.chunked < 0 {'

exit $survived
