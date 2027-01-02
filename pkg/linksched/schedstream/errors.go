package schedstream

import (
	"errors"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// ErrOutcomeUnknown marks an error of the scheduler that ended work after its first byte: a
// Close of the scheduler ([linksched.ErrClosed]), the end of the grant ([linksched.ErrDone]), or
// another refusal. The bytes that went may have reached the target, so the caller must not treat
// the work as not sent, as it does the bare errors of the scheduler. An error that matches it does
// not match those errors under [errors.Is]; its text names the cause. The caller's own cancel and
// deadline stay as they are: they say nothing of what was sent, as in net/http.
var ErrOutcomeUnknown = errors.New("linksched: the work stopped after its first byte; its outcome is not known")

type outcomeUnknownError struct{ cause error }

func (e *outcomeUnknownError) Error() string {
	return ErrOutcomeUnknown.Error() + ": " + e.cause.Error()
}

// Is matches ErrOutcomeUnknown only; it has no Unwrap, so the scheduler's errors do not match.
func (e *outcomeUnknownError) Is(target error) bool { return target == ErrOutcomeUnknown }

// Started returns err as an error of work whose first byte went: an error of the scheduler
// (ErrClosed, ErrDone, ErrLinkWait, ErrInvalidRequest) becomes one that matches
// [ErrOutcomeUnknown] and none of them; any other error is returned as it is.
func Started(err error) error {
	for _, e := range []error{linksched.ErrClosed, linksched.ErrDone, linksched.ErrLinkWait, linksched.ErrInvalidRequest} {
		if errors.Is(err, e) {
			return &outcomeUnknownError{cause: err}
		}
	}
	return err
}
