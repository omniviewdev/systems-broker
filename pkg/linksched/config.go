package linksched

import (
	"errors"
	"time"
)

// Config configures a Scheduler.
type Config struct {
	// Places returns the places of a group in StateNormal: the parallelism the plugin allows today.
	// A result below one counts as one. It is called when a group is first used, and again when a
	// group that was dropped (see Memory in the package doc) comes back; it may be called for two
	// groups at once and may call the scheduler.
	Places func(Group) int
	// Clock is the time source; nil means the system clock. Its times must carry monotonic readings.
	Clock Clock
	// Observer receives events; nil means no events.
	Observer Observer
	// Tuning holds the numbers of section 9 of the contract. A zero field takes its first value.
	Tuning Tuning
}

// Tuning holds the numbers that the baseline sets (section 9 of the contract)
// and the parameters of the readings. A zero field takes the value of
// [DefaultTuning]. The bound of each value is its meaning: a share above zero,
// a time to go out that is longer than the time to go in, and thresholds to go
// out that are better than those to go in.
type Tuning struct {
	// ShareWindow is the window of the minimum shares.
	ShareWindow time.Duration
	// MinShareBackground and MinShareBulk are the minimum shares of cost of the two classes.
	MinShareBackground float64
	MinShareBulk       float64
	// CallCost is the fixed cost of one call in bytes. Zero derives it: the bytes
	// of one round trip at the measured throughput, 4 KiB until both are known.
	CallCost int64
	// ChunkTime is the time of link that one chunk of a paced transfer covers;
	// ChunkMin and ChunkMax bound its size in bytes.
	ChunkTime time.Duration
	ChunkMin  int64
	ChunkMax  int64
	// HeldLimit is the time after which a held grant is reported to the observer.
	HeldLimit time.Duration
	// RTTIn and RTTOut are the round-trip times to go into and out of Constrained.
	RTTIn  time.Duration
	RTTOut time.Duration
	// ThroughputIn and ThroughputOut are the throughputs in bit/s to go into and out of Constrained.
	ThroughputIn  int64
	ThroughputOut int64
	// QueueFactor and QueueAbove define a standing queue: a round trip above
	// QueueFactor times its lowest value and QueueAbove above it.
	QueueFactor float64
	QueueAbove  time.Duration
	// BadInRow is the number of bad samples in a row of one signal to go into Constrained from Normal.
	BadInRow int
	// GoodTime is the time without a sample that was not good, to go out of Constrained.
	GoodTime time.Duration
	// MaxStretch bounds the stretch factor of background intervals.
	MaxStretch float64
	// SampleMaxAge is the age at which samples expire.
	SampleMaxAge time.Duration
	// LowerDelay is the time that a resource must stay out of every view before its work is lowered.
	LowerDelay time.Duration
	// FrontWeight is the weight of the front view inside ClassView: with work of
	// the front view and other visible work waiting, FrontWeight grants go to the
	// front view for one grant to the other (reading 2 of the contract).
	FrontWeight int
	// MaxViews, MaxResources and MaxKeyBytes are the bounds of views.
	MaxViews     int
	MaxResources int
	MaxKeyBytes  int
}

// Defaults of the numbers of section 9.
const (
	defShareWindow   = 10 * time.Second
	defShareBackgr   = 0.20
	defShareBulk     = 0.10
	defChunkTime     = 250 * time.Millisecond
	defChunkMin      = 4 << 10
	defChunkMax      = 256 << 10
	defHeldLimit     = 5 * time.Minute
	defRTTIn         = 250 * time.Millisecond
	defRTTOut        = 200 * time.Millisecond
	defThroughputIn  = 2_000_000
	defThroughputOut = 3_000_000
	defQueueFactor   = 2
	defQueueAbove    = 100 * time.Millisecond
	defBadInRow      = 3
	defGoodTime      = 60 * time.Second
	defMaxStretch    = 4
	defSampleMaxAge  = 2 * time.Minute
	defLowerDelay    = 2 * time.Second
	defFrontWeight   = 2
	defMaxViews      = 64
	defMaxResources  = 1024
	defMaxKeyBytes   = 256
	// maxNameBytes bounds a group or key name; a longer one is an invalid request.
	maxNameBytes = 1024
	// defCallCost is the cost of a call until the round trip and the throughput are known.
	defCallCost = 4 << 10
)

// DefaultTuning returns the first proposals of section 9 of the contract.
func DefaultTuning() Tuning {
	return Tuning{
		ShareWindow:        defShareWindow,
		MinShareBackground: defShareBackgr,
		MinShareBulk:       defShareBulk,
		ChunkTime:          defChunkTime,
		ChunkMin:           defChunkMin,
		ChunkMax:           defChunkMax,
		HeldLimit:          defHeldLimit,
		RTTIn:              defRTTIn,
		RTTOut:             defRTTOut,
		ThroughputIn:       defThroughputIn,
		ThroughputOut:      defThroughputOut,
		QueueFactor:        defQueueFactor,
		QueueAbove:         defQueueAbove,
		BadInRow:           defBadInRow,
		GoodTime:           defGoodTime,
		MaxStretch:         defMaxStretch,
		SampleMaxAge:       defSampleMaxAge,
		LowerDelay:         defLowerDelay,
		FrontWeight:        defFrontWeight,
		MaxViews:           defMaxViews,
		MaxResources:       defMaxResources,
		MaxKeyBytes:        defMaxKeyBytes,
	}
}

// withDefaults fills the zero fields of t.
func (t *Tuning) withDefaults() {
	d := DefaultTuning()
	fill(&t.ShareWindow, d.ShareWindow)
	fill(&t.MinShareBackground, d.MinShareBackground)
	fill(&t.MinShareBulk, d.MinShareBulk)
	fill(&t.ChunkTime, d.ChunkTime)
	fill(&t.ChunkMin, d.ChunkMin)
	fill(&t.ChunkMax, d.ChunkMax)
	fill(&t.HeldLimit, d.HeldLimit)
	fill(&t.RTTIn, d.RTTIn)
	fill(&t.RTTOut, d.RTTOut)
	fill(&t.ThroughputIn, d.ThroughputIn)
	fill(&t.ThroughputOut, d.ThroughputOut)
	fill(&t.QueueFactor, d.QueueFactor)
	fill(&t.QueueAbove, d.QueueAbove)
	fill(&t.BadInRow, d.BadInRow)
	fill(&t.GoodTime, d.GoodTime)
	fill(&t.MaxStretch, d.MaxStretch)
	fill(&t.SampleMaxAge, d.SampleMaxAge)
	fill(&t.LowerDelay, d.LowerDelay)
	fill(&t.FrontWeight, d.FrontWeight)
	fill(&t.MaxViews, d.MaxViews)
	fill(&t.MaxResources, d.MaxResources)
	fill(&t.MaxKeyBytes, d.MaxKeyBytes)
}

// fill sets a field that is not above zero to its default.
func fill[T int | int64 | float64 | time.Duration](p *T, d T) {
	if *p <= 0 {
		*p = d
	}
}

// validate checks the bounds that keep every promise of the contract.
func (t *Tuning) validate() error {
	switch {
	case t.MinShareBackground >= 1 || t.MinShareBulk >= 1 || t.MinShareBackground+t.MinShareBulk >= 1:
		return errors.New("linksched: minimum shares must be below 1 together")
	case t.RTTOut > t.RTTIn:
		return errors.New("linksched: the round trip to go out must not exceed the one to go in")
	case t.ThroughputOut < t.ThroughputIn:
		return errors.New("linksched: the throughput to go out must not be below the one to go in")
	case t.ChunkMin > t.ChunkMax:
		return errors.New("linksched: ChunkMin above ChunkMax")
	case t.MaxStretch < 1:
		return errors.New("linksched: MaxStretch below 1")
	}
	return nil
}

// sysClock is the system clock.
type sysClock struct{}

func (sysClock) Now() time.Time { return time.Now() }

func (sysClock) NewTimer(d time.Duration) Timer { return &sysTimer{t: time.NewTimer(d)} }

type sysTimer struct{ t *time.Timer }

func (s *sysTimer) C() <-chan time.Time { return s.t.C }

func (s *sysTimer) Stop() bool { return s.t.Stop() }
