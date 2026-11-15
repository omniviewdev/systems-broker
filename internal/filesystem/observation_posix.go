//go:build darwin || linux

package filesystem

import (
	"bytes"
	"errors"
	"os"
	"slices"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// observationChain retains every rooted directory binding. Unlike a read cursor,
// a named observation cannot keep following a subtree after an ancestor moves out.
// Only one controller revalidates the chain; close follows all native completion.
type observationChain struct {
	directories []*os.File
	components  [][]byte
	stats       []unix.Stat_t
	identity    []byte
}

func (root *posixRoot) openObservationChain(components [][]byte) (*observationChain, error) {
	if err := validateNativePath(nativePOSIXEncoding, components); err != nil {
		return nil, err
	}
	if len(components) > observationPathLimit {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem observation depth limit exceeded")
	}
	chain := &observationChain{
		directories: make([]*os.File, 0, len(components)+1),
		components:  make([][]byte, len(components)),
		stats:       make([]unix.Stat_t, 0, len(components)+1),
	}
	for index, component := range components {
		chain.components[index] = bytes.Clone(component)
	}

	root.mu.RLock()
	defer root.mu.RUnlock()
	if root.file == nil {
		return nil, os.ErrClosed
	}
	if err := chain.openDirectory(int(root.file.Fd()), "."); err != nil {
		return nil, errors.Join(err, chain.close())
	}
	for _, component := range chain.components {
		parent := chain.directories[len(chain.directories)-1]
		if err := chain.openDirectory(int(parent.Fd()), string(component)); err != nil {
			return nil, errors.Join(err, chain.close())
		}
	}
	metadata := nativeMetadataFromStat(&chain.stats[len(chain.stats)-1])
	chain.identity = metadata.GetIdentity()
	return chain, nil
}

func (chain *observationChain) openDirectory(parentFD int, name string) error {
	fd, err := unix.Openat(parentFD, name, nativeObservationDirectoryFlags, 0)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.Join(os.ErrInvalid, unix.Close(fd))
	}
	chain.directories = append(chain.directories, os.NewFile(uintptr(fd), "filesystem-observation-directory"))
	chain.stats = append(chain.stats, stat)
	return nil
}

func (chain *observationChain) revalidate() error {
	if len(chain.directories) == 0 {
		return observationBindingLost()
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(int(chain.directories[0].Fd()), &rootStat); err != nil ||
		!observationIdentityMatches(&rootStat, &chain.stats[0]) || rootStat.Nlink == 0 {
		return observationBindingLost()
	}
	for index, component := range chain.components {
		parentFD := int(chain.directories[index].Fd())
		fd, err := unix.Openat(parentFD, string(component), nativeObservationDirectoryFlags, 0)
		if err != nil {
			return observationBindingLost()
		}
		var stat unix.Stat_t
		statErr := unix.Fstat(fd, &stat)
		closeErr := unix.Close(fd)
		if statErr != nil || closeErr != nil || !observationIdentityMatches(&stat, &chain.stats[index+1]) {
			return observationBindingLost()
		}
	}
	return nil
}

func (chain *observationChain) close() error {
	var closeErr error
	for _, directory := range slices.Backward(chain.directories) {
		closeErr = errors.Join(closeErr, directory.Close())
	}
	chain.directories = nil
	chain.components = nil
	chain.stats = nil
	chain.identity = nil
	return closeErr
}

func observationBindingLost() error {
	return extension.Status(
		v1.Code_RESYNC_REQUIRED,
		"filesystem observation directory binding is no longer established",
	)
}
