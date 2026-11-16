// Package packagecatalog provides explicitly granted, bounded public Homebrew catalogues.
// Catalogue metadata never establishes host installation, update, or execution authority.
package packagecatalog

import (
	"errors"
	"time"
)

// Kind identifies one independently refreshed official aggregate.
type Kind string

const (
	KindFormula Kind = "formula"
	KindCask    Kind = "cask"
)

// Match selects literal canonical-name matching, never regular expressions.
type Match string

const (
	MatchExact     Match = "exact"
	MatchPrefix    Match = "prefix"
	MatchSubstring Match = "substring"
)

// Options is launch policy. Its zero value denies catalogue access.
type Options struct {
	Allowed bool
}

// Query carries facade-authenticated bindings and a post-envelope output budget.
// Authority and Session must not come from unauthenticated request assertions.
type Query struct {
	Kind         Kind
	Text         string
	Match        Match
	Limit        int
	Cursor       string
	Authority    string
	Session      string
	OutputBudget int
}

// Limits describes the hard source and page ceilings, not observed resource use.
type Limits struct {
	DecodedBytes  int64 `json:"decoded_bytes"`
	Records       int   `json:"records"`
	RetainedBytes int64 `json:"retained_bytes"`
	PageEntries   int   `json:"page_entries"`
	PageBytes     int   `json:"page_bytes"`
	QueryBytes    int   `json:"query_bytes"`
	QueryTerms    int   `json:"query_terms"`
}

// Snapshot describes a complete generation, or an incomplete unavailable source.
// TransportOriginVerified means TLS origin verification, never a content signature.
type Snapshot struct {
	Kind                    Kind      `json:"kind"`
	SourceURL               string    `json:"source_url"`
	Digest                  string    `json:"digest"`
	Generation              string    `json:"generation"`
	GenerationNumber        uint64    `json:"generation_number"`
	RetrievedAt             time.Time `json:"retrieved_at"`
	LastAttemptAt           time.Time `json:"last_attempt_at"`
	LastError               string    `json:"last_error"`
	Stale                   bool      `json:"stale"`
	TransportOriginVerified bool      `json:"transport_origin_verified"`
	Total                   int       `json:"total"`
	DecodedBytes            int64     `json:"decoded_bytes"`
	ProjectionBytes         int64     `json:"projection_bytes"`
	Complete                bool      `json:"complete"`
	Limits                  Limits    `json:"limits"`
}

// Lifecycle preserves optional declarations without treating absence as false.
type Lifecycle struct {
	Deprecated        *bool  `json:"deprecated"`
	Disabled          *bool  `json:"disabled"`
	DeprecationDate   string `json:"deprecation_date"`
	DisableDate       string `json:"disable_date"`
	DeprecationReason string `json:"deprecation_reason"`
	DisableReason     string `json:"disable_reason"`
}

// Entry is a bounded public definition projection, not a native candidate.
// License preserves a declared string or a compact native JSON license expression.
type Entry struct {
	Ref             string    `json:"ref"`
	Kind            Kind      `json:"kind"`
	Name            string    `json:"name"`
	FullName        string    `json:"full_name"`
	Version         string    `json:"version"`
	Revision        uint32    `json:"revision"`
	RevisionPresent bool      `json:"revision_present"`
	Description     string    `json:"description"`
	Homepage        string    `json:"homepage"`
	License         string    `json:"license"`
	Lifecycle       Lifecycle `json:"lifecycle"`
	AutoUpdates     *bool     `json:"auto_updates"`
	Aliases         []string  `json:"aliases"`
	OldNames        []string  `json:"old_names"`
	Tap             string    `json:"tap"`
	KegOnly         *bool     `json:"keg_only"`
	BottleAvailable *bool     `json:"bottle_available"`
	HasCaveats      *bool     `json:"has_caveats"`
}

// Page contains a cache-only result and an authenticated continuation, if any.
// OutputBytes conservatively bounds encoded output, including cursor metadata.
type Page struct {
	Snapshot    Snapshot `json:"snapshot"`
	Entries     []Entry  `json:"entries"`
	NextCursor  string   `json:"next_cursor"`
	Matched     int      `json:"matched"`
	OutputBytes int      `json:"output_bytes"`
}

var (
	ErrDenied       = errors.New("public package catalogue access denied")
	ErrClosed       = errors.New("public package catalogue service closed")
	ErrKind         = errors.New("invalid public package catalogue kind")
	ErrQuery        = errors.New("invalid public package catalogue query")
	ErrNoSnapshot   = errors.New("public package catalogue has no complete snapshot")
	ErrCursor       = errors.New("invalid or expired public package catalogue cursor")
	ErrStaleCursor  = errors.New("public package catalogue cursor generation replaced")
	ErrOutputBudget = errors.New("public package catalogue page exceeds output budget")
	ErrLimit        = errors.New("public package catalogue source exceeds limits")
	ErrSource       = errors.New("public package catalogue source rejected")
	ErrNotModified  = errors.New("public package catalogue 304 has no matching cache")
)

const (
	maxDecodedBytes    int64 = 96 << 20
	maxRetainedBytes   int64 = 16 << 20
	maxRecords               = 65536
	defaultPageEntries       = 50
	maxPageEntries           = 128
	maxPageBytes             = 512 << 10
	maxQueryBytes            = 256
	maxQueryTerms            = 8
	maxBindingBytes          = 1024
	maxCursorBytes           = 1024
	cursorLifetime           = 5 * time.Minute
	refreshTimeout           = 60 * time.Second
	formulaURL               = "https://formulae.brew.sh/api/formula.json"
	caskURL                  = "https://formulae.brew.sh/api/cask.json"
)

func sourceLimits() Limits {
	return Limits{
		DecodedBytes:  maxDecodedBytes,
		Records:       maxRecords,
		RetainedBytes: maxRetainedBytes,
		PageEntries:   maxPageEntries,
		PageBytes:     maxPageBytes,
		QueryBytes:    maxQueryBytes,
		QueryTerms:    maxQueryTerms,
	}
}

func sourceIndex(kind Kind) (int, error) {
	switch kind {
	case KindFormula:
		return 0, nil
	case KindCask:
		return 1, nil
	default:
		return 0, ErrKind
	}
}

func sourceURL(kind Kind) string {
	if kind == KindFormula {
		return formulaURL
	}
	return caskURL
}
