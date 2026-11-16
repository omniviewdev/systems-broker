package packageowner

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	transportInspectMaxBytes = 64 << 10
	ownerServeCommand        = "serve"
)

// Run handles only explicit owner subcommands. Worker lifetime does not inherit
// ctx: inherited private descriptors and durable admission authorize that mode.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if ctx == nil || stdout == nil || stderr == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "package owner requires a context and output streams")
	}
	if len(args) == 0 {
		writeOwnerUsage(stderr)
		return extension.Status(v1.Code_INVALID_ARGUMENT, "package owner subcommand is required")
	}
	var err error
	switch args[0] {
	case "-h", "--help":
		writeOwnerUsage(stdout)
		return nil
	case ownerServeCommand:
		var options Options
		options, err = parseOwnerOptions(ownerServeCommand, args[1:], stderr)
		if err == nil {
			err = Serve(ctx, options)
		}
	case "inspect":
		var options Options
		options, err = parseOwnerOptions("inspect", args[1:], stderr)
		if err == nil {
			err = runOwnerInspect(ctx, options, stdout)
		}
	case "worker":
		var state, job string
		state, job, err = parseWorkerOptions(args[1:], stderr)
		if err == nil {
			err = runWorker(state, job)
		}
	default:
		writeOwnerUsage(stderr)
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"unknown package owner subcommand; use serve, inspect, or worker",
		)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func writeOwnerUsage(output io.Writer) {
	_, _ = io.WriteString(output, `Usage: broker package-owner <serve|inspect|worker> [flags]

serve    Run an explicit foreground owner on a private Unix socket.
inspect  Fingerprint native code and configuration without executing Homebrew.
worker   Internal typed, durably admitted worker; requires inherited private descriptors.

No command installs, starts, daemonizes, or restarts an owner implicitly.
Stopping serve stops admission and observations, not admitted native workers.
Workers deliberately survive listener, Broker, and client disconnects.
Unknown native control profiles remain inspection-only even with a matching digest.
A code digest pins identity; it is not protocol support or execution authority.
Git trust defaults to strict-v1; --git-trust-policy is operator policy, never request input.
Use a private existing 0700 parent for --state-dir and a short --socket path.
Keep the socket and its private parent outside the durable state store.
Use a subcommand with --help for its explicit flags.
`)
}

func parseOwnerOptions(command string, args []string, stderr io.Writer) (Options, error) {
	var options Options
	var prefixes ownerPrefixFlags
	var queries, upgrades bool
	var gitTrustPolicy string
	flags := flag.NewFlagSet("package-owner "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(
		&options.StateDirectory,
		"state-dir",
		"",
		"Explicit absolute owner state directory; parent must already be private 0700",
	)
	flags.Var(&prefixes, "homebrew-prefix", "Explicit canonical Homebrew prefix; repeat for each enrolled prefix")
	flags.Var(
		ownerDigestFlag{prefixes: &prefixes},
		"expected-code-digest",
		"Expected lowercase SHA-256 identity for the preceding --homebrew-prefix; does not authorize unreviewed control protocols",
	)
	flags.StringVar(
		&gitTrustPolicy,
		"git-trust-policy",
		string(homebrewexec.GitTrustStrict),
		"Native Git ancestor authority for every prefix: strict-v1 or explicit darwin-admin-git-v1; do not opt in if macOS administrators are adversarial",
	)
	if command == ownerServeCommand {
		flags.StringVar(
			&options.SocketPath,
			"socket",
			"",
			"Explicit absolute Unix socket outside the state store, in a private 0700 directory; leave room for worker sockets",
		)
		flags.BoolVar(
			&queries,
			"allow-queries",
			false,
			"Explicitly grant bounded native Homebrew queries to each prefix",
		)
		flags.BoolVar(
			&upgrades,
			"allow-formula-upgrades",
			false,
			"Explicitly grant selected formula upgrades under the disclosed native effect envelope; requires --allow-queries",
		)
	}
	flags.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage: broker package-owner %s [flags]\n", command)
		flags.PrintDefaults()
		if command == ownerServeCommand {
			_, _ = io.WriteString(
				stderr,
				"Foreground owner only. Admitted typed workers survive listener and client shutdown.\n",
			)
		} else {
			_, _ = io.WriteString(
				stderr,
				"Native code fingerprint only; no Homebrew process, prefix enrollment, or execution grant.\n",
			)
		}
		_, _ = io.WriteString(
			stderr,
			"Unknown native control profiles remain inspection-only even with a matching digest.\nA code digest pins identity; it is not protocol support or execution authority.\n",
		)
	}
	if err := flags.Parse(args); err != nil {
		return Options{}, err
	}
	if flags.NArg() != 0 {
		return Options{}, extension.Status(v1.Code_INVALID_ARGUMENT, "unexpected package owner positional argument")
	}
	policy := homebrewexec.GitTrustPolicy(gitTrustPolicy)
	if policy != homebrewexec.GitTrustStrict && policy != homebrewexec.GitTrustDarwinAdmin {
		return Options{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"--git-trust-policy must be strict-v1 or darwin-admin-git-v1",
		)
	}
	options.Prefixes = prefixes.values
	if err := validateOwnerCLIOptions(command, &options, queries); err != nil {
		return Options{}, err
	}
	for index := range options.Prefixes {
		options.Prefixes[index].AllowQueries = queries
		options.Prefixes[index].AllowFormulaUpgrades = upgrades
		options.Prefixes[index].GitTrustPolicy = policy
	}
	return options, nil
}

func validateOwnerCLIOptions(command string, options *Options, queries bool) error {
	if err := validateTransportPath(options.StateDirectory); err != nil {
		return fmt.Errorf("--state-dir: %w", err)
	}
	if len(options.Prefixes) == 0 {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"at least one explicit --homebrew-prefix is required",
		)
	}
	if command == ownerServeCommand {
		if err := validateTransportPath(options.SocketPath); err != nil {
			return fmt.Errorf("--socket: %w", err)
		}
		if !queries {
			return extension.Status(
				v1.Code_POLICY_DENIED,
				"serve requires an explicit --allow-queries grant; formula upgrades are separately opt-in",
			)
		}
	}
	return nil
}

type ownerPrefixFlags struct{ values []homebrewexec.Config }

func (prefixes *ownerPrefixFlags) String() string { return "" }

func (prefixes *ownerPrefixFlags) Set(prefix string) error {
	if len(prefixes.values) >= transportMaxPrefixes {
		return errors.New("at most 16 explicit Homebrew prefixes are supported")
	}
	if err := validateTransportPath(prefix); err != nil {
		return err
	}
	for _, config := range prefixes.values {
		if config.Prefix == prefix {
			return errors.New("homebrew prefix is repeated")
		}
	}
	prefixes.values = append(prefixes.values, homebrewexec.Config{Prefix: prefix})
	return nil
}

type ownerDigestFlag struct{ prefixes *ownerPrefixFlags }

func (ownerDigestFlag) String() string { return "" }

func (digest ownerDigestFlag) Set(value string) error {
	if !validTransportCodeDigest(value) {
		return errors.New("expected code digest must be a lowercase SHA-256")
	}
	if len(digest.prefixes.values) == 0 {
		return errors.New("--expected-code-digest must follow its --homebrew-prefix")
	}
	config := &digest.prefixes.values[len(digest.prefixes.values)-1]
	if config.ExpectedCodeDigest != "" {
		return errors.New("expected code digest is repeated for one Homebrew prefix")
	}
	config.ExpectedCodeDigest = value
	return nil
}

func parseWorkerOptions(args []string, stderr io.Writer) (string, string, error) {
	var state, job string
	flags := flag.NewFlagSet("package-owner worker", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&state, "state-dir", "", "Existing explicit absolute owner state directory")
	flags.StringVar(&job, "job", "", "Opaque durably admitted job ID; inherited private descriptors are also required")
	if err := flags.Parse(args); err != nil {
		return "", "", err
	}
	if flags.NArg() != 0 {
		return "", "", extension.Status(v1.Code_INVALID_ARGUMENT, "unexpected package owner worker positional argument")
	}
	if err := validateTransportPath(state); err != nil {
		return "", "", fmt.Errorf("--state-dir: %w", err)
	}
	if job == "" || len(job) > 128 || strings.ContainsAny(job, "/\\\x00\r\n") {
		return "", "", extension.Status(v1.Code_INVALID_ARGUMENT, "worker requires one bounded opaque --job ID")
	}
	return state, job, nil
}

type ownerInspection struct {
	ContractVersion uint32                    `json:"contract_version"`
	Prefixes        []ownerInspectionIdentity `json:"prefixes"`
}

type ownerInspectionIdentity struct {
	ProviderID        string                      `json:"ProviderID"`
	Prefix            string                      `json:"Prefix"`
	Repository        string                      `json:"Repository"`
	Executable        string                      `json:"Executable"`
	UserConfigHome    string                      `json:"UserConfigHome"`
	Profile           string                      `json:"Profile"`
	CodeDigest        string                      `json:"CodeDigest"`
	ReviewDigest      string                      `json:"ReviewDigest"`
	ConfigDigest      string                      `json:"ConfigDigest"`
	Release           string                      `json:"Release"`
	CredentialsKnown  bool                        `json:"CredentialsKnown"`
	ControlsReviewed  bool                        `json:"ControlsReviewed"`
	RequiresModernGit bool                        `json:"RequiresModernGit"`
	GitValidated      bool                        `json:"GitValidated"`
	GitTrustPolicy    homebrewexec.GitTrustPolicy `json:"GitTrustPolicy"`
	UID               uint32                      `json:"UID"`
	GID               uint32                      `json:"GID"`
	PrefixObject      ownerInspectionFileIdentity `json:"PrefixObject"`
	RepositoryObject  ownerInspectionFileIdentity `json:"RepositoryObject"`
	ExecutableObject  ownerInspectionFileIdentity `json:"ExecutableObject"`
	ManifestEntries   uint32                      `json:"ManifestEntries"`
	ManifestBytes     uint64                      `json:"ManifestBytes"`
}

type ownerInspectionFileIdentity struct {
	Known        bool   `json:"Known"`
	Device       uint64 `json:"Device"`
	Inode        uint64 `json:"Inode"`
	Generation   uint32 `json:"Generation"`
	UID          uint32 `json:"UID"`
	GID          uint32 `json:"GID"`
	Mode         uint32 `json:"Mode"`
	Flags        uint32 `json:"Flags"`
	BirthSeconds int64  `json:"BirthSeconds"`
	BirthNanos   int64  `json:"BirthNanos"`
}

func projectOwnerInspection(identity *homebrewexec.Identity) ownerInspectionIdentity {
	return ownerInspectionIdentity{
		ProviderID:        identity.ProviderID,
		Prefix:            identity.Prefix,
		Repository:        identity.Repository,
		Executable:        identity.Executable,
		UserConfigHome:    identity.UserConfigHome,
		Profile:           identity.Profile,
		CodeDigest:        identity.CodeDigest,
		ReviewDigest:      identity.ReviewDigest,
		ConfigDigest:      identity.ConfigDigest,
		Release:           identity.Release,
		CredentialsKnown:  identity.CredentialsKnown,
		ControlsReviewed:  identity.ControlsReviewed,
		RequiresModernGit: identity.RequiresModernGit,
		GitValidated:      identity.Git.Known,
		GitTrustPolicy:    identity.Git.TrustPolicy,
		UID:               identity.UID,
		GID:               identity.GID,
		PrefixObject:      projectOwnerInspectionFile(&identity.PrefixObject),
		RepositoryObject:  projectOwnerInspectionFile(&identity.RepositoryObject),
		ExecutableObject:  projectOwnerInspectionFile(&identity.ExecutableObject),
		ManifestEntries:   identity.ManifestEntries,
		ManifestBytes:     identity.ManifestBytes,
	}
}

func projectOwnerInspectionFile(identity *homebrewexec.FileIdentity) ownerInspectionFileIdentity {
	return ownerInspectionFileIdentity{
		Known: identity.Known, Device: identity.Device, Inode: identity.Inode, Generation: identity.Generation,
		UID: identity.UID, GID: identity.GID, Mode: identity.Mode, Flags: identity.Flags,
		BirthSeconds: identity.BirthSeconds, BirthNanos: identity.BirthNanos,
	}
}

func runOwnerInspect(ctx context.Context, options Options, stdout io.Writer) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	options, err = prepareOwnerOptions(options, true)
	if err != nil {
		return err
	}
	// A store epoch keeps inspection-created native directories from producing
	// an ambiguous, partially initialized namespace for a later explicit serve.
	state, err := openStore(options.StateDirectory, true)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	if err = createOwnerNativeDirectories(options); err != nil {
		return err
	}
	result := ownerInspection{ContractVersion: 1, Prefixes: make([]ownerInspectionIdentity, len(options.Prefixes))}
	for index := range options.Prefixes {
		identity, inspectErr := homebrewexec.Inspect(ctx, &options.Prefixes[index])
		if inspectErr != nil {
			return inspectErr
		}
		result.Prefixes[index] = projectOwnerInspection(&identity)
	}
	payload, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if len(payload)+1 > transportInspectMaxBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native inspection exceeds 65536 output bytes")
	}
	payload = append(payload, '\n')
	var written int
	written, err = stdout.Write(payload)
	if err == nil && written != len(payload) {
		return io.ErrShortWrite
	}
	return err
}
