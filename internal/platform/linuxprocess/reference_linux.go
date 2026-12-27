package linuxprocess

import (
	"context"
	"errors"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

var errReferenceChanged = errors.New("process changed while its identity was read")

// Reference returns the lifetime identity of a live process in the broker's
// PID namespace, in the same form the processes probe reports. Two stat reads
// around the identity facts prove the PID kept one lifetime.
func Reference(ctx context.Context, pid uint32) (*v1.ProcessRef, error) {
	p := &probe{root: "/", live: true, readFile: readNative}
	root, proc, err := p.openRoots()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	target, err := proc.OpenRoot(strconv.FormatUint(uint64(pid), 10))
	if err != nil {
		return nil, err
	}
	defer target.Close()
	first, err := s.stat(target)
	if err != nil {
		return nil, err
	}
	identity, err := s.facts(root, proc)
	if err != nil {
		return nil, err
	}
	last, err := s.stat(target)
	if err != nil {
		return nil, err
	}
	if first.pid != pid || last.pid != pid || first.start != last.start {
		return nil, errReferenceChanged
	}
	return &v1.ProcessRef{
		HostId: identity.host, BootId: identity.boot, Namespace: identity.namespace, Pid: pid, StartToken: last.start,
	}, nil
}
