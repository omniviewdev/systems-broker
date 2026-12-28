package sshconfig

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/omniviewdev/systems-broker/internal/sshfile"
)

type directive struct {
	key      string
	source   string
	args     []string
	children [][]directive
	line     int
}

type configuration struct {
	source string
	roots  [][]directive
	hosts  []Host
}

// configSource is one root configuration file. A system file may be absent;
// its relative Include lines resolve against includeDir, as in OpenSSH.
type configSource struct {
	path       string
	includeDir string
	system     bool
}

type loader struct {
	seen        map[string]struct{}
	local       localIdentity
	includeBase string
	stack       []os.FileInfo
	hosts       []Host
	files       int
	bytes       int
}

// sources returns the files OpenSSH reads: an explicit path alone, as with
// "ssh -F", or the user's ~/.ssh/config followed by the system ssh_config.
func sources(path string, local localIdentity) ([]configSource, error) {
	user, err := configPath(path, local)
	if err != nil || path != "" {
		return []configSource{{path: user}}, err
	}
	system, err := systemConfigSource()
	if err != nil {
		return nil, err
	}
	return []configSource{{path: user}, system}, nil
}

func load(ctx context.Context, path string) (*configuration, localIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nil, localIdentity{}, fmt.Errorf("read SSH configuration: %w", err)
	}
	local, err := selectedLocalIdentity()
	if err != nil {
		return nil, localIdentity{}, err
	}
	roots, err := sources(path, local)
	if err != nil {
		return nil, local, err
	}
	tree, err := loadSources(ctx, roots, local)
	return tree, local, err
}

// loadSources reads every existing root. A missing explicit or user file is
// skipped only when another root exists; with none, the error wraps
// [os.ErrNotExist].
func loadSources(ctx context.Context, roots []configSource, local localIdentity) (*configuration, error) {
	reader := loader{seen: make(map[string]struct{}), local: local}
	tree := &configuration{source: roots[0].path}
	var missing error
	for _, root := range roots {
		if _, err := os.Stat(root.path); err != nil {
			failure := fmt.Errorf("read SSH configuration %s: %w", root.path, err)
			if !errors.Is(err, os.ErrNotExist) {
				// Only the absence of every file means no configuration;
				// an unreadable file must not pass as a missing one.
				return nil, failure
			}
			missing = errors.Join(missing, failure)
			continue
		}
		reader.includeBase = filepath.Join(local.home, ".ssh")
		switch {
		case root.system:
			reader.includeBase = root.includeDir
		case root.path == filepath.Join(string(filepath.Separator), "etc", "ssh", "ssh_config"):
			reader.includeBase = filepath.Dir(root.path)
		}
		nodes, err := reader.file(ctx, root.path, 0)
		if err != nil {
			return tree, err
		}
		tree.roots = append(tree.roots, nodes)
	}
	tree.hosts = reader.hosts
	if len(tree.roots) == 0 {
		return nil, missing
	}
	return tree, nil
}

func (l *loader) file(ctx context.Context, path string, depth int) ([]directive, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read SSH configuration: %w", err)
	}
	if depth > maxDepth {
		return nil, fmt.Errorf("SSH Include depth exceeds %d at %s", maxDepth, path)
	}
	if l.files == maxFiles {
		return nil, fmt.Errorf("SSH configuration exceeds %d files at %s", maxFiles, path)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("read SSH configuration %s: %w", path, err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return nil, fmt.Errorf("inspect SSH configuration %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("SSH configuration %s is not a regular file", path)
	}
	for _, ancestor := range l.stack {
		if os.SameFile(ancestor, info) {
			return nil, fmt.Errorf("SSH Include cycle at %s", path)
		}
	}
	l.files++
	data, err := readConfigFile(path, canonical, maxBytes-l.bytes)
	if err != nil {
		if problem, found := errors.AsType[*sshfile.PermissionError](err); found {
			return nil, problem
		}
		return nil, fmt.Errorf("read SSH configuration %s: %w", path, err)
	}
	l.bytes += len(data)
	l.stack = append(l.stack, info)
	nodes, err := l.lines(ctx, path, data, depth)
	l.stack = l.stack[:len(l.stack)-1]
	return nodes, err
}

func readConfigFile(path, canonical string, remaining int) ([]byte, error) {
	file, err := openConfig(canonical)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		closeErr := file.Close()
		return nil, errors.Join(errors.New("configuration is not a readable regular file"), statErr, closeErr)
	}
	if authorityErr := sshfile.CheckWritable(file); authorityErr != nil {
		return nil, errors.Join(namedProblem(authorityErr, canonical, path), file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, int64(remaining)+1))
	closeErr := file.Close()
	if readCloseErr := errors.Join(readErr, closeErr); readCloseErr != nil {
		return nil, readCloseErr
	}
	if len(data) > remaining {
		return nil, fmt.Errorf("SSH configuration exceeds %d total bytes", maxBytes)
	}
	return data, nil
}

// namedProblem reports a permission problem under the configured path, not
// the resolved symlink target that was opened.
func namedProblem(err error, canonical, path string) error {
	problem, found := errors.AsType[*sshfile.PermissionError](err)
	if !found || canonical == path {
		return err
	}
	named := *problem
	named.Path = path
	named.Fix = strings.ReplaceAll(named.Fix, sshfile.ShellPath(canonical), sshfile.ShellPath(path))
	return &named
}

const (
	initialDirectiveCapacity = 8
	initialIncludeCapacity   = 4
	scannerLineEndingBytes   = 2
)

func (l *loader) lines(ctx context.Context, path string, data []byte, depth int) ([]directive, error) {
	nodes := make([]directive, 0, initialDirectiveCapacity)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, min(scannerBuffer, len(data)+1)), maxLineBytes+scannerLineEndingBytes)
	line := 0
	for scanner.Scan() {
		line++
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read SSH configuration: %w", err)
		}
		parsed, err := lexLine(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if parsed.key == "" {
			continue
		}
		node := directive{key: parsed.key, args: parsed.args, source: path, line: line}
		if parsed.key == hostKeyword {
			if aliasErr := l.aliases(&node); aliasErr != nil {
				return nil, aliasErr
			}
		}
		if parsed.key == "include" {
			node.children, err = l.includes(ctx, &node, depth)
			if err != nil {
				return nil, err
			}
		}
		nodes = append(nodes, node)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s:%d: line exceeds %d bytes or cannot be read: %w",
			path, line+1, maxLineBytes, err)
	}
	return nodes, nil
}

func (l *loader) aliases(node *directive) error {
	for _, pattern := range node.args {
		if pattern == "" || pattern == "!" || strings.ContainsFunc(pattern, unicode.IsSpace) {
			return fmt.Errorf("%s:%d: invalid Host pattern", node.source, node.line)
		}
		// Patterns are only compared with names, so any printable pattern is
		// accepted; a literal that is not a valid alias, such as systemd's
		// machine/.host, cannot be requested and is not listed.
		if !literalAlias(pattern) || !matchesPatterns(node.args, pattern, false) || validAlias(pattern) != nil {
			continue
		}
		if _, exists := l.seen[pattern]; exists {
			continue
		}
		if len(l.hosts) == maxAliases {
			return fmt.Errorf("SSH configuration exceeds %d aliases", maxAliases)
		}
		l.seen[pattern] = struct{}{}
		l.hosts = append(l.hosts, Host{Alias: pattern, Source: node.source, Line: node.line})
	}
	return nil
}

func (l *loader) includes(ctx context.Context, node *directive, depth int) ([][]directive, error) {
	children := make([][]directive, 0, initialIncludeCapacity)
	for _, argument := range node.args {
		pattern, err := expandInclude(argument, l.local)
		if err != nil {
			return nil, incompatible(node, err.Error())
		}
		// Windows OpenSSH accepts both separators; the glob walk splits on the native one.
		pattern = filepath.FromSlash(pattern)
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(l.includeBase, pattern)
		}
		matches, err := includeMatches(ctx, pattern, maxFiles-l.files)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: Include: %w", node.source, node.line, err)
		}
		for _, match := range matches {
			included, includeErr := l.file(ctx, match, depth+1)
			if includeErr != nil {
				return nil, fmt.Errorf("%s:%d: Include: %w", node.source, node.line, includeErr)
			}
			children = append(children, included)
		}
	}
	return children, nil
}
