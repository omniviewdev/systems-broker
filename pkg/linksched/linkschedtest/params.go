package linkschedtest

import (
	"fmt"
	"time"
)

// Rule names one rule of the judge. Each rule checks one part of the contract.
type Rule string

// The rules of the judge. The package documentation maps each to the contract.
const (
	RuleTrace      Rule = "trace"              // the trace itself is consistent
	RuleOrder      Rule = "class-order"        // section 4; 5 Order and fairness
	RuleTurns      Rule = "interactive-health" // section 4
	RuleShare      Rule = "min-share"          // section 5 Order and fairness
	RuleConserving Rule = "work-conserving"    // section 5 Order and fairness
	RuleKeys       Rule = "key-fairness"       // section 5 Order and fairness
	RulePlaces     Rule = "places"             // section 5 Places
	RuleChunks     Rule = "chunks"             // section 5 chunks; 7 floor
	RuleNested     Rule = "nested"             // section 5 Nested work
	RuleJoin       Rule = "join"               // section 4 raise; 5 Joined work
	RuleDeadline   Rule = "deadline"           // section 5 Deadlines and errors
	RuleCancel     Rule = "cancel"             // section 5 Deadlines and errors
	RuleClose      Rule = "close"              // section 5 Deadlines and errors
	RuleHeldLong   Rule = "held-long"          // section 5 Deadlines and errors
	RuleFastLink   Rule = "fast-link"          // section 5 Fast links; 6 Normal
	RuleState      Rule = "link-state"         // section 6
	RuleClass      Rule = "class"              // section 4 raise and lowering; 7 Views
	RuleFlap       Rule = "view-flap"          // section 7 a view that flaps
	RuleFront      Rule = "front-view"         // section 7 front view
	RuleViews      Rule = "views"              // section 7 bounds and time to live
	RuleBudget     Rule = "budget"             // section 7 Budgets
	RuleInvalid    Rule = "invalid-request"    // section 8
	RuleSnapshot   Rule = "snapshot"           // section 8 Snapshot; 11 no lost place
)

// Sections of the contract that several rules check.
const (
	secOrder     = "5 Order and fairness"
	secDeadlines = "5 Deadlines and errors"
)

// Rules lists every rule of the judge.
func Rules() []Rule {
	return []Rule{
		RuleTrace,
		RuleOrder,
		RuleTurns,
		RuleShare,
		RuleConserving,
		RuleKeys,
		RulePlaces,
		RuleChunks,
		RuleNested,
		RuleJoin,
		RuleDeadline,
		RuleCancel,
		RuleClose,
		RuleHeldLong,
		RuleFastLink,
		RuleState,
		RuleClass,
		RuleFlap,
		RuleFront,
		RuleViews,
		RuleBudget,
		RuleInvalid,
		RuleSnapshot,
	}
}

// Section returns the section of the public contract that r checks, or "?" for a name that is no rule.
func (r Rule) Section() string {
	switch r {
	case RuleTrace:
		return "8 (trace format)"
	case RuleOrder:
		return "4 Classes; " + secOrder
	case RuleTurns:
		return "4 Classes"
	case RuleShare, RuleConserving, RuleKeys:
		return secOrder
	case RulePlaces:
		return "5 Places"
	case RuleChunks:
		return "5 Work that cannot be interrupted, and chunks; 7 Budgets (floor)"
	case RuleNested:
		return "5 Nested work"
	case RuleJoin:
		return "4 Classes (raise); 5 Joined work"
	case RuleDeadline, RuleCancel, RuleClose, RuleHeldLong:
		return secDeadlines
	case RuleFastLink:
		return "5 Fast links; 6 What each state does"
	case RuleState:
		return "6 Link state"
	case RuleClass:
		return "4 Classes; 7 Views"
	case RuleFlap:
		return "7 Views (a view that flaps)"
	case RuleFront:
		return "7 Views (front view)"
	case RuleViews:
		return "7 Views (bounds, time to live)"
	case RuleBudget:
		return "7 Budgets"
	case RuleInvalid:
		return "8 Interface"
	case RuleSnapshot:
		return "8 Interface (Snapshot); 11 no lost place"
	}
	return "?"
}

// Violation is one break of the contract found in a trace.
type Violation struct {
	Rule     Rule
	Severity Severity
	Section  string
	At       time.Duration
	ID       ID // the request concerned, or 0
	Group    string
	Msg      string
}

func (v Violation) String() string {
	return fmt.Sprintf(
		"%v %s [%s, section %s] group=%q id=%d: %s",
		v.At,
		v.Severity,
		v.Rule,
		v.Section,
		v.Group,
		v.ID,
		v.Msg,
	)
}

// Severity says how a finding is to be read. A hard finding is a break of a fact: places over the limit, higher
// work passed over without a share, wrong counts, a lost waiter, the state of the link, a chunk while paused, Close.
// A soft finding is a fairness that a person could notice only beyond a margin: the judge reports it only beyond
// the margin (one piece, one chunk, or a tenth of a share window).
type Severity string

const (
	Hard Severity = "HARD"
	Soft Severity = "SOFT"
)

// Severity is the severity of the findings of the rule, unless the finding says otherwise.
func (r Rule) Severity() Severity {
	if r == RuleShare || r == RuleKeys {
		return Soft
	}
	return Hard
}

// Params are the inputs of the judge. The numbers that wait for the baseline
// (section 9) and the choices marked Proposed in the contract are fields
// here, so that no number and no Proposed choice is fixed by the judge.
// A zero numeric field switches off the check that needs it, unless its
// comment says otherwise. [ProposedParams] returns the first proposals.
type Params struct {
	// Places is Config.Places: the places of a group in state Normal. Required.
	Places func(group string) int

	// Slack is how late "at once" may be. With the fake clock it is zero.
	Slack time.Duration

	// exact switches the margins of the soft findings off, for the tests of the mechanisms: the judge then finds
	// every difference. The margined judge is what the drivers use.
	exact bool
	// margined keeps the margins in the helpers of the tests, which judge exactly otherwise.
	margined bool

	// Off switches rules off, for example a Proposed rule that the review changed.
	Off map[Rule]bool

	// ShareWindow is the window of the minimum shares (Baseline).
	ShareWindow time.Duration
	// MinShare is the minimum share of cost of Background and Bulk (Baseline).
	MinShare map[Class]float64
	// CallCost is the fixed cost of one call, in bytes (Baseline; Proposed rule).
	CallCost int64
	// Cost, if not nil, replaces the Proposed cost rule: bytes sent plus received plus CallCost.
	Cost func(Usage) int64
	// IHMaxRun is how many grants in a row Interactive may get while Health
	// waits, and the other way round. 1 means in turn (Proposed).
	IHMaxRun int
	// Floor is the places kept for Interactive and Health together in state
	// Constrained and under a budget, when the group has two places or more (Proposed: 1).
	Floor int
	// UnknownAsNormal treats state Unknown as Normal for places and the fast
	// link (Proposed).
	UnknownAsNormal bool

	// FastLinkWait is the wait that admission may add on an uncontended link
	// (Baseline; target: no added round trip, so zero with the fake clock).
	FastLinkWait time.Duration

	// PaceWindow is the window over which a budget's bytes per second is checked.
	// One chunk may go above it. Zero switches the check off.
	PaceWindow time.Duration

	// HeldLimit is the time after which a held grant is reported (Baseline; Proposed rule).
	HeldLimit time.Duration

	// RTTIn and RTTOut are the round-trip times to go into and out of Constrained (Baseline).
	RTTIn, RTTOut time.Duration
	// ThroughputIn and ThroughputOut are in bits per second (Baseline).
	ThroughputIn, ThroughputOut int64
	// QueueFactor and QueueAbove define a standing queue: a round trip above
	// QueueFactor times its lowest value and QueueAbove above it (Baseline).
	QueueFactor float64
	QueueAbove  time.Duration
	// BadInRow is the number of bad samples in a row of one signal to go in (Baseline).
	BadInRow int
	// FirstBad is the number of bad samples in a row of one signal that make
	// Unknown Constrained (the state diagram of section 6: "a signal is bad").
	FirstBad int
	// GoodTime is the time every signal must be good to go out (Baseline).
	GoodTime time.Duration
	// FirstGood is the number of good samples that make Unknown Normal (judge's reading).
	FirstGood int
	// MaxStretch bounds the stretch factor (Baseline).
	MaxStretch float64
	// SampleMaxAge is the age at which samples expire (Baseline).
	SampleMaxAge time.Duration

	// LowerDelay is the time a resource must stay out of every view before
	// its work is lowered (Baseline; Proposed rule). Zero lowers at once.
	LowerDelay time.Duration
	// FrontMaxRun is how many View grants in a row may go to work outside
	// the front view while work of the front view waits (judge's reading of
	// "by weight"; the contract has no number). Zero switches the check off.
	FrontMaxRun int
	// MaxViews, MaxResources and MaxKeyBytes are the bounds of views (Baseline; Proposed ErrLimit).
	MaxViews, MaxResources, MaxKeyBytes int
}

// The first proposals of section 9 of the contract.
const (
	proposedShareWindow  = 10 * time.Second
	proposedShareBack    = 0.20
	proposedShareBulk    = 0.10
	proposedCallCost     = 4096
	proposedPaceWindow   = time.Second
	proposedHeldLimit    = 5 * time.Minute
	proposedRTTIn        = 250 * time.Millisecond
	proposedRTTOut       = 200 * time.Millisecond
	proposedThroughIn    = 2_000_000
	proposedThroughOut   = 3_000_000
	proposedQueueFactor  = 2
	proposedQueueAbove   = 100 * time.Millisecond
	proposedBadInRow     = 3
	proposedGoodTime     = 60 * time.Second
	proposedMaxStretch   = 4
	proposedSampleMaxAge = 2 * time.Minute
	proposedLowerDelay   = 2 * time.Second
	proposedMaxViews     = 64
	proposedMaxResources = 1024
	proposedMaxKeyBytes  = 256
)

// ProposedParams returns the first proposals of section 9 and the Proposed
// choices of the contract, with places places in every group.
func ProposedParams(places int) Params {
	shares := make(map[Class]float64)
	shares[Background], shares[Bulk] = proposedShareBack, proposedShareBulk
	return Params{
		Places:          func(string) int { return places },
		ShareWindow:     proposedShareWindow,
		MinShare:        shares,
		CallCost:        proposedCallCost,
		IHMaxRun:        1,
		Floor:           1,
		UnknownAsNormal: true,
		PaceWindow:      proposedPaceWindow,
		HeldLimit:       proposedHeldLimit,
		RTTIn:           proposedRTTIn,
		RTTOut:          proposedRTTOut,
		ThroughputIn:    proposedThroughIn,
		ThroughputOut:   proposedThroughOut,
		QueueFactor:     proposedQueueFactor,
		QueueAbove:      proposedQueueAbove,
		BadInRow:        proposedBadInRow,
		FirstBad:        1,
		GoodTime:        proposedGoodTime,
		FirstGood:       1,
		MaxStretch:      proposedMaxStretch,
		SampleMaxAge:    proposedSampleMaxAge,
		LowerDelay:      proposedLowerDelay,
		FrontMaxRun:     1,
		MaxViews:        proposedMaxViews,
		MaxResources:    proposedMaxResources,
		MaxKeyBytes:     proposedMaxKeyBytes,
	}
}

func (p *Params) cost(u Usage) int64 {
	if p.Cost != nil {
		return p.Cost(u)
	}
	return max(u.BytesSent, 0) + max(u.BytesReceived, 0) + p.CallCost // negative numbers count as zero
}

// HardOnly returns the hard findings of vs.
func HardOnly(vs []Violation) []Violation {
	var out []Violation
	for _, v := range vs {
		if v.Severity == Hard {
			out = append(out, v)
		}
	}
	return out
}
