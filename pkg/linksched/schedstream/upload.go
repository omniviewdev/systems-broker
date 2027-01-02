package schedstream

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
)

// UploadWriter returns a hook of the form that pkg/nodebroker and pkg/bootstrap take as
// UploadWriter: each call wraps the writer of one upload in an [Upload]. The upload is Bulk. Its
// group, key and resources come from the request that ctx carries ([linksched.WithRequest]), else
// from def; EstimatedBytes, MaxWait and RunTimeout come from def.
func UploadWriter(
	s *linksched.Scheduler,
	def linksched.Request, //nolint:gocritic // the request is the core's value type, as in Acquire
) func(context.Context, io.Writer) io.Writer {
	return func(ctx context.Context, w io.Writer) io.Writer { return NewUpload(ctx, s, def, w) }
}

// Upload is a writer of one transfer that takes its place at its first Write, so that the wait for
// the place falls in the time that the caller holds for the writer, not before it. It ends its
// grant at Close, at the first failed Write, and when ctx ends. RunTimeout bounds it: a Write after
// the end of the time limit fails with [context.DeadlineExceeded]. A Write after Close fails with
// [io.ErrClosedPipe].
//
// A bare error of the scheduler from the first Write ([linksched.ErrLinkWait], ErrClosed) means
// that no byte of the upload went. The command on the node that takes the bytes may already run
// then: the caller runs the upload again only when that command is safe to run twice, as one that
// truncates its target is. After the first byte, the errors come as [ErrOutcomeUnknown].
type Upload struct {
	ctx context.Context
	s   *linksched.Scheduler
	r   linksched.Request
	w   io.Writer

	mu     sync.Mutex
	st     *Stream
	err    error
	stop   func() bool
	closed bool
	first  time.Duration // the wait for the first place

	amu   sync.Mutex    // the counts of the node
	arrAt time.Time     // when the last count came
	arrN  int64         // that count
	arrH  time.Duration // Held then
	arrB  bool          // bytes were under way then
	winN  int64         // bytes of the intervals added up since the last sample
	winD  time.Duration // their time
	// observe takes the samples of Arrived; nil is the scheduler's Observe. Tests set it.
	observe func(linksched.Sample)
}

// NewUpload returns the upload of w; see [UploadWriter] for the request.
func NewUpload(
	ctx context.Context,
	s *linksched.Scheduler,
	def linksched.Request, //nolint:gocritic // the request is the core's value type, as in Acquire
	w io.Writer,
) *Upload {
	r := def
	if q, ok := linksched.RequestFrom(ctx); ok && q.Group != "" {
		r.Group, r.Key, r.Resources = q.Group, q.Key, q.Resources
	}
	r.Class = linksched.ClassBulk
	return &Upload{ctx: ctx, s: s, r: r, w: w}
}

// arrivedStart is the count from which the counts of the node give samples. The counts are real
// arrivals, so only the first window of a new connection is in the slow start; a sample too low
// then is corrected by the probe of the core, which tries a higher pace while the samples follow.
// A later first sample would let the upload run unmeasured: at 256 KB/s of pace on a link of
// 112 KB/s, a MiB waits in front of every other command of the same connection.
const arrivedStart = 256 << 10

// Arrived takes a count of the bytes that arrived at the target, as pkg/bootstrap reports the size
// of the file on the node: what the link delivered. It adds up the intervals between two counts,
// each one the bytes that arrived in it over its time, and reports the sum as the throughput of
// the link once it holds 64 KiB. Every sample is bytes that went through over the time in which
// they did, so none reads the link faster than it is:
//
//   - An interval whose two counts both found bytes under way (written but not arrived) is the
//     link at work: its rate is the link's. The time that the pace held the upload back is not
//     taken out, because the link goes on delivering what lies in its buffers meanwhile.
//   - An interval with a count that found everything arrived, in which the pace held the upload
//     back (for a tenth of it or more), is the link carrying all that was offered: its rate is what
//     was offered, less than
//     the link may carry. That is the sample of a paced transfer that the core's probe reads to
//     find a faster link: it follows the offer, so the probe raises the pace.
//   - An interval with a count that found everything arrived, in which the pace held nothing
//     back, is a source slower than the link: the sum gathered so far is dropped, so a slow disk
//     or pipe never reads as a slow link.
//
// No sample is reported while the upload is in its first 256 KiB (see arrivedStart). bootstrap
// calls it for a writer of UploadWriter.
func (u *Upload) Arrived(sent int64) {
	u.mu.Lock()
	st, first := u.st, u.first
	u.mu.Unlock()
	if st == nil {
		return
	}
	now, busy, held := time.Now(), st.sent.Load() > sent, first+st.Held()
	u.amu.Lock()
	defer u.amu.Unlock()
	if u.arrAt.IsZero() || sent < u.arrN {
		u.arrAt, u.arrN, u.arrH, u.arrB, u.winN, u.winD = now, sent, held, busy, 0, 0
		return
	}
	// Each Wait adds its few microseconds also when it holds nothing: held counts as pace only
	// when it is a tenth of the interval or more.
	n, d := sent-u.arrN, now.Sub(u.arrAt)
	paced := (held-u.arrH)*10 >= d && d > 0
	starved := (!busy || !u.arrB) && !paced
	u.arrAt, u.arrN, u.arrH, u.arrB = now, sent, held, busy
	switch {
	case starved:
		u.winN, u.winD = 0, 0
		return
	case d <= 0:
		return
	}
	u.winN, u.winD = u.winN+n, u.winD+d
	if u.winN < lookEvery || sent < arrivedStart {
		if sent < arrivedStart {
			u.winN, u.winD = 0, 0
		}
		return
	}
	smp := linksched.Sample{Kind: linksched.SampleTransfer, Bytes: u.winN, Time: u.winD}
	u.winN, u.winD = 0, 0
	if u.observe != nil {
		u.observe(smp)
		return
	}
	linkgate.Observe(u.s, u.r.Group, smp)
}

// Write waits for the place at the first call, then writes p in chunks at the pace of the link.
func (u *Upload) Write(p []byte) (int, error) {
	st, err := u.stream()
	if err != nil {
		return 0, err
	}
	if err = st.Context().Err(); err != nil { // RunTimeout ended the work: a write that holds its place ran past it
		u.end()
		return 0, err
	}
	n, err := st.do(st.ctx, p, u.w.Write, false, true)
	if err != nil {
		u.end()
	}
	return n, err
}

// Close ends the grant of the upload. It does not close the wrapped writer.
func (u *Upload) Close() error {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.end()
	return nil
}

// Held returns the time that the upload was held back by the scheduler: the wait for its first
// place and the waits for its pace. A limit of the caller that tells a stalled link from a held
// upload leaves it out.
func (u *Upload) Held() time.Duration {
	u.mu.Lock()
	st, first := u.st, u.first
	u.mu.Unlock()
	if st == nil {
		return first
	}
	return first + st.Held()
}

// stream returns the stream of the upload and starts it at the first call. The writes of one
// upload come one after the other, so only Close and Held run beside the wait for the place; they
// do not wait for it.
func (u *Upload) stream() (*Stream, error) {
	u.mu.Lock()
	switch {
	case u.closed:
		u.mu.Unlock()
		return nil, io.ErrClosedPipe
	case u.st != nil || u.err != nil:
		defer u.mu.Unlock()
		return u.st, u.err
	}
	u.mu.Unlock()
	began := time.Now()
	st, err := Start(u.ctx, u.s, u.r)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.first = time.Since(began)
	switch {
	case err != nil:
		u.err = err
		return nil, err
	case u.closed:
		st.Done()
		return nil, io.ErrClosedPipe
	}
	u.st = st
	u.stop = context.AfterFunc(u.ctx, func() { st.Done() })
	return st, nil
}

func (u *Upload) end() {
	u.mu.Lock()
	st, stop := u.st, u.stop
	u.mu.Unlock()
	if st == nil {
		return
	}
	stop()
	st.Done()
}
