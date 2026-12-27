// Command broker serves the native systems API over stdio or runs an explicit package owner.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/internal/packageowner"
	"github.com/omniviewdev/systems-broker/internal/platform/host"
	"github.com/omniviewdev/systems-broker/internal/platform/identity"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxsensors"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxzfs"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
	"github.com/omniviewdev/systems-broker/internal/platform/tracing"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	collectionpolicy "github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	defaultSessionLifetime = 24 * time.Hour
	maxSessionLifetime     = 7 * 24 * time.Hour
)

type brokerOptions struct {
	allowProcessControl   bool
	allowProcessDetail    bool
	allowProcessInventory bool
	allowProcessIcons     bool
	allowServiceProcesses bool
	allowLogs             bool
	allowDeviceDetails    bool
	allowDriveTopology    bool
	allowEnclosureQuery   bool
	tracingEnabled        bool
	lifetime              time.Duration
	filesystemRoots       []filesystem.RootGrant
	serviceGrants         []servicecontrol.Grant
	packageManagement     packagecontrol.Policy
	collectionGrants      *policyv1alpha1.CollectionGrants
}

type stdio struct{}

func (stdio) Read(data []byte) (int, error) {
	return os.Stdin.Read(data)
}

func (stdio) Write(data []byte) (int, error) {
	return os.Stdout.Write(data)
}

func (stdio) Close() error {
	return errors.Join(os.Stdin.Close(), os.Stdout.Close())
}

func main() {
	if err := run(); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, "broker:", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runCommand(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

func runCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) != 0 && args[0] == "package-owner" {
		return packageowner.Run(ctx, args[1:], stdout, stderr)
	}
	options, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, options.lifetime)
	defer cancel()
	return serve(ctx, &options)
}

func parseOptions(args []string, diagnostics io.Writer) (brokerOptions, error) {
	var options brokerOptions
	flags := flag.NewFlagSet("broker", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	useStdio := flags.Bool("stdio", true, "Serve binary protocol over stdin/stdout (only transport)")
	flags.BoolVar(&options.allowProcessControl, "allow-process-control", false,
		"Explicitly authorize typed process signals as the current OS identity")
	flags.BoolVar(&options.allowProcessDetail, "allow-process-detail", false,
		"Explicitly authorize reads for individual verified Darwin process lifetimes")
	flags.BoolVar(&options.allowProcessInventory, "allow-process-inventory", false,
		"Explicitly authorize selected native files, connections and threads for verified Darwin process lifetimes")
	flags.BoolVar(&options.allowProcessIcons, "allow-process-icons", false,
		"Explicitly authorize source-native application icons for observed Darwin processes")
	flags.BoolVar(&options.allowServiceProcesses, "allow-service-processes", false,
		"Explicitly authorize native process membership for one selected service per request")
	flags.BoolVar(
		&options.allowLogs,
		"allow-logs",
		false,
		"Explicitly authorize native log discovery, bounded history, and live message content as the current OS identity; messages may contain secrets",
	)
	flags.BoolVar(&options.allowDeviceDetails, "allow-device-details", false,
		"Explicitly authorize bounded native device details, including verified local mount points")
	flags.BoolVar(
		&options.allowDriveTopology,
		"allow-drive-topology",
		false,
		"Explicitly authorize block topology, drive serial numbers and WWNs, and enclosure slots from sysfs; sends no command to any device",
	)
	flags.BoolVar(
		&options.allowEnclosureQuery,
		"allow-enclosure-queries",
		false,
		"Explicitly authorize SES RECEIVE DIAGNOSTIC commands to enclosure processors (requires --allow-drive-topology). "+
			"RISK: some enclosure modules (NetApp IOM3/IOM6/IOM12, refused even with this grant) are reported to stall "+
			"on these commands and reset, dropping disks; a busy processor is retried by the kernel for up to 30 seconds",
	)
	flags.BoolVar(&options.tracingEnabled, "enable-tracing", false,
		"Explicitly activate optional native tracing; never elevate privileges")
	flags.DurationVar(&options.lifetime, "max-lifetime", defaultSessionLifetime, "Maximum session lifetime")
	filesystemPolicy := flags.String(
		"filesystem-policy",
		"",
		"Explicit bounded encoded filesystem read and metadata-observation policy (disabled by default)",
	)
	servicePolicy := flags.String(
		"service-control-policy",
		"",
		"Explicit bounded encoded native service control policy (disabled by default)",
	)
	packagePolicy := flags.String(
		"package-policy",
		"",
		"Explicit bounded encoded package-management policy (disabled by default; never starts an owner)",
	)
	collectionGrants := flags.String(
		"collection-grants",
		"",
		"Explicit bounded encoded grant of local sources that session collection policies may read (none by default)",
	)
	if err := flags.Parse(args); err != nil {
		return brokerOptions{}, fmt.Errorf("parse broker flags: %w", err)
	}
	if flags.NArg() != 0 {
		return brokerOptions{}, fmt.Errorf("unexpected positional argument %q", flags.Arg(0))
	}
	if !*useStdio {
		return brokerOptions{}, errors.New("stdio is the only supported transport")
	}
	if options.allowEnclosureQuery && !options.allowDriveTopology {
		return brokerOptions{}, errors.New("--allow-enclosure-queries requires --allow-drive-topology")
	}
	if options.lifetime <= 0 || options.lifetime > maxSessionLifetime {
		return brokerOptions{}, fmt.Errorf("max-lifetime must be positive and at most %s", maxSessionLifetime)
	}
	roots, err := filesystem.DecodePolicy(*filesystemPolicy)
	if err != nil {
		return brokerOptions{}, fmt.Errorf("parse filesystem root policy: %w", err)
	}
	options.filesystemRoots = roots
	grants, err := servicecontrol.DecodePolicy(*servicePolicy)
	if err != nil {
		return brokerOptions{}, fmt.Errorf("parse service control policy: %w", err)
	}
	options.serviceGrants = grants
	policy, err := packagecontrol.DecodePolicy(*packagePolicy)
	if err != nil {
		return brokerOptions{}, fmt.Errorf("parse package management policy: %w", err)
	}
	options.packageManagement = policy
	options.collectionGrants, err = collectionpolicy.DecodeGrants(*collectionGrants)
	if err != nil {
		// The client validated the grant with the same rules; do not echo it.
		return brokerOptions{}, errors.New("parse collection grants: invalid or unsupported grant")
	}
	return options, nil
}

func serve(ctx context.Context, options *brokerOptions) error {
	probes := nativeProbes(options.tracingEnabled)
	if options.allowDeviceDetails {
		probes = appendDeviceDetails(probes)
	}
	if options.allowDriveTopology {
		probes = appendDriveTopology(probes, options.allowEnclosureQuery)
	}
	engine, err := brokerruntime.New(ctx, &brokerruntime.Options{
		AllowProcessControl:   options.allowProcessControl,
		AllowProcessDetail:    options.allowProcessDetail,
		AllowProcessInventory: options.allowProcessInventory,
		AllowProcessIcons:     options.allowProcessIcons,
		AllowServiceProcesses: options.allowServiceProcesses,
		AllowLogs:             options.allowLogs,
		FilesystemRoots:       options.filesystemRoots,
		ServiceGrants:         options.serviceGrants,
		PackageManagement:     options.packageManagement,
		CollectionGrants:      options.collectionGrants,
	}, probes...)
	if err != nil {
		return fmt.Errorf("initialize native runtime: %w", err)
	}
	serveErr := protocol.Serve(ctx, stdio{}, protocol.Options{InstanceID: engine.InstanceID()}, engine.Handle)
	closeErr := engine.Close()
	if errors.Is(serveErr, io.EOF) || errors.Is(serveErr, context.Canceled) ||
		errors.Is(serveErr, context.DeadlineExceeded) {
		serveErr = nil
	}
	if serveErr != nil {
		serveErr = fmt.Errorf("serve stdio protocol: %w", serveErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close native runtime: %w", closeErr)
	}
	return errors.Join(serveErr, closeErr)
}

func nativeProbes(tracingEnabled bool) []extension.Probe {
	var probes []extension.Probe
	if runtime.GOOS == "linux" {
		probes = append(probes, linuxprocess.New())
		probes = append(probes, linuxnetwork.New()...)
	} else {
		probes = append(probes, portable.Processes())
		probes = append(probes, portable.Network()...)
	}
	probes = append(probes, host.New()...)
	probes = append(probes, linuxcgroup.New(), linuxzfs.New(), linuxsensors.New())
	probes = append(probes, identity.New()...)
	inventory := packages.New(packages.Options{})
	probes = append(
		probes,
		services.New(),
		services.NewUnitInventory(),
		inventory,
		packages.NewProviderProbe(inventory),
	)
	return append(probes, tracing.New(tracingEnabled)...)
}
