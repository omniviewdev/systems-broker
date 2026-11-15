//go:build darwin

package packages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Installed receipts and Caskroom metadata follow Homebrew's AbstractTab,
// Cask::Tab, and Cask::Caskroom formats. These private formats may evolve;
// unknown or damaged evidence is reported, never repaired or evaluated.
// https://docs.brew.sh/rubydoc/AbstractTab.html
// https://docs.brew.sh/rubydoc/Cask/Tab.html
// https://docs.brew.sh/rubydoc/Cask/Caskroom.html
func (p *Probe) collectHomebrew(ctx context.Context, enrichment packageEnrichment, start time.Time) (*v1.Batch, error) {
	inventory := newHomebrewInventory(ctx, enrichment, start)
	prefixes, discoveryErr := discoverHomebrewPrefixes(ctx, os.Getenv("HOMEBREW_PREFIX"), os.Getenv("PATH"))
	if discoveryErr != nil {
		if err := inventory.tolerate(
			discoveryErr,
			"Homebrew prefix discovery was incomplete; inspect HOMEBREW_PREFIX and absolute PATH entries",
			true,
		); err != nil {
			if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED {
				return nil, homebrewError(err, "prefix discovery")
			}
			inventory.partial(err.Error(), true)
		}
	}
	batch, err := inventory.collectPrefixes(prefixes)
	if status, ok := errors.AsType[*extension.Error](
		err,
	); ok && status.Code == v1.Code_NOT_FOUND &&
		discoveryErr != nil {
		return nil, homebrewError(discoveryErr, "prefix discovery")
	}
	return batch, err
}

func (i *homebrewInventory) collectPrefixes(prefixes []string) (*v1.Batch, error) {
	found := false
	var unavailable error
	for _, prefix := range prefixes {
		present, err := i.collectPrefix(prefix)
		found = found || present
		if err != nil {
			unavailable = err
			if stop := i.tolerate(
				err,
				"One or more Homebrew prefixes were only partially inventoried",
				true,
			); stop != nil {
				return i.stopped(stop)
			}
		}
	}
	if err := i.ctx.Err(); err != nil {
		return nil, homebrewError(err, "collection")
	}
	if !found {
		if unavailable != nil {
			return nil, homebrewError(unavailable, "prefix observation")
		}
		return nil, extension.Status(
			v1.Code_NOT_FOUND,
			"Homebrew installed package provider was not found at /opt/homebrew, /usr/local, HOMEBREW_PREFIX, or absolute PATH brew locations; expose a readable existing prefix; no installation or network access is attempted",
		)
	}
	return i.finish(), nil
}

func (i *homebrewInventory) collectPrefix(prefix string) (bool, error) {
	if err := i.ctx.Err(); err != nil {
		return false, err
	}
	tree, err := openHomebrewTree(i, prefix)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer tree.close()
	firstRecord := len(i.batch.GetRecords())
	present, collectErr := tree.collect()
	if !present {
		return false, collectErr
	}
	inspectErr := tree.inspect(firstRecord)
	if collectErr != nil {
		return true, collectErr
	}
	return true, inspectErr
}

func (i *homebrewInventory) stopped(err error) (*v1.Batch, error) {
	if status, ok := errors.AsType[*extension.Error](err); ok && status.Code == v1.Code_RESOURCE_EXHAUSTED {
		i.partial(status.Error(), true)
		return i.finish(), nil
	}
	return nil, homebrewError(err, "collection")
}

type homebrewDiscovery struct {
	ctx      context.Context
	prefixes []string
	seen     map[string]struct{}
	err      error
}

func discoverHomebrewPrefixes(ctx context.Context, configured, searchPath string) ([]string, error) {
	discovery := homebrewDiscovery{
		ctx: ctx, prefixes: make([]string, 0, maxHomebrewPrefixes), seen: make(map[string]struct{}),
	}
	if configured != "" {
		discovery.add(configured)
	}
	discovery.add("/opt/homebrew")
	discovery.add("/usr/local")
	discovery.search(searchPath)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	slices.Sort(discovery.prefixes)
	return discovery.prefixes, discovery.err
}

func (d *homebrewDiscovery) add(path string) {
	if err := d.ctx.Err(); err != nil {
		d.err = err
		return
	}
	if !filepath.IsAbs(path) || !homebrewText(path, maxHomebrewPathLength) {
		d.err = extension.Status(v1.Code_DATA_GAP, "Homebrew prefix discovery ignored a non-absolute or invalid prefix")
		return
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.err = err
		}
		return
	}
	if _, exists := d.seen[canonical]; exists {
		return
	}
	if len(d.prefixes) >= maxHomebrewPrefixes {
		d.err = extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew prefix discovery reached its 16-prefix bound; enumeration is incomplete",
		)
		return
	}
	d.seen[canonical] = struct{}{}
	d.prefixes = append(d.prefixes, canonical)
}

func (d *homebrewDiscovery) search(searchPath string) {
	if len(searchPath) > maxHomebrewPathBytes {
		searchPath = searchPath[:maxHomebrewPathBytes]
		if end := strings.LastIndexByte(searchPath, os.PathListSeparator); end >= 0 {
			searchPath = searchPath[:end]
		} else {
			searchPath = ""
		}
		d.err = extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"Homebrew prefix discovery reached its 64 KiB PATH bound; enumeration is incomplete",
		)
	}
	for count := 0; searchPath != ""; count++ {
		if err := d.ctx.Err(); err != nil {
			d.err = err
			return
		}
		if count >= maxHomebrewPathEntries {
			d.err = extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"Homebrew prefix discovery reached its 128-PATH-entry bound; enumeration is incomplete",
			)
			return
		}
		directory, rest, _ := strings.Cut(searchPath, string(os.PathListSeparator))
		searchPath = rest
		if filepath.IsAbs(directory) && homebrewText(directory, maxHomebrewPathLength) {
			d.executable(directory)
		}
	}
}

func (d *homebrewDiscovery) executable(directory string) {
	resolved, err := filepath.EvalSymlinks(filepath.Join(directory, "brew"))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			d.err = err
		}
		return
	}
	// Resolve PATH symlinks before anchoring the metadata check so a shim may
	// point outside its PATH directory without permitting an unrooted stat.
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			d.err = err
		}
		return
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(filepath.Base(resolved))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			d.err = err
		}
		return
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&homebrewExecutableBits == 0 {
		return
	}
	if filepath.Base(directory) == "bin" {
		d.add(filepath.Dir(directory))
	}
	if filepath.Base(resolved) == "brew" && filepath.Base(filepath.Dir(resolved)) == "bin" {
		d.add(filepath.Dir(filepath.Dir(resolved)))
	}
}

func (t *homebrewTree) collect() (bool, error) {
	present := false
	for _, provider := range []string{homebrewCellarDirectory, "Caskroom"} {
		info, err := t.root.Lstat(provider)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		present = true
		if err != nil {
			if stop := t.inventory.tolerate(
				err,
				"A Homebrew Cellar or Caskroom could not be inspected",
				true,
			); stop != nil {
				return present, stop
			}
			continue
		}
		if !info.IsDir() {
			t.inventory.partial("A Homebrew Cellar or Caskroom was not a native directory and was not followed", true)
			continue
		}
		directory, openErr := t.open(t.directory, provider, provider, true)
		if openErr != nil {
			if stop := t.inventory.tolerate(
				openErr,
				"A Homebrew Cellar or Caskroom could not be opened safely",
				true,
			); stop != nil {
				return present, stop
			}
			continue
		}
		collectErr := t.collectProvider(directory, provider)
		_ = directory.Close()
		if collectErr != nil {
			return present, collectErr
		}
	}
	return present, nil
}

func (t *homebrewTree) collectProvider(directory *os.File, provider string) error {
	entries, err := t.children(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if !entry.IsDir() || !homebrewName(entry.Name()) {
			t.inventory.partial("One or more non-native or invalid Homebrew package directories were omitted", true)
			continue
		}
		path := filepath.Join(provider, entry.Name())
		child, openErr := t.open(directory, entry.Name(), path, true)
		if openErr != nil {
			if stop := t.inventory.tolerate(
				openErr,
				"One or more Homebrew package directories could not be opened safely",
				true,
			); stop != nil {
				return stop
			}
			continue
		}
		var collectErr error
		if provider == homebrewCellarDirectory {
			collectErr = t.formula(child, path, entry.Name())
		} else {
			collectErr = t.cask(child, path, entry.Name())
		}
		_ = child.Close()
		if stop := t.inventory.tolerate(
			collectErr,
			"One or more Homebrew package installations had missing, malformed, or unsafe metadata and were omitted",
			true,
		); stop != nil {
			return stop
		}
	}
	return nil
}

func (t *homebrewTree) formula(rack *os.File, path, name string) error {
	versions, err := t.children(rack)
	if err != nil {
		return err
	}
	for _, entry := range versions {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if !entry.IsDir() || !homebrewText(entry.Name(), maxVersionBytes) {
			t.inventory.partial("One or more non-native or invalid Homebrew keg directories were omitted", true)
			continue
		}
		if collectErr := t.keg(rack, path, name, entry.Name()); collectErr != nil {
			if stop := t.inventory.tolerate(
				collectErr,
				"One or more Homebrew formula kegs lacked valid readable installation receipts and were omitted",
				true,
			); stop != nil {
				return stop
			}
		}
	}
	return nil
}

func (t *homebrewTree) keg(rack *os.File, path, name, version string) error {
	kegPath := filepath.Join(path, version)
	keg, err := t.open(rack, version, kegPath, true)
	if err != nil {
		return err
	}
	var receipt homebrewReceipt
	data, readErr := t.readJSON(keg, "INSTALL_RECEIPT.json", filepath.Join(kegPath, "INSTALL_RECEIPT.json"), &receipt)
	_ = keg.Close()
	if readErr != nil {
		return readErr
	}
	if !homebrewText(receipt.HomebrewVersion, maxVersionBytes) || receipt.Source == nil {
		return extension.Status(v1.Code_DATA_GAP, "Homebrew formula receipt lacks native installation evidence")
	}
	if t.inventory.wantMetadata {
		receipt.metadata = t.receiptMetadata(data)
	}
	return t.add("formula", "formula/"+name+"/"+version, homebrewPackageName(name, &receipt), version, &receipt, nil)
}

type homebrewCaskDefinition struct {
	version, timestamp string
}

func (t *homebrewTree) cask(directory *os.File, path, token string) error {
	metadataPath := filepath.Join(path, ".metadata")
	metadata, err := t.open(directory, ".metadata", metadataPath, true)
	if err != nil {
		return err
	}
	defer func() { _ = metadata.Close() }()
	definition, err := t.latestCaskDefinition(metadata, metadataPath)
	if err != nil {
		return err
	}
	if definition.timestamp == "" {
		return extension.Status(
			v1.Code_DATA_GAP,
			"Homebrew cask has no timestamped installed definition; an uninstalled application is not asserted",
		)
	}
	receipt, err := t.caskReceipt(metadata, metadataPath, definition.version)
	if err != nil {
		return err
	}
	installed, err := t.readCaskDefinition(metadata, metadataPath, token, definition)
	if err != nil {
		return err
	}
	name := homebrewPackageName(token, &receipt)
	if name == token {
		owner, rest, ownerFound := strings.Cut(installed.FullToken, "/")
		repository, nativeToken, tokenFound := strings.Cut(rest, "/")
		if ownerFound && tokenFound && homebrewName(owner) && homebrewName(repository) && nativeToken == token {
			name = installed.FullToken
		}
	}
	if t.inventory.wantMetadata {
		receipt.metadata = t.mergeCaskMetadata(receipt.metadata, installed.metadata)
	}
	return t.add("cask", "cask/"+token, name, definition.version, &receipt, installed.Description)
}

func (t *homebrewTree) caskReceipt(metadata *os.File, path, version string) (homebrewReceipt, error) {
	var receipt homebrewReceipt
	data, err := t.readJSON(metadata, "INSTALL_RECEIPT.json", filepath.Join(path, "INSTALL_RECEIPT.json"), &receipt)
	if errors.Is(err, os.ErrNotExist) {
		return homebrewReceipt{}, nil
	}
	if err == nil && (!homebrewText(receipt.HomebrewVersion, maxVersionBytes) || receipt.Source == nil) {
		err = extension.Status(v1.Code_DATA_GAP, "Homebrew cask receipt lacks native installation evidence")
	}
	if err != nil {
		stop := t.inventory.tolerate(
			err,
			"One or more installed cask receipts could not be decoded; optional receipt facts are omitted",
			false,
		)
		return homebrewReceipt{}, stop
	}
	if receipt.Source.Version != nil && *receipt.Source.Version != version {
		t.inventory.partial(
			"One or more cask receipt versions differ from the newest installed definition; optional receipt facts are omitted",
			true,
		)
		return homebrewReceipt{}, nil
	}
	if t.inventory.wantMetadata {
		receipt.metadata = t.receiptMetadata(data)
	}
	return receipt, nil
}

// Homebrew selects the greatest timestamp across all versions before checking
// for an installed definition. Never fall back to an older definition when the
// newest metadata is incomplete: that could resurrect an uninstalled cask.
func (t *homebrewTree) latestCaskDefinition(metadata *os.File, path string) (homebrewCaskDefinition, error) {
	var latest homebrewCaskDefinition
	versions, err := t.children(metadata)
	if err != nil {
		return latest, err
	}
	for _, version := range versions {
		if strings.HasPrefix(version.Name(), ".") {
			continue
		}
		if version.Type()&os.ModeSymlink != 0 {
			return latest, extension.Status(
				v1.Code_DATA_GAP,
				"Homebrew cask version metadata is a symlink and was not followed",
			)
		}
		if !version.IsDir() {
			continue
		}
		if !homebrewText(version.Name(), maxVersionBytes) {
			return latest, extension.Status(v1.Code_DATA_GAP, "Homebrew installed cask version metadata is invalid")
		}
		candidate, readErr := t.caskTimestamp(metadata, path, version.Name())
		if readErr != nil {
			return latest, readErr
		}
		if candidate.timestamp > latest.timestamp {
			latest = candidate
		}
	}
	return latest, nil
}

func (t *homebrewTree) caskTimestamp(metadata *os.File, path, version string) (homebrewCaskDefinition, error) {
	latest := homebrewCaskDefinition{version: version}
	directory, err := t.open(metadata, version, filepath.Join(path, version), true)
	if err != nil {
		return latest, err
	}
	defer func() { _ = directory.Close() }()
	timestamps, err := t.children(directory)
	if err != nil {
		return latest, err
	}
	for _, timestamp := range timestamps {
		if strings.HasPrefix(timestamp.Name(), ".") {
			continue
		}
		if !timestamp.IsDir() || !homebrewText(timestamp.Name(), maxPackageNameBytes) {
			return latest, extension.Status(
				v1.Code_DATA_GAP,
				"Homebrew cask timestamp metadata is not a safe native directory",
			)
		}
		if timestamp.Name() > latest.timestamp {
			latest.timestamp = timestamp.Name()
		}
	}
	return latest, nil
}

func (t *homebrewTree) readCaskDefinition(
	metadata *os.File,
	path, token string,
	definition homebrewCaskDefinition,
) (*homebrewCaskMetadata, error) {
	versionPath := filepath.Join(path, definition.version)
	version, err := t.open(metadata, definition.version, versionPath, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = version.Close() }()
	timestampPath := filepath.Join(versionPath, definition.timestamp)
	timestamp, err := t.open(version, definition.timestamp, timestampPath, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = timestamp.Close() }()
	casksPath := filepath.Join(timestampPath, "Casks")
	casks, err := t.open(timestamp, "Casks", casksPath, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = casks.Close() }()
	return t.installedCaskFile(casks, casksPath, token, definition.version)
}

func (t *homebrewTree) installedCaskFile(casks *os.File, path, token, version string) (*homebrewCaskMetadata, error) {
	for _, suffix := range []string{".json", ".internal.json", ".rb"} {
		name := token + suffix
		if suffix == ".rb" {
			file, openErr := t.open(casks, name, filepath.Join(path, name), false)
			if openErr == nil {
				_ = file.Close()
				return &homebrewCaskMetadata{}, nil
			}
			if errors.Is(openErr, os.ErrNotExist) {
				continue
			}
			return nil, openErr
		}
		installed, readErr := t.readInstalledCaskJSON(casks, path, name, token, version)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		return installed, readErr
	}
	return nil, extension.Status(v1.Code_DATA_GAP, "Homebrew cask newest metadata has no installed definition")
}

func (t *homebrewTree) readInstalledCaskJSON(
	casks *os.File,
	path, name, token, version string,
) (*homebrewCaskMetadata, error) {
	var installed homebrewCaskMetadata
	var target any = &installed.homebrewCaskIdentity
	if t.inventory.wantDescription {
		target = &installed
	}
	data, err := t.readJSON(casks, name, filepath.Join(path, name), target)
	if err != nil {
		return nil, err
	}
	if installed.Token != "" && installed.Token != token ||
		installed.Version != nil && *installed.Version != version {
		return nil, extension.Status(
			v1.Code_DATA_GAP,
			"Homebrew installed cask JSON disagrees with its native token or installed version",
		)
	}
	if t.inventory.wantMetadata {
		installed.metadata = t.caskMetadata(data)
	}
	return &installed, nil
}
