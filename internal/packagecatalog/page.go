package packagecatalog

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	pageBaseCharge   = 2048
	escapedExpansion = 6
)

type normalizedQuery struct {
	kind      Kind
	text      string
	terms     []string
	match     Match
	limit     int
	budget    int
	authority string
	session   string
}

// Page searches only the current complete cache, including a retained stale cache.
// It never schedules a refresh or sends query text or host inventory to a source.
// The query is borrowed for this call; it is neither mutated nor retained.
func (s *Service) Page(ctx context.Context, query *Query) (Page, error) {
	if query == nil {
		return Page{}, ErrQuery
	}
	index, err := sourceIndex(query.Kind)
	if err != nil {
		return Page{}, err
	}
	normalized, err := normalizeQuery(query)
	if err != nil {
		return Page{}, err
	}
	if err = ctx.Err(); err != nil {
		return Page{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = s.accessError(); err != nil {
		return Page{}, err
	}
	snapshot := s.snapshotLocked(index, query.Kind)
	if !snapshot.Complete {
		return Page{Snapshot: snapshot}, ErrNoSnapshot
	}
	current := s.slots[index].current
	claims := cursorClaims{ExpiresAt: time.Now().Add(cursorLifetime).Unix()}
	if query.Cursor != "" {
		claims, err = s.readCursor(query.Cursor, normalized, current)
		if err != nil {
			return Page{Snapshot: snapshot}, err
		}
	}
	return s.collectPage(ctx, normalized, &snapshot, current.entries, claims)
}

func (s *Service) collectPage(
	ctx context.Context,
	query *normalizedQuery,
	snapshot *Snapshot,
	entries []*Entry,
	claims cursorClaims,
) (Page, error) {
	page := Page{
		Snapshot: *snapshot,
		Entries:  make([]Entry, 0, min(query.limit, len(entries))),
		OutputBytes: pageBaseCharge + maxCursorBytes + escapedExpansion*(len(snapshot.SourceURL)+
			len(snapshot.Digest)+len(snapshot.Generation)+len(snapshot.LastError)),
	}
	if page.OutputBytes > query.budget {
		return Page{Snapshot: *snapshot}, ErrOutputBudget
	}
	nextOffset := claims.Offset
	more := false
	for index, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Page{Snapshot: *snapshot}, err
		}
		if !query.matches(entry) {
			continue
		}
		page.Matched++
		if index < claims.Offset || more {
			continue
		}
		charge := entryBaseCharge + entryArrayCharge(entry) + escapedExpansion*entryTextBytes(entry)
		if len(page.Entries) == query.limit || charge > query.budget-page.OutputBytes {
			if len(page.Entries) == 0 {
				return Page{Snapshot: *snapshot}, ErrOutputBudget
			}
			more = true
			continue
		}
		page.Entries = append(page.Entries, cloneEntry(entry))
		page.OutputBytes += charge
		nextOffset = index + 1
	}
	if err := ctx.Err(); err != nil {
		return Page{Snapshot: *snapshot}, err
	}
	if more {
		cursor, err := s.makeCursor(query, snapshot.Generation, nextOffset, claims.ExpiresAt)
		if err != nil {
			return Page{Snapshot: *snapshot}, err
		}
		page.NextCursor = cursor
	}
	return page, nil
}

func normalizeQuery(query *Query) (*normalizedQuery, error) {
	if query == nil || !utf8.ValidString(query.Text) || len(query.Text) > maxQueryBytes ||
		!validBinding(query.Authority) || !validBinding(query.Session) {
		return nil, ErrQuery
	}
	if len(query.Cursor) > maxCursorBytes {
		return nil, ErrCursor
	}
	match := query.Match
	if match == "" {
		match = MatchSubstring
	}
	switch match {
	case MatchExact, MatchPrefix, MatchSubstring:
	default:
		return nil, ErrQuery
	}
	limit := query.Limit
	if limit == 0 {
		limit = defaultPageEntries
	}
	budget := query.OutputBudget
	if limit < 0 || limit > maxPageEntries || budget < 0 {
		return nil, ErrQuery
	}
	if budget == 0 || budget > maxPageBytes {
		budget = maxPageBytes
	}
	terms := strings.Fields(strings.ToLower(query.Text))
	if len(terms) > maxQueryTerms {
		return nil, ErrQuery
	}
	return &normalizedQuery{
		kind:      query.Kind,
		text:      strings.Join(terms, " "),
		terms:     terms,
		match:     match,
		limit:     limit,
		budget:    budget,
		authority: query.Authority,
		session:   query.Session,
	}, nil
}

func (q *normalizedQuery) matches(entry *Entry) bool {
	for _, term := range q.terms {
		matched := false
		switch q.match {
		case MatchExact:
			matched = entry.Name == term || entry.FullName == term
		case MatchPrefix:
			matched = strings.HasPrefix(entry.Name, term) || strings.HasPrefix(entry.FullName, term)
		case MatchSubstring:
			matched = strings.Contains(entry.Name, term) || strings.Contains(entry.FullName, term)
		}
		if !matched {
			return false
		}
	}
	return true
}

func validBinding(value string) bool {
	return value != "" && len(value) <= maxBindingBytes && utf8.ValidString(value)
}

func cloneEntry(source *Entry) Entry {
	entry := *source
	entry.Lifecycle.Deprecated = cloneBool(entry.Lifecycle.Deprecated)
	entry.Lifecycle.Disabled = cloneBool(entry.Lifecycle.Disabled)
	entry.AutoUpdates = cloneBool(entry.AutoUpdates)
	entry.Aliases = slices.Clone(entry.Aliases)
	entry.OldNames = slices.Clone(entry.OldNames)
	entry.KegOnly = cloneBool(entry.KegOnly)
	entry.BottleAvailable = cloneBool(entry.BottleAvailable)
	entry.HasCaveats = cloneBool(entry.HasCaveats)
	return entry
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
