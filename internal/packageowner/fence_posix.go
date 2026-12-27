//go:build darwin || linux

package packageowner

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func openPrefixAnchor(s *store, identity *homebrewexec.Identity, create bool) (*prefixAnchor, error) {
	uid, err := storeNativeUID()
	if err != nil {
		return nil, err
	}

	if !identity.PrefixObject.Known || identity.ProviderID == "" || len(identity.ProviderID) > 256 ||
		identity.UID != uid {
		return nil, errors.New("native prefix enrollment lacks supported same-UID identity evidence")
	}

	prefix, stamp, _, err := storeOpenDirectory(identity.Prefix, false, false)
	if err != nil {
		return nil, err
	}

	if !storeNativeIdentityMatches(&stamp, identity.PrefixObject) {
		return nil, errors.Join(errors.New("native prefix kernel identity changed"), prefix.Close())
	}

	root, created, err := storeOpenAnchorAt(prefix, create)
	if err != nil {
		return nil, errors.Join(err, prefix.Close())
	}

	anchor := &prefixAnchor{prefix: prefix, root: root, path: identity.Prefix}
	if created {
		err = s.initializePrefixAnchor(anchor, identity)
	} else {
		err = s.validatePrefixAnchor(anchor, identity)
	}

	if err != nil {
		return nil, errors.Join(err, anchor.Close())
	}

	return anchor, nil
}

func storeOpenAnchorAt(prefix *os.File, create bool) (*os.File, bool, error) {
	fd, err := unix.Openat(int(prefix.Fd()), prefixAnchorName,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	created := false
	if errors.Is(err, unix.ENOENT) && create {
		created, err = storeMkdirAt(prefix, prefixAnchorName)
		if err == nil {
			fd, err = unix.Openat(int(prefix.Fd()), prefixAnchorName,
				unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		}
	}

	if err != nil {
		return nil, false, fmt.Errorf("open enrolled native prefix coordination anchor: %w", err)
	}

	file := os.NewFile(uintptr(fd), prefixAnchorName)
	var stamp unix.Stat_t
	if err = unix.Fstat(fd, &stamp); err == nil {
		err = storeValidateDirectory(&stamp, true)
	}

	if err != nil {
		return nil, false, errors.Join(err, file.Close())
	}

	return file, created, nil
}

func (s *store) initializePrefixAnchor(anchor *prefixAnchor, identity *homebrewexec.Identity) error {
	if err := storeCreateAt(anchor.root, prefixPermanentLock, nil, false); err != nil {
		return err
	}

	fence, err := storeFileObjectAt(anchor.root, prefixPermanentLock)
	if err != nil {
		return err
	}

	object, err := storeDirectoryObject(anchor.root)
	if err != nil {
		return err
	}

	binding := prefixBinding{
		Version: storeFormatVersion, OwnerID: s.metadata.OwnerID, Epoch: s.metadata.Epoch,
		StorePath: s.directory, Prefix: identity.Prefix, Provider: identity.ProviderID,
		Native: identity.PrefixObject, Fence: fence, Anchor: object,
	}
	content, err := s.seal("prefix/"+anchor.path+"/binding", &binding)
	if err != nil {
		return err
	}

	if err = storeCreateAt(anchor.root, prefixBindingName, content, true); err != nil {
		return err
	}

	barrier, err := s.seal("prefix/"+anchor.path+"/barrier", &prefixBarrier{})
	if err != nil {
		return err
	}

	if err = storeCreateAt(anchor.root, prefixBarrierName, barrier, true); err != nil {
		return err
	}

	if err = storeCreateAt(anchor.root, prefixBarrierSpare, nil, true); err != nil {
		return err
	}

	return errors.Join(storeSyncDirectory(anchor.root), storeSyncDirectory(anchor.prefix))
}

func (s *store) validatePrefixAnchor(anchor *prefixAnchor, identity *homebrewexec.Identity) error {
	if err := storeRequireAbsent(anchor.root, prefixTransaction); err != nil {
		return err
	}

	content, err := storeReadAt(anchor.root, prefixBindingName)
	if err != nil {
		return err
	}

	var binding prefixBinding
	if err = s.unseal("prefix/"+anchor.path+"/binding", content, &binding); err != nil {
		return fmt.Errorf("native prefix is corrupt or bound to a different owner store: %w", err)
	}

	fence, err := storeFileObjectAt(anchor.root, prefixPermanentLock)
	if err != nil {
		return err
	}

	object, err := storeDirectoryObject(anchor.root)
	if err != nil {
		return err
	}

	if binding.Version != storeFormatVersion || binding.OwnerID != s.metadata.OwnerID ||
		binding.Epoch != s.metadata.Epoch || binding.StorePath != s.directory || binding.Prefix != identity.Prefix ||
		binding.Provider != identity.ProviderID || binding.Native != identity.PrefixObject ||
		binding.Fence != fence || binding.Anchor != object {
		return errors.New("native prefix coordination anchor belongs to a different store or native object")
	}

	return s.validatePrefixLayout(anchor)
}

func (s *store) validatePrefixLayout(anchor *prefixAnchor) error {
	names, err := storeNamesAt(anchor.root, prefixFixedFileCount)
	if err != nil {
		return err
	}

	expected := map[string]bool{
		prefixBindingName: true, prefixBarrierName: true, prefixBarrierSpare: true, prefixPermanentLock: true,
	}
	if len(names) != len(expected) {
		return errors.New("native prefix coordination anchor has missing or unexpected files")
	}

	for _, name := range names {
		if !expected[name] {
			return errors.New("native prefix coordination anchor contains an unexpected file")
		}

		if err = storeValidateAt(anchor.root, name, name != prefixPermanentLock); err != nil {
			return err
		}
	}

	_, err = s.readPrefixBarrier(anchor)
	return err
}

func storeAdoptDescriptor(fd uintptr) (*os.File, error) {
	if fd != uintptr(int(fd)) || int(fd) < 3 {
		return nil, errors.New("inherited prefix fence descriptor is invalid")
	}

	file := os.NewFile(fd, "inherited-package-owner-prefix-fence")
	var stamp unix.Stat_t
	if err := unix.Fstat(int(fd), &stamp); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	if err := storeValidateFile(&stamp); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	unix.CloseOnExec(int(fd))
	flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0)
	if err == nil && flags&unix.FD_CLOEXEC == 0 {
		err = errors.New("inherited prefix fence could not become close-on-exec")
	}

	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return file, nil
}

func storeCheckInheritedDescriptor(parent *os.File, name string, file *os.File) error {
	expected, before, err := storeOpenPrivateAt(parent, name, unix.O_RDONLY)
	if err != nil {
		return err
	}

	var actual unix.Stat_t
	err = unix.Fstat(int(file.Fd()), &actual)
	if err == nil && (storeStampObject(&actual) != storeStampObject(&before) || storeValidateFile(&actual) != nil) {
		err = errors.New("inherited prefix fence is not the enrolled permanent lock file")
	}

	if err == nil {
		err = storeFlock(file, 0)
	}

	return errors.Join(err, expected.Close())
}

func storeFileObjectAt(parent *os.File, name string) (storeObject, error) {
	file, stamp, err := storeOpenPrivateAt(parent, name, unix.O_RDONLY)
	if err != nil {
		return storeObject{}, err
	}

	return storeStampObject(&stamp), file.Close()
}

func storeValidateNativeAt(parent *os.File) error {
	fd, err := unix.Openat(int(parent.Fd()), "native",
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open package owner native contexts directory: %w", err)
	}

	file := os.NewFile(uintptr(fd), "native")
	var stamp unix.Stat_t
	if err = unix.Fstat(fd, &stamp); err == nil {
		err = storeValidateDirectory(&stamp, true)
	}

	return errors.Join(err, file.Close())
}

func storeDirectoryObject(file *os.File) (storeObject, error) {
	var stamp unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stamp); err != nil {
		return storeObject{}, fmt.Errorf("check private native coordination directory: %w", err)
	}

	if err := storeValidateDirectory(&stamp, true); err != nil {
		return storeObject{}, err
	}

	return storeStampObject(&stamp), nil
}

type prefixBinding struct {
	Version   uint32                    `json:"version"`
	OwnerID   string                    `json:"owner_id"`
	Epoch     string                    `json:"epoch"`
	StorePath string                    `json:"store_path"`
	Prefix    string                    `json:"prefix"`
	Provider  string                    `json:"provider"`
	Native    homebrewexec.FileIdentity `json:"native"`
	Fence     storeObject               `json:"fence"`
	Anchor    storeObject               `json:"anchor"`
}

func (f *prefixFence) file() *os.File {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.descriptor
}

func (f *prefixFence) generation() uint64 {
	return f.value
}
