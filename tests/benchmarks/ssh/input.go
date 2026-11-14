package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

type inputs struct {
	address  string
	config   *ssh.ClientConfig
	artifact bootstrap.Artifact
	file     *os.File
}

func readInputs() (*inputs, error) {
	address := os.Getenv("BROKER_TEST_SSH_ADDR")
	user := os.Getenv("BROKER_TEST_SSH_USER")
	keyPath := os.Getenv("BROKER_TEST_SSH_KEY")
	hostsPath := os.Getenv("BROKER_TEST_KNOWN_HOSTS")
	manifestPath := os.Getenv("BROKER_TEST_MANIFEST")
	artifacts := os.Getenv("BROKER_TEST_ARTIFACTS")
	if address == "" || user == "" || user == "root" || len(user) > 128 || keyPath == "" || hostsPath == "" ||
		manifestPath == "" || artifacts == "" {
		return nil, errors.New(
			"upload needs existing non-root BROKER_TEST_SSH_ADDR/USER/KEY, BROKER_TEST_KNOWN_HOSTS, BROKER_TEST_MANIFEST, BROKER_TEST_ARTIFACTS",
		)
	}
	host, portText, err := net.SplitHostPort(address)
	port, portErr := strconv.Atoi(portText)
	if err != nil || host == "" || len(address) > 512 || portErr != nil || port < 1 || port > 65535 {
		return nil, errors.New("invalid SSH fixture address")
	}
	key, err := readBounded(keyPath, maxKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("bounded SSH private key read: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	clear(key)
	if err != nil {
		return nil, errors.New("cannot parse existing SSH private key")
	}
	hosts, err := readBounded(hostsPath, maxHostsBytes)
	if err != nil {
		return nil, fmt.Errorf("bounded host key read: %w", err)
	}
	callback, err := pinnedHost(address, hosts)
	if err != nil {
		return nil, err
	}
	data, err := readBounded(manifestPath, maxManifestBytes)
	if err != nil {
		return nil, fmt.Errorf("bounded manifest read: %w", err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		return nil, err
	}
	// The owned integration fixture publishes one actual Linux executable.
	if len(manifest.Artifacts) != 1 || manifest.Artifacts[0].Platform != "linux" {
		return nil, errors.New("upload benchmark requires the single Linux integration artifact")
	}
	artifact := manifest.Artifacts[0]
	file, err := openArtifact(artifacts, &artifact)
	if err != nil {
		return nil, err
	}
	return &inputs{
		address: address,
		config: &ssh.ClientConfig{
			User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: callback, Timeout: sshTimeout,
		},
		artifact: artifact,
		file:     file,
	}, nil
}

func pinnedHost(address string, data []byte) (ssh.HostKeyCallback, error) {
	marker, hosts, key, _, rest, err := ssh.ParseKnownHosts(data)
	if err != nil || marker != "" || len(hosts) != 1 || hosts[0] != knownhosts.Normalize(address) ||
		len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("expected exactly the fixture address and one pinned host key")
	}
	return ssh.FixedHostKey(key), nil
}

func readBounded(path string, maximum int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, errors.New("input is not a regular file within its size cap")
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("input exceeds its size cap")
	}
	return data, nil
}

func openArtifact(directory string, artifact *bootstrap.Artifact) (*os.File, error) {
	if artifact.Size <= 0 || artifact.Size > maxArtifactBytes {
		return nil, errors.New("artifact exceeds the upload benchmark's 128 MiB cap")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(artifact.Name)
	if err != nil {
		return nil, err
	}
	fail := func(cause error) (*os.File, error) { _ = file.Close(); return nil, cause }
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Size() != artifact.Size {
		return fail(errors.New("artifact is not a regular file of its declared size"))
	}
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(file, artifact.Size+1))
	if err != nil {
		return fail(err)
	}
	if count != artifact.Size || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return fail(errors.New("local executable SHA-256 mismatch"))
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return file, nil
}
