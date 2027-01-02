package linksched

import (
	"time"
)

// view is one visible part of the interface.
type view struct {
	id      ViewID
	res     []Resource
	front   bool
	expires time.Time
	ent     *tentry
}

// resVis is what the views say about one resource.
type resVis struct {
	count    int // views that show it
	front    int // of them, views in front
	seen     bool
	hiddenAt time.Time // when the last view that showed it let it go
}

// hiddenItem is a resource whose lowering delay ends at until.
type hiddenItem struct {
	r     Resource
	until time.Time
}

// SetView adds or replaces a view. The view ends after ttl unless it is set again.
// It returns ErrLimit above the bounds of views, resources and key size.
func (s *Scheduler) SetView(id ViewID, v View, ttl time.Duration) error {
	s.mu.Lock()
	defer s.unlock()
	if s.closed {
		return ErrClosed
	}
	if id == "" || ttl <= 0 {
		return ErrInvalidRequest
	}
	old := s.views[id]
	if err := s.checkBounds(old, &v); err != nil {
		return err
	}
	now := s.clock.Now()
	nv := &view{id: id, res: append([]Resource(nil), v.Resources...), front: v.Front, expires: now.Add(ttl)}
	for _, r := range nv.res {
		s.show(r, nv.front)
	}
	if old != nil {
		for _, r := range old.res {
			s.hide(r, old.front, now)
		}
		nv.ent = old.ent
		s.setTimer(nv.ent, nv.expires)
		nv.ent.fire = func(time.Time) { s.expireView(nv, nv.expires) }
	} else {
		nv.ent = s.addTimer(nv.expires, func(time.Time) { s.expireView(nv, nv.expires) })
	}
	s.views[id] = nv
	s.viewsChanged(now)
	return nil
}

// checkBounds applies the bounds of views, resources and keys.
func (s *Scheduler) checkBounds(old *view, v *View) error {
	if old == nil && len(s.views) >= s.tun.MaxViews || len(v.Resources) > s.tun.MaxResources {
		return ErrLimit
	}
	for _, r := range v.Resources {
		if len(r) > s.tun.MaxKeyBytes {
			return ErrLimit
		}
	}
	return nil
}

// CloseView ends a view at once.
func (s *Scheduler) CloseView(id ViewID) {
	s.mu.Lock()
	defer s.unlock()
	v := s.views[id]
	if v == nil || s.closed {
		return
	}
	s.dropView(v, s.clock.Now())
}

// expireView ends a view whose time to live ran out. It runs under the lock.
func (s *Scheduler) expireView(v *view, at time.Time) {
	if s.views[v.id] != v {
		return
	}
	s.dropView(v, at)
}

func (s *Scheduler) dropView(v *view, at time.Time) {
	delete(s.views, v.id)
	s.delTimer(v.ent)
	for _, r := range v.res {
		s.hide(r, v.front, at)
	}
	s.viewsChanged(s.clock.Now())
}

func (s *Scheduler) show(r Resource, front bool) {
	rv := s.res[r]
	if rv == nil {
		rv = &resVis{}
		s.res[r] = rv
	}
	rv.count++
	rv.seen = true
	if front {
		rv.front++
	}
}

// hide takes a resource out of a view. When no view shows it any more, its
// work keeps its class for the lowering delay.
func (s *Scheduler) hide(r Resource, front bool, at time.Time) {
	rv := s.res[r]
	rv.count--
	if front {
		rv.front--
	}
	if rv.count > 0 {
		return
	}
	rv.hiddenAt = at
	s.hidden = append(s.hidden, hiddenItem{r: r, until: at.Add(s.tun.LowerDelay)})
	s.armHidden()
}

// armHidden sets the deadline of the oldest resource that waits to be lowered.
func (s *Scheduler) armHidden() {
	if len(s.hidden) == 0 {
		s.delTimer(s.hiddenEnt)
		return
	}
	at := s.hidden[0].until
	if s.hiddenEnt == nil {
		s.hiddenEnt = &tentry{idx: -1, fire: s.lowerDue}
	}
	s.setTimer(s.hiddenEnt, at)
}

// lowerDue forgets the resources whose lowering delay ended and judges the waiting work again.
func (s *Scheduler) lowerDue(now time.Time) {
	changed := false
	for len(s.hidden) > 0 && !s.hidden[0].until.After(now) {
		it := s.hidden[0]
		s.hidden = s.hidden[1:]
		if rv := s.res[it.r]; rv != nil && rv.count == 0 && rv.hiddenAt.Add(s.tun.LowerDelay).Equal(it.until) {
			delete(s.res, it.r)
			changed = true
		}
	}
	if len(s.hidden) == 0 {
		s.hidden = nil
	}
	s.armHidden()
	if changed {
		s.viewsChanged(now)
	}
}

// visibility says whether a resource of res is in a view, or left every view
// less than the lowering delay ago, and whether one of them is in the front view.
func (s *Scheduler) visibility(res []Resource, now time.Time) (bool, bool) {
	vis, front := false, false
	for _, r := range res {
		rv := s.res[r]
		switch {
		case rv == nil:
		case rv.count > 0:
			vis = true
			front = front || rv.front > 0
		case rv.seen && now.Sub(rv.hiddenAt) < s.tun.LowerDelay:
			vis = true
		}
	}
	return vis, front
}

// callerClass returns the class of a caller that waits, from its request and the views.
func (s *Scheduler) callerClass(c *caller, now time.Time) (Class, bool) {
	if (c.class == ClassView || c.class == ClassBackground) && len(c.res) > 0 {
		vis, front := s.visibility(c.res, now)
		if vis {
			return ClassView, front
		}
		return ClassBackground, false
	}
	return c.class, false
}

// workClass returns the class of waiting work: the highest class of the callers that still wait.
func (s *Scheduler) workClass(w *Grant, now time.Time) (Class, bool) {
	if w.members == nil {
		return s.callerClass(&w.c0, now)
	}
	best, front := ClassBulk, false
	for _, c := range w.members {
		cl, f := s.callerClass(c, now)
		if cl < best {
			best = cl
		}
		front = front || f && cl == ClassView
	}
	return best, front && best == ClassView
}

// refreshClass sets the class of work that is not queued yet.
func (w *Grant) refreshClass(now time.Time) {
	w.class, w.front = w.s.workClass(w, now)
}

// requeue judges queued work again and moves it when its class changed.
// The caller holds the lock.
func (s *Scheduler) requeue(w *Grant, now time.Time) {
	if w.state != gWaiting {
		return
	}
	cls, front := s.workClass(w, now)
	if cls == w.class && front == w.front {
		return
	}
	if cls == w.class { // only the front view changed: it has not stopped waiting, and keeps its age and its place in the key
		from, to := listOther, listFront
		if w.front {
			from, to = to, from
		}
		w.kq.lists[from].remove(w)
		w.front = front
		w.kq.lists[to].insert(w)
		return
	}
	w.g.dequeue(w)
	w.class, w.front = cls, front
	w.g.enqueue(w, now)
}

// viewsChanged judges all queued work with resources again, at once. The caller holds the lock.
func (s *Scheduler) viewsChanged(now time.Time) {
	for w := s.resHead; w != nil; {
		next := w.rnext
		s.requeue(w, now)
		w = next
	}
	for _, g := range s.glist {
		if !g.gone {
			s.dispatchAll(g)
		}
	}
}

// trackRes lists queued work that carries resources, so that a change of the views finds it.
func (s *Scheduler) trackRes(w *Grant) {
	if w.inRes || !w.hasResources() {
		return
	}
	w.inRes = true
	w.rprev, w.rnext = nil, s.resHead
	if s.resHead != nil {
		s.resHead.rprev = w
	}
	s.resHead = w
}

func (s *Scheduler) untrackRes(w *Grant) {
	if !w.inRes {
		return
	}
	w.inRes = false
	if w.rprev != nil {
		w.rprev.rnext = w.rnext
	} else {
		s.resHead = w.rnext
	}
	if w.rnext != nil {
		w.rnext.rprev = w.rprev
	}
	w.rprev, w.rnext = nil, nil
}

func (w *Grant) hasResources() bool {
	if w.members == nil {
		return len(w.c0.res) > 0
	}
	for _, c := range w.members {
		if len(c.res) > 0 {
			return true
		}
	}
	return false
}
