package nodebroker

import (
	"context"
	"errors"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
)

// ClassKept is a failure to check or remove the broker that stays on a node.
const ClassKept sshaccess.Class = "broker_kept"

// ClassKeptUnchecked is the failure of the check after a removal that went
// through: the removal is done (Kept.Removed is true), what the node holds now
// is not known.
const ClassKeptUnchecked sshaccess.Class = "broker_kept_unchecked"

// KeptState is what a node holds of the broker, from the node's own account.
type KeptState string

const (
	// KeptNone means nothing is kept there.
	KeptNone KeptState = "none"
	// KeptKept means a copy of this program's version is kept. The node named it and
	// gave its size; only a start that reuses it verifies it.
	KeptKept KeptState = "kept"
	// KeptForeignVersion means only copies of other versions are kept, for instance
	// by another program or an older build.
	KeptForeignVersion KeptState = "foreign_version"
	// KeptUnknown means not asked yet, or the node could not say (an unsafe
	// directory, no home, another system).
	KeptUnknown KeptState = "unknown"
)

// Kept is what a node holds of the broker, with when it last said so.
type Kept struct {
	State KeptState
	// Version and Size are of this program's copy when State is KeptKept.
	Version string
	Size    int64
	// SinceChecked is how long ago the node last said: at a start, at CheckKept
	// or at RemoveKept. It is zero when it never did. A removal checks again
	// itself, whatever this says.
	SinceChecked time.Duration
	// OwnReference says that this installation has a reference on the node, as
	// the node said at the last start, check or removal.
	OwnReference bool
	// Removed says that RemoveKept ran its removal, also when the check after it
	// failed (ClassKeptUnchecked). It is false for every other Kept.
	Removed bool
	// Start is what the last start of this run did about a kept copy: reused,
	// uploaded and kept, uploaded and not kept with the reason, or the option
	// off. It is zero before a start.
	Start bootstrap.KeptResult
}

type keptInfo struct {
	state   KeptState
	version string
	size    int64
	at      time.Time
	start   bootstrap.KeptResult
	// reference: this installation has a reference on the node.
	reference bool
}

// keptOf is n's kept state for Status. The caller holds b.mu.
func (b *Brokers) keptOf(n *node) Kept {
	k := Kept{State: KeptUnknown, Start: n.kept.start}
	if n.kept.at.IsZero() {
		return k
	}
	k.State, k.Version, k.Size = n.kept.state, n.kept.version, n.kept.size
	k.OwnReference = n.kept.reference
	k.SinceChecked = max(b.now().Sub(n.kept.at), 0)
	return k
}

// noteStart records what a start did about a kept copy.
func (b *Brokers) noteStart(node string, artifact *bootstrap.Artifact, result bootstrap.KeptResult) {
	state := KeptNone
	switch {
	case result.Outcome == bootstrap.KeptUnknown:
		return
	case result.ThisVersion || result.Outcome == bootstrap.KeptReused || result.Outcome == bootstrap.KeptStored:
		state = KeptKept
	case result.OtherVersions > 0:
		state = KeptForeignVersion
	case result.Outcome == bootstrap.KeptNotStored && result.Reason != bootstrap.KeptNoSpace &&
		result.Reason != bootstrap.KeptWrite:
		// The node could not say what it holds.
		state = KeptUnknown
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.node(node)
	n.kept = keptInfo{
		state: state, at: b.now(), start: result,
		reference: result.Outcome == bootstrap.KeptStored || result.Outcome == bootstrap.KeptReused,
	}
	if state == KeptKept {
		n.kept.version, n.kept.size = artifact.Version, artifact.Size
	}
}

// classify is a node's listing as a state, by the program's own manifest.
func classify(artifact *bootstrap.Artifact, listing *bootstrap.KeptListing) (KeptState, string, int64) {
	if listing.Dir != bootstrap.KeptDirOK {
		if listing.Dir == bootstrap.KeptDirAbsent {
			return KeptNone, "", 0
		}
		return KeptUnknown, "", 0
	}
	for _, held := range listing.Copies {
		if held.SHA256 == artifact.SHA256 && held.Size == artifact.Size {
			return KeptKept, artifact.Version, artifact.Size
		}
	}
	if len(listing.Copies) > 0 {
		return KeptForeignVersion, "", 0
	}
	return KeptNone, "", 0
}

// RemoveScope says how much RemoveKept removes.
type RemoveScope string

const (
	// RemoveOwn removes this installation's reference, and the copy when no
	// other reference names it.
	RemoveOwn RemoveScope = "own"
	// RemoveAll removes the whole directory, other programs' and computers'
	// references included; they upload again at their next start.
	RemoveAll RemoveScope = "all"
)

// CheckKept asks the node what it holds of the broker, over the node's shared
// SSH connection. It changes nothing on the node and works whether or not
// keep_broker is on: a copy that is still there is reported.
func (b *Brokers) CheckKept(ctx context.Context, node string) (Kept, error) {
	artifact, reference, err := b.keptTarget(node)
	if err != nil {
		return Kept{}, err
	}
	lease, err := b.ssh.Acquire(ctx, node)
	if err != nil {
		return Kept{}, err
	}
	defer lease.Release()
	transport := bootstrap.NewSSHTransport(lease.Client())
	defer func() { _ = transport.Close() }()
	listing, err := bootstrap.CheckKept(ctx, transport, bootstrap.KeptQuery{Reference: reference})
	if err != nil {
		return Kept{}, b.keptFailure(ctx, node, "checking the broker kept on", err)
	}
	return b.recordListing(node, &artifact, listing), nil
}

// RemoveKept removes what the node keeps of the broker. A broker of this
// program that runs or starts on the node is stopped first, and the removal
// checks the node's directory itself, whatever an earlier Status said. It
// returns what the node holds afterwards.
func (b *Brokers) RemoveKept(ctx context.Context, node string, scope RemoveScope) (Kept, error) {
	if scope != RemoveOwn && scope != RemoveAll {
		return Kept{}, errors.New("nodebroker: unknown removal scope")
	}
	artifact, reference, err := b.keptTarget(node)
	if err != nil {
		return Kept{}, err
	}
	if err = b.stopNode(ctx, node); err != nil {
		return Kept{}, err
	}
	lease, err := b.ssh.Acquire(ctx, node)
	if err != nil {
		return Kept{}, err
	}
	defer lease.Release()
	transport := bootstrap.NewSSHTransport(lease.Client())
	defer func() { _ = transport.Close() }()
	query := bootstrap.KeptQuery{Reference: reference}
	removal, err := bootstrap.RemoveKept(ctx, transport, bootstrap.KeptScope(scope), query)
	if err != nil {
		return Kept{}, b.keptFailure(ctx, node, "removing the broker kept on", err)
	}
	if reason := removalProblem(scope, removal); reason != "" {
		return Kept{}, brokerError(ClassKept, node, "Broker copy not removed", reason,
			"Nothing was changed that is not named here.", false, nil)
	}
	listing, err := bootstrap.CheckKept(ctx, transport, query)
	if err != nil {
		// The removal went through; what the node holds now is not known.
		b.mu.Lock()
		n := b.node(node)
		n.kept = keptInfo{state: KeptUnknown, at: b.now(), start: n.kept.start}
		b.mu.Unlock()
		return Kept{State: KeptUnknown, Removed: true}, brokerError(
			ClassKeptUnchecked,
			node,
			"Broker copy removed, not checked",
			"The broker kept on "+node+" was removed, but the check afterwards failed.",
			"Check the node again to see what it holds.",
			true,
			err,
		)
	}
	kept := b.recordListing(node, &artifact, listing)
	kept.Removed = true
	return kept, nil
}

// removalProblem words what a removal found, from the node's own account, or
// is empty when it did what was asked.
func removalProblem(scope RemoveScope, r *bootstrap.KeptRemoval) string {
	switch {
	case r.Dir == bootstrap.KeptDirUnsafe:
		return "The directory that the broker is kept in is not private to the SSH account, or is not the broker's own. Nothing was removed."
	case r.Dir == bootstrap.KeptDirNoSpace:
		return "The SSH account's home directory on the node has no space left to repair the directory that the broker is kept in. Nothing was removed."
	case r.Dir == bootstrap.KeptDirWrite:
		return "The SSH account cannot write to its home directory on the node. Nothing was removed."
	case r.Dir == bootstrap.KeptDirNoHome:
		return "The SSH account has no usable home directory on the node. Nothing was removed."
	case r.Dir == bootstrap.KeptDirPlatform:
		return "Only Linux nodes keep the broker."
	case r.Left > 0:
		return "Some of the kept files could not be removed: a directory, a mount point or a file that is in use is in the way, and it was left alone."
	case scope == RemoveOwn && !r.OwnReference && r.CopiesRemoved == 0 && r.Dir == bootstrap.KeptDirOK:
		return "This installation keeps nothing on the node: it has no reference there."
	}
	return ""
}

func (b *Brokers) recordListing(node string, artifact *bootstrap.Artifact, listing *bootstrap.KeptListing) Kept {
	state, version, size := classify(artifact, listing)
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.node(node)
	n.kept.state, n.kept.version, n.kept.size, n.kept.at = state, version, size, b.now()
	n.kept.reference = listing.Mine != ""
	return b.keptOf(n)
}

// keptTarget validates the call and returns the program's broker and this
// installation's reference ("" when none can be made: a check still works).
func (b *Brokers) keptTarget(node string) (bootstrap.Artifact, string, error) {
	if b.off {
		return bootstrap.Artifact{}, "", b.offError(node)
	}
	if b.source == nil {
		return bootstrap.Artifact{}, "", b.notBundled(node, ErrNotBundled)
	}
	artifact, err := b.source.Artifact()
	if err != nil {
		return bootstrap.Artifact{}, "", b.notBundled(node, err)
	}
	reference, _ := b.source.reference()
	return artifact, reference, nil
}

func (b *Brokers) keptFailure(ctx context.Context, node, doing string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return brokerError(ClassKept, node, "Broker copy not handled",
		"Failed while "+doing+" "+node+".", "Check that the node is reachable, then try again.", true, err)
}

// stopNode ends a broker of this program that runs or starts on node, and waits
// until it is gone.
func (b *Brokers) stopNode(ctx context.Context, node string) error {
	b.mu.Lock()
	n := b.node(node)
	var waits []<-chan struct{}
	if f := n.start; f != nil {
		f.cancel()
		f.canceled = true
		waits = append(waits, f.done)
	}
	if s := n.current; s != nil && !s.ended {
		b.end(n, s, Idle, nil)
		waits = append(waits, s.closed)
	}
	b.mu.Unlock()
	for _, done := range waits {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
