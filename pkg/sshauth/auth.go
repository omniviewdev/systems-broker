// Package sshauth builds strict SSH authentication without reading from the terminal.
// It supports a constrained OpenSSH profile, not arbitrary OpenSSH configuration.
// Security-key private files, external key providers, agent forwarding, and command-based
// authentication are unsupported. Security keys already loaded in an agent remain usable.
// Callers can add in-memory signers and pinned host keys; secrets that need input come
// only from a caller-supplied [Prompter]. Unknown host keys are never accepted silently:
// [Build]'s verifier returns an [UnknownHostError], and only [TrustHost] enrolls that key.
package sshauth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshfile"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

const (
	disabledOption = "none"
	maxFiles       = 32
	sshTimeout     = 30 * time.Second
)

// Option adds caller-held authentication or trust to [Build].
type Option func(*buildOptions)

type buildOptions struct {
	signers []ssh.Signer
	pins    []ssh.PublicKey
	pinned  bool
}

// WithSigners offers in-memory keys, such as a key from a credential store,
// before file and agent identities. Each signer passes the same algorithm and
// key-size checks as a file identity, and CertificateFiles can certify it.
// Build neither copies nor erases key material; the caller owns the signers.
func WithSigners(signers ...ssh.Signer) Option {
	return func(o *buildOptions) { o.signers = append(o.signers, signers...) }
}

// WithPinnedHostKeys verifies the host against exactly these plain host keys
// instead of known-hosts records. Any other key fails with
// [ErrPinnedHostKeyMismatch] and never becomes an [UnknownHostError].
// Configured known-hosts files are still read for @revoked entries, which
// refuse a pinned key too; an explicitly empty or "none" file list reads
// none. Certificates and insecure algorithms are rejected, and an empty pin
// list fails rather than trusting any host.
func WithPinnedHostKeys(keys ...ssh.PublicKey) Option {
	return func(o *buildOptions) {
		o.pins = append(o.pins, keys...)
		o.pinned = true
	}
}

// Credentials owns what [Build] opened for one configuration: the agent
// connection, the prompt budget, and the identities offered. Close it after
// the connection is established or has failed.
type Credentials struct {
	agent        *ownedAgent
	ctx          context.Context
	budget       *promptBudget
	signers      []ssh.Signer
	certificates []certificateFile
	excluded     []string
}

// Close releases the agent connection. It does not affect an established connection.
func (c *Credentials) Close() error {
	return c.agent.Close()
}

// ForDial returns a copy of config, which Build returned with c, whose
// authentication belongs to one dial: its password and keyboard-interactive
// prompts end when ctx or Build's context ends, and pauser, when not nil, is
// paused while a prompt waits for the user. A refused prompt is not followed
// by another prompt in the same dial.
func (c *Credentials) ForDial(ctx context.Context, config *ssh.ClientConfig, pauser Pauser) *ssh.ClientConfig {
	dial, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	context.AfterFunc(dial, func() { stop() })
	bound := *config
	bound.Auth = authenticationMethods(c.signers, &promptSession{budget: c.budget, ctx: dial, pauser: pauser})
	return &bound
}

// Hints explain an authentication failure from local state, such as a user
// certificate that has expired or is not yet valid, naming the file, or a key
// that a configured algorithm policy excluded, naming its fingerprint.
func (c *Credentials) Hints() []string {
	now := time.Now()
	hints := slices.Clone(c.excluded)
	for index := range c.certificates {
		certificate := &c.certificates[index]
		before, bounded := certificateInstant(certificate.key.ValidBefore)
		after, _ := certificateInstant(certificate.key.ValidAfter)
		switch {
		case certificate.key.ValidBefore != ssh.CertTimeInfinity && bounded && !now.Before(before):
			hints = append(hints, fmt.Sprintf("SSH user certificate %s expired at %s; renew it",
				sshfile.QuotePath(certificate.path), before.UTC().Format(time.RFC3339)))
		case now.Before(after):
			hints = append(hints, fmt.Sprintf("SSH user certificate %s is not valid before %s",
				sshfile.QuotePath(certificate.path), after.UTC().Format(time.RFC3339)))
		}
	}
	return hints
}

// certificateInstant converts certificate seconds; values beyond the time
// range report false.
func certificateInstant(seconds uint64) (time.Time, bool) {
	if seconds > math.MaxInt64 {
		return time.Time{}, false
	}
	return time.Unix(int64(seconds), 0), true
}

// Build prepares authentication and host verification without dialing the target.
// The caller must close the returned Credentials, including after a failed handshake.
// ctx bounds Build, the agent connection, and prompts and signing during
// authentication, so it must last until the handshake ends; canceling it later
// never affects an established connection. A Prompter must honor its context.
// Nil identity and trust lists select standard defaults; non-nil empty lists do not.
// The returned configuration keeps a snapshot of host trust; build again after [TrustHost].
func Build(
	ctx context.Context,
	target *sshtarget.Target,
	prompter Prompter,
	options ...Option,
) (*ssh.ClientConfig, *Credentials, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if target == nil || target.Host == "" || target.User == "" {
		return nil, nil, errors.New("sshauth: a remote host and SSH user are required")
	}
	if len(target.User) > maxPromptText || strings.ContainsAny(target.User, "\x00\r\n") {
		return nil, nil, errors.New("sshauth: unsupported SSH username")
	}
	var settings buildOptions
	for _, option := range options {
		option(&settings)
	}
	trust, err := hostVerification(ctx, target, &settings)
	if err != nil {
		return nil, nil, err
	}
	memory, err := memorySigners(ctx, settings.signers)
	if err != nil {
		return nil, nil, err
	}
	budget := &promptBudget{prompter: prompter, remaining: maxPrompts, target: target.Label()}
	prompts := &promptSession{budget: budget, ctx: ctx}
	identities, err := loadIdentities(ctx, target.IdentityFiles)
	if err != nil {
		return nil, nil, err
	}
	defer clearIdentities(identities)
	certificates, err := loadCertificates(ctx, target.CertificateFiles, identities)
	if err != nil {
		return nil, nil, err
	}
	owned, agents, err := connectAgent(ctx, target, identities, certificates)
	if err != nil {
		return nil, nil, err
	}
	signers, err := authenticationSigners(ctx, &signerSources{
		memory: memory, identities: identities, certificates: certificates, agents: agents,
	}, target.IdentitiesOnly, prompts)
	if err != nil {
		return nil, nil, errors.Join(err, owned.Close())
	}
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, nil, errors.Join(cancelErr, owned.Close())
	}
	policy, err := newAlgorithmPolicy(target)
	if err != nil {
		return nil, nil, errors.Join(err, owned.Close())
	}
	signers, excluded := policy.signers(signers)
	client := &ssh.ClientConfig{
		User: target.User,
		HostKeyCallback: func(hostname string, remote net.Addr, public ssh.PublicKey) error {
			if policyErr := policy.hostKey(public); policyErr != nil {
				return policyErr
			}
			return trust.callback(hostname, remote, public)
		},
		HostKeyAlgorithms: trust.algorithms,
		Timeout:           sshTimeout,
		Auth:              authenticationMethods(signers, prompts),
	}
	if err = applyAlgorithmLists(client, target); err != nil {
		return nil, nil, errors.Join(err, owned.Close())
	}

	return client, &Credentials{
		agent: owned, ctx: ctx, budget: budget, signers: signers, certificates: certificates, excluded: excluded,
	}, nil
}

func hostVerification(ctx context.Context, target *sshtarget.Target, settings *buildOptions) (*hostTrust, error) {
	if settings.pinned && trustFilesDisabled(target.KnownHostsFiles) {
		return pinnedHostVerification(target, nil, settings.pins)
	}
	trust, err := buildHostVerification(ctx, target)
	if err != nil || !settings.pinned {
		return trust, err
	}
	return pinnedHostVerification(target, trust.database, settings.pins)
}

// trustFilesDisabled reports an explicit empty list or only "none" entries.
func trustFilesDisabled(files []string) bool {
	if files == nil {
		return false
	}
	for _, file := range files {
		if !strings.EqualFold(file, disabledOption) {
			return false
		}
	}
	return true
}

func memorySigners(ctx context.Context, signers []ssh.Signer) ([]ssh.Signer, error) {
	secured := make([]ssh.Signer, 0, len(signers))
	for _, signer := range signers {
		if signer == nil || signer.PublicKey() == nil {
			return nil, errors.New("sshauth: an in-memory SSH signer is missing")
		}
		if _, certified := signer.PublicKey().(*ssh.Certificate); certified {
			return nil, errors.New("sshauth: in-memory SSH signers must be plain keys; use CertificateFiles")
		}
		secure, err := secureSigner(ctx, signer)
		if err != nil {
			return nil, errors.New("sshauth: an in-memory SSH signer uses an unsupported or insecure key")
		}
		secured = append(secured, secure)
	}

	return secured, nil
}

func authenticationMethods(signers []ssh.Signer, prompts *promptSession) []ssh.AuthMethod {
	methods := make([]ssh.AuthMethod, 0, authMethodCount)
	if len(signers) != 0 {
		methods = append(methods, ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			if err := prompts.ctx.Err(); err != nil {
				return nil, err
			}
			return signers, nil
		}))
	}
	if prompts.budget.prompter != nil {
		methods = append(methods,
			ssh.RetryableAuthMethod(ssh.KeyboardInteractive(prompts.challenge()), maxAuthAttempts),
			ssh.RetryableAuthMethod(ssh.PasswordCallback(func() (string, error) {
				return prompts.ask(Prompt{
					Kind:    Password,
					Title:   "SSH password",
					Message: "Enter the password for this SSH connection.",
					Secret:  true,
				})
			}), maxAuthAttempts),
		)
	}

	return methods
}
