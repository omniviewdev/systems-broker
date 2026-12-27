package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	maxConfigFileBytes = 1 << 20
	sshAgentTimeout    = 5 * time.Second
	sshConnectTimeout  = 15 * time.Second
	defaultSSHPort     = "22"
	sshPortBits        = 16
)

type sshTarget struct {
	user    string
	address string
}

type sshAuthentication struct {
	method     ssh.AuthMethod
	connection net.Conn
}

func remote(ctx context.Context, options *cliOptions) (*client.Client, error) {
	target, err := parseSSHTarget(options.host, defaultSSHUser())
	if err != nil {
		return nil, err
	}
	check, err := hostKeyCallback(options.knownHosts)
	if err != nil {
		return nil, err
	}
	manifest, err := readManifest(options.manifest)
	if err != nil {
		return nil, err
	}
	authentication, err := loadSSHAuthentication(ctx, options.key)
	if err != nil {
		return nil, err
	}

	connection, connectErr := client.Remote(ctx, &bootstrap.Options{
		Address: target.address,
		SSHConfig: &ssh.ClientConfig{
			User:            target.user,
			Auth:            []ssh.AuthMethod{authentication.method},
			HostKeyCallback: check,
			Timeout:         sshConnectTimeout,
		},
		ArtifactDir:           options.artifacts,
		Manifest:              manifest,
		FilesystemRoots:       options.filesystemRoots,
		AllowProcessInventory: options.allowProcessInventory,
		AllowDriveTopology:    options.allowDriveTopology,
		AllowEnclosureQueries: options.allowEnclosureQueries,
		CollectionGrants:      options.collectionGrants,
	})
	closeErr := authentication.close()
	if closeErr != nil {
		if connection != nil {
			if clientCloseErr := connection.Close(); clientCloseErr != nil {
				closeErr = errors.Join(
					closeErr,
					fmt.Errorf("close remote broker after SSH agent failure: %w", clientCloseErr),
				)
			}
		}
		return nil, errors.Join(connectErr, closeErr)
	}
	if connectErr != nil {
		return nil, fmt.Errorf("connect remote broker: %w", connectErr)
	}
	return connection, nil
}

func parseSSHTarget(value, defaultUser string) (sshTarget, error) {
	user := defaultUser
	if index := strings.LastIndexByte(value, '@'); index >= 0 {
		user, value = value[:index], value[index+1:]
	}
	if user == "" || value == "" {
		return sshTarget{}, errors.New("SSH user and host are required")
	}
	address, err := sshAddress(value)
	if err != nil {
		return sshTarget{}, err
	}
	return sshTarget{user: user, address: address}, nil
}

func defaultSSHUser() string {
	if user := os.Getenv("USER"); user != "" {
		return user
	}
	return os.Getenv("USERNAME")
}

func sshAddress(value string) (string, error) {
	host, port, err := net.SplitHostPort(value)
	if err == nil {
		if host == "" {
			return "", errors.New("SSH host is required")
		}
		number, parseErr := strconv.ParseUint(port, decimalBase, sshPortBits)
		if parseErr != nil || number == 0 {
			return "", fmt.Errorf("invalid SSH port %q", port)
		}
		return net.JoinHostPort(host, port), nil
	}

	host = value
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		host = value[1 : len(value)-1]
	}
	if strings.ContainsAny(value, ":[]") {
		address, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !address.Is6() {
			return "", fmt.Errorf("invalid SSH address %q: %w", value, err)
		}
	} else if strings.ContainsAny(host, "/\\ \t\r\n") {
		return "", fmt.Errorf("invalid SSH host %q", host)
	}
	return net.JoinHostPort(host, defaultSSHPort), nil
}

func hostKeyCallback(path string) (ssh.HostKeyCallback, error) {
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("locate known-hosts file: %w", err)
		}
		path = filepath.Join(home, ".ssh", "known_hosts")
	}
	callback, err := knownhosts.New(path)
	if err != nil {
		return nil, fmt.Errorf("load known-hosts: %w", err)
	}
	return callback, nil
}

func readManifest(path string) (bootstrap.Manifest, error) {
	data, err := readBounded(path, maxConfigFileBytes)
	if err != nil {
		return bootstrap.Manifest{}, fmt.Errorf("read artifact manifest: %w", err)
	}
	var manifest bootstrap.Manifest
	if decodeErr := json.Unmarshal(data, &manifest); decodeErr != nil {
		return bootstrap.Manifest{}, fmt.Errorf("decode artifact manifest: %w", decodeErr)
	}
	return manifest, nil
}

func loadSSHAuthentication(ctx context.Context, keyPath string) (sshAuthentication, error) {
	if keyPath != "" {
		data, err := readBounded(keyPath, maxConfigFileBytes)
		if err != nil {
			return sshAuthentication{}, fmt.Errorf("read SSH private key: %w", err)
		}
		key, err := ssh.ParsePrivateKey(data)
		if err != nil {
			return sshAuthentication{}, fmt.Errorf("parse SSH private key: %w", err)
		}
		return sshAuthentication{method: ssh.PublicKeys(key)}, nil
	}
	socket := os.Getenv("SSH_AUTH_SOCK")
	if socket == "" {
		return sshAuthentication{}, errors.New(
			"provide --key or an SSH agent; passwords remain available through the SDK",
		)
	}
	connection, err := (&net.Dialer{Timeout: sshAgentTimeout}).DialContext(ctx, "unix", socket)
	if err != nil {
		return sshAuthentication{}, fmt.Errorf("connect SSH agent: %w", err)
	}
	return sshAuthentication{
		method:     ssh.PublicKeysCallback(agent.NewClient(connection).Signers),
		connection: connection,
	}, nil
}

func (authentication sshAuthentication) close() error {
	if authentication.connection == nil {
		return nil
	}
	if err := authentication.connection.Close(); err != nil {
		return fmt.Errorf("close SSH agent: %w", err)
	}
	return nil
}

func readBounded(path string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 || maxBytes == math.MaxInt64 {
		return nil, errors.New("invalid file size limit")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", path, err)
	}
	file, err := os.OpenInRoot(filepath.Dir(canonical), filepath.Base(canonical))
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", path, err)
	}
	data, readErr := readRegularFile(file, maxBytes)
	closeErr := file.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close %q: %w", path, closeErr)
	}
	return data, errors.Join(readErr, closeErr)
}

func readRegularFile(file *os.File, maxBytes int64) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", file.Name(), err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", file.Name())
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%q exceeds the %d-byte limit", file.Name(), maxBytes)
	}
	// Read through EOF, not the stat size: a regular file can grow or shrink.
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", file.Name(), err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%q exceeds the %d-byte limit", file.Name(), maxBytes)
	}
	return data, nil
}
