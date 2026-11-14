package main

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	handshakeTimeout    = 10 * time.Second
	maxArtifactBytes    = 128 << 20
	maxSSHKeyBytes      = 64 << 10
	maxSSHManifestBytes = 1 << 20
	sshConnectTimeout   = 10 * time.Second
	sshBootstrapTimeout = 30 * time.Second
	sshCleanupTimeout   = 5 * time.Second
)

type session struct {
	client  *client.Client
	pid     int
	startup map[string]any
}

type processStream struct {
	in   io.WriteCloser
	out  *os.File
	cmd  *exec.Cmd
	once sync.Once
	done chan struct{}
}

func (s *processStream) Read(data []byte) (int, error)  { return s.out.Read(data) }
func (s *processStream) Write(data []byte) (int, error) { return s.in.Write(data) }
func (s *processStream) Close() error {
	s.once.Do(func() {
		_ = s.in.Close()
		_ = s.out.Close()
		_ = s.cmd.Process.Kill()
		<-s.done
	})
	return nil
}

func localStream(ctx context.Context, path string) (*processStream, error) {
	cmd := exec.CommandContext(ctx, path, "--stdio")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, writer, err := os.Pipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	cmd.Stdout = writer
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		_ = writer.Close()
		return nil, err
	}
	_ = writer.Close()
	stream := &processStream{in: in, out: out, cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(stream.done) }()
	return stream, nil
}

func startSession(ctx context.Context, c *config, options *bootstrap.Options) (*session, error) {
	s := &session{startup: make(map[string]any)}
	var stream io.ReadWriteCloser
	artifactPath := c.Broker
	started := time.Now()
	s.startup["requested_start_utc"] = started.UTC().Format(time.RFC3339Nano)
	if c.Transport == transportSSH {
		connection, err := bootstrap.Connect(ctx, options)
		if err != nil {
			return nil, err
		}
		stream = connection
		artifactPath = filepath.Join(options.ArtifactDir, connection.Artifact.Name)
		s.startup["bootstrap_elapsed_ns"] = time.Since(started).Nanoseconds()
		s.startup["bootstrap_scope"] = "SSH authentication, native discovery, verified cold transfer, launch; existing harness; no new SSH server"
		s.startup["bootstrap_platform"] = connection.Platform
		s.startup["artifact_manifest"] = connection.Artifact
		s.startup["cache_hit_actual"] = connection.Cached
		s.startup["broker_pid"] = nil
		s.startup["broker_pid_status"] = "unknown: public bootstrap connection does not expose remote PID"
	} else {
		local, err := localStream(ctx, c.Broker)
		if err != nil {
			return nil, err
		}
		stream = local
		s.pid = local.cmd.Process.Pid
		s.startup["spawn_elapsed_ns"] = time.Since(started).Nanoseconds()
		s.startup["spawn_scope"] = "parent exec.Start return, not child initialization; initialization is included in handshake"
		s.startup["broker_pid"] = s.pid
	}
	handshake := time.Now()
	// Dial owns the full session context. A temporary handshake deadline only
	// closes its transport; cancelling that temporary context must not cancel
	// an already negotiated SDK connection.
	handshakeCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	stop := context.AfterFunc(handshakeCtx, func() { _ = stream.Close() })
	broker, err := client.Dial(ctx, stream, client.Options{})
	stop()
	cancel()
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	s.client = broker
	s.startup["handshake_elapsed_ns"] = time.Since(handshake).Nanoseconds()
	s.startup["startup_and_handshake_elapsed_ns"] = time.Since(started).Nanoseconds()
	s.startup["handshake_complete_utc"] = time.Now().UTC().Format(time.RFC3339Nano)
	s.startup["instance_id"] = broker.InstanceID()
	artifact, err := artifactEvidence(artifactPath)
	if err != nil {
		_ = broker.Close()
		return nil, err
	}
	s.startup["artifact_actual"] = artifact
	return s, nil
}

func artifactEvidence(path string) (map[string]any, error) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if info.GoVersion != toolchain {
		return nil, fmt.Errorf("broker requires %s; actual build toolchain %s", toolchain, info.GoVersion)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(file, maxArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	if size > maxArtifactBytes {
		return nil, errors.New("broker artifact exceeds 128 MiB cap")
	}
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS", "GOARCH", "CGO_ENABLED", "vcs.revision", "vcs.time", "vcs.modified":
			settings[setting.Key] = setting.Value
		}
	}
	return map[string]any{
		"go_version":     info.GoVersion,
		"sha256":         hex.EncodeToString(hash.Sum(nil)),
		"size_bytes":     size,
		"build_settings": settings,
	}, nil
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
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("SSH input file exceeds size cap")
	}
	return data, nil
}

func existingSSHOptions(c *config) (*bootstrap.Options, error) {
	address := os.Getenv("BROKER_TEST_SSH_ADDR")
	user := os.Getenv("BROKER_TEST_SSH_USER")
	keyPath := os.Getenv("BROKER_TEST_SSH_KEY")
	hosts := os.Getenv("BROKER_TEST_KNOWN_HOSTS")
	manifestPath := os.Getenv("BROKER_TEST_MANIFEST")
	artifacts := os.Getenv("BROKER_TEST_ARTIFACTS")
	if address == "" || user == "" || user == "root" || keyPath == "" || hosts == "" || manifestPath == "" ||
		artifacts == "" {
		return nil, errors.New(
			"SSH needs existing non-root BROKER_TEST_SSH_ADDR/USER/KEY, BROKER_TEST_KNOWN_HOSTS, BROKER_TEST_MANIFEST, BROKER_TEST_ARTIFACTS",
		)
	}
	key, err := readBounded(keyPath, maxSSHKeyBytes)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, errors.New("cannot parse existing SSH private key")
	}
	hostKey, err := knownhosts.New(hosts)
	if err != nil {
		return nil, err
	}
	data, err := readBounded(manifestPath, maxSSHManifestBytes)
	if err != nil {
		return nil, err
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		return nil, err
	}
	return &bootstrap.Options{
		Address: address,
		SSHConfig: &ssh.ClientConfig{
			User:            user,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: hostKey,
			Timeout:         sshConnectTimeout,
		},
		Manifest:           manifest,
		ArtifactDir:        artifacts,
		DisableReconcile:   true,
		BootstrapTimeout:   sshBootstrapTimeout,
		CleanupTimeout:     sshCleanupTimeout,
		MaxSessionDuration: c.Timeout,
	}, nil
}
