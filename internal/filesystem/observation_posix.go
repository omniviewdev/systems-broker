//go:build darwin || linux

package filesystem

import (
	"bytes"
	"context"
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
	directories     []*os.File
	components      [][]byte
	stats           []unix.Stat_t
	identity        []byte
	directoryReader func(*os.File) (posixDirectoryReader, error)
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
	chain.directoryReader = root.directoryReader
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
	return chain.revalidateBounded(context.Background(), nil)
}

func (chain *observationChain) revalidateBounded(ctx context.Context, work *observationWork) error {
	if err := work.check(ctx); err != nil {
		return err
	}
	if len(chain.directories) == 0 {
		return observationBindingLost()
	}
	if err := work.nativeCall(ctx); err != nil {
		return err
	}
	var rootStat unix.Stat_t
	statErr := unix.Fstat(int(chain.directories[0].Fd()), &rootStat)
	if err := work.check(ctx); err != nil {
		return err
	}
	if statErr != nil || rootStat.Mode&unix.S_IFMT != unix.S_IFDIR ||
		!observationIdentityMatches(&rootStat, &chain.stats[0]) || rootStat.Nlink == 0 {
		return observationBindingLost()
	}
	for index, component := range chain.components {
		if err := work.nativeCall(ctx); err != nil {
			return err
		}
		parentFD := int(chain.directories[index].Fd())
		fd, err := unix.Openat(parentFD, string(component), nativeObservationDirectoryFlags, 0)
		if err != nil {
			return observationBindingLost()
		}
		if budgetErr := work.nativeCall(ctx); budgetErr != nil {
			return errors.Join(budgetErr, unix.Close(fd))
		}
		var stat unix.Stat_t
		bindingStatErr := unix.Fstat(fd, &stat)
		closeErr := unix.Close(fd)
		if checkErr := work.check(ctx); checkErr != nil {
			return checkErr
		}
		if bindingStatErr != nil || closeErr != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR ||
			!observationIdentityMatches(&stat, &chain.stats[index+1]) {
			return observationBindingLost()
		}
	}
	return nil
}

// openReconciliationDirectory uses the held leaf, never the original path or a
// dup of an old cursor. Reader setup reserves its platform's fixed native cost
// before invoking the factory retained at attachment.
func (chain *observationChain) openReconciliationDirectory(
	ctx context.Context,
	work *observationWork,
	readerNativeCalls int,
) (nativeReconciliationDirectory, error) {
	if err := chain.revalidateBounded(ctx, work); err != nil {
		return nil, err
	}
	if chain.directoryReader == nil {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "filesystem observation has no directory reader")
	}
	if err := work.nativeCall(ctx); err != nil {
		return nil, err
	}
	leafIndex := len(chain.directories) - 1
	fd, err := unix.Openat(int(chain.directories[leafIndex].Fd()), ".", unixDirectoryFlags, 0)
	if err != nil {
		return nil, err
	}
	if budgetErr := work.nativeCall(ctx); budgetErr != nil {
		return nil, errors.Join(budgetErr, unix.Close(fd))
	}
	var stat unix.Stat_t
	if statErr := unix.Fstat(fd, &stat); statErr != nil {
		return nil, errors.Join(statErr, unix.Close(fd))
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || !observationIdentityMatches(&stat, &chain.stats[leafIndex]) {
		return nil, errors.Join(observationBindingLost(), unix.Close(fd))
	}
	file := os.NewFile(uintptr(fd), "filesystem-reconciliation-directory")
	for range readerNativeCalls {
		if setupErr := work.nativeCall(ctx); setupErr != nil {
			return nil, errors.Join(setupErr, file.Close())
		}
	}
	reader, err := chain.directoryReader(file)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if reader == nil {
		return nil, errors.Join(
			extension.Status(v1.Code_INTERNAL, "filesystem observation reader factory returned no reader"),
			file.Close(),
		)
	}
	directory := &posixDirectory{file: file, reader: reader}
	if _, ok := reader.(boundedPOSIXDirectoryReader); !ok {
		return nil, errors.Join(
			extension.Status(v1.Code_UNSUPPORTED, "filesystem directory reader cannot bound reconciliation work"),
			directory.Close(),
		)
	}
	if validationErr := chain.revalidateBounded(ctx, work); validationErr != nil {
		return nil, errors.Join(validationErr, directory.Close())
	}
	return directory, nil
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
	chain.directoryReader = nil
	return closeErr
}

func observationBindingLost() error {
	return extension.Status(
		v1.Code_RESYNC_REQUIRED,
		"filesystem observation directory binding is no longer established",
	)
}
