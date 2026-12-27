package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const (
	processProbe       = "processes"
	socketProbe        = "network.sockets"
	defaultPageSize    = 256
	maxPageSize        = 4096
	requestIntegerBits = 32
	subcommandArgCount = 2
	minSampleInterval  = 250 * time.Millisecond
	maxSampleInterval  = time.Minute
)

type cliOptions struct {
	host                      string
	key                       string
	knownHosts                string
	artifacts                 string
	manifest                  string
	broker                    string
	filesystemRoots           []filesystem.RootGrant
	filesystemReadContent     []string
	filesystemObserveMetadata []string
	allowProcessInventory     bool
	allowDriveTopology        bool
	allowEnclosureQueries     bool
	collectionGrants          *policyv1alpha1.CollectionGrants
	local                     bool
	json                      bool
	duration                  time.Duration
	interval                  time.Duration
}

type invocation struct {
	options       cliOptions
	request       *v1.Request
	filesystem    *filesystemCommand
	driveTopology bool
}

type command struct {
	probe            string
	operation        v1.Operation
	target           string
	filesystemAction string
	inventorySection v1.ProcessInventorySection
	driveTopology    bool
}

type requestFlags struct {
	limit      uint32
	id         string
	fields     string
	source     string
	after      uint64
	instance   string
	generation string
	pid        uint32
	port       uint32
	protocol   string
	address    string
	state      string
	namespace  string
	watch      bool
	roots      []string
	depth      uint32
	maxGroups  uint32
}

func parseInvocation(args []string) (invocation, error) {
	selected, remaining, err := parseCommand(args)
	if err != nil {
		return invocation{}, err
	}

	var options cliOptions
	var selectors requestFlags
	flags := flag.NewFlagSet("brokerctl", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	connectionFlags(flags, &options, selected.target)
	var fsCommand filesystemCommand
	var processRef v1.ProcessRef
	filesystem := selected.operation == v1.Operation_OPERATION_FILESYSTEM
	inventory := selected.operation == v1.Operation_OPERATION_PROCESS_INVENTORY
	switch {
	case selected.driveTopology:
		driveTopologyFlags(flags, &options)
	case filesystem:
		fsCommand.action = selected.filesystemAction
		filesystemFlags(flags, &options, &fsCommand)
	case inventory:
		processInventoryFlags(flags, &options, &processRef)
	}
	if !filesystem && !inventory && !selected.driveTopology {
		outputFlags(flags, &options)
		queryFlags(flags, &selectors)
		if selected.probe == linuxcgroup.Probe {
			resourceGroupFlags(flags, &selectors)
		}
	}
	if parseErr := flags.Parse(remaining); parseErr != nil {
		return invocation{}, fmt.Errorf("parse flags: %w", parseErr)
	}
	if flags.NArg() != 0 {
		return invocation{}, fmt.Errorf("unexpected positional argument %q", flags.Arg(0))
	}
	if validationErr := validateOptions(&options, &selectors); validationErr != nil {
		return invocation{}, validationErr
	}
	if selected.operation == v1.Operation_OPERATION_FILESYSTEM {
		if validationErr := validateFilesystemCommand(&fsCommand, options.json); validationErr != nil {
			return invocation{}, validationErr
		}
		return invocation{options: options, filesystem: &fsCommand}, nil
	}
	if selected.driveTopology {
		request, requestErr := makeDriveTopologyRequest(&options)
		if requestErr != nil {
			return invocation{}, requestErr
		}
		return invocation{options: options, request: request, driveTopology: true}, nil
	}
	if selected.operation == v1.Operation_OPERATION_PROCESS_INVENTORY {
		request, makeProcessInventoryRequestErr := makeProcessInventoryRequest(selected, &options, &processRef)
		if makeProcessInventoryRequestErr != nil {
			return invocation{}, makeProcessInventoryRequestErr
		}
		return invocation{options: options, request: request}, nil
	}
	request, err := makeRequest(selected, &options, &selectors)
	if err != nil {
		return invocation{}, err
	}
	return invocation{options: options, request: request}, nil
}

func parseCommand(args []string) (command, []string, error) {
	if len(args) == 0 {
		return command{}, nil, errors.New("a command is required")
	}
	if isHelp(args[0]) {
		return command{}, nil, flag.ErrHelp
	}
	switch args[0] {
	case "capabilities", "diagnostics":
		return command{probe: args[0], operation: v1.Operation_LIST}, args[1:], nil
	case "connect":
		selected := command{probe: "capabilities", operation: v1.Operation_LIST}
		remaining := args[1:]
		if len(remaining) > 0 && !strings.HasPrefix(remaining[0], "-") {
			selected.target = remaining[0]
			remaining = remaining[1:]
		}
		return selected, remaining, nil
	case "processes", "network", "host", "services", "identity", "history", "trace", "filesystem", "cgroups":
		if len(args) < subcommandArgCount {
			return command{}, nil, fmt.Errorf("%s requires a subcommand", args[0])
		}
		if isHelp(args[1]) {
			return command{}, nil, flag.ErrHelp
		}
		selected, err := parseSubcommand(args[0], args[1])
		return selected, args[subcommandArgCount:], err
	default:
		return command{}, nil, fmt.Errorf("unknown command %q", args[0])
	}
}

func parseSubcommand(group, action string) (command, error) {
	selected := command{operation: v1.Operation_LIST}
	switch group + " " + action {
	case "processes list", "services list":
		selected.probe = group
	case "processes watch", "services watch":
		selected.probe = group
		selected.operation = v1.Operation_WATCH
	case "cgroups list":
		selected.probe = linuxcgroup.Probe
	case "cgroups watch":
		selected.probe = linuxcgroup.Probe
		selected.operation = v1.Operation_WATCH
	case "processes files", "processes connections", "processes threads":
		selected.operation = v1.Operation_OPERATION_PROCESS_INVENTORY
		selected.inventorySection = inventorySection(action)
	case "host drives":
		selected.probe, selected.driveTopology = driveTopologyProbe, true
	case "network sockets":
		selected.probe = socketProbe
	case "network watch":
		selected.probe = socketProbe
		selected.operation = v1.Operation_WATCH
	case "network interfaces", "network routes", "network neighbors",
		"host metrics", "host filesystems", "host disks", "host sensors", "host zfs",
		"identity users", "identity groups", "identity current":
		selected.probe = group + "." + action
	case "history query":
		selected.operation = v1.Operation_HISTORY
	case "trace process":
		selected.probe = "process.lifecycle"
		selected.operation = v1.Operation_WATCH
	case "trace network":
		selected.probe = "network.lifecycle"
		selected.operation = v1.Operation_WATCH
	case "filesystem roots", "filesystem stat", "filesystem list", "filesystem read":
		selected.probe = "filesystem"
		selected.operation = v1.Operation_OPERATION_FILESYSTEM
		selected.filesystemAction = action
	default:
		return command{}, fmt.Errorf("unknown %s subcommand %q", group, action)
	}
	return selected, nil
}

func isHelp(argument string) bool {
	return argument == "help" || argument == "--help" || argument == "-h"
}

func connectionFlags(flags *flag.FlagSet, options *cliOptions, target string) {
	flags.BoolVar(&options.local, "local", true, "Launch a local broker when --host is absent")
	flags.StringVar(&options.broker, "broker", "broker", "Local broker executable")
	flags.StringVar(&options.host, "host", target, "SSH user@host[:port]")
	flags.StringVar(&options.key, "key", "", "SSH private key file; otherwise use SSH agent")
	flags.StringVar(&options.knownHosts, "known-hosts", "", "Known-hosts file (default ~/.ssh/known_hosts)")
	flags.StringVar(&options.artifacts, "artifacts", "dist", "Broker artifact directory")
	flags.StringVar(&options.manifest, "manifest", "dist/manifest.json", "Artifact manifest")
	filesystemGrantFlags(flags, options)
	flags.Func("collection-grants", "YAML file of local sources collection policies may read (none by default)",
		func(path string) error {
			grants, err := loadGrants(path)
			if err != nil {
				return err
			}
			options.collectionGrants = grants
			return nil
		})
}

func outputFlags(flags *flag.FlagSet, options *cliOptions) {
	flags.BoolVar(&options.json, "json", false, "Emit newline-delimited Protobuf JSON batches")
	flags.DurationVar(&options.interval, "interval", time.Second, "Sampling interval, minimum 250ms")
	flags.DurationVar(&options.duration, "duration", 0, "Bound total operation duration")
}

func queryFlags(flags *flag.FlagSet, selectors *requestFlags) {
	uint32Flag(flags, &selectors.limit, "limit", defaultPageSize, "Page size, maximum 4096")
	flags.StringVar(&selectors.id, "id", "", "Stable resource ID for Get")
	flags.StringVar(&selectors.fields, "fields", "", "Explicit comma-separated enrichment fields")
	flags.StringVar(&selectors.source, "source", processProbe, "History probe ID")
	flags.Uint64Var(&selectors.after, "after", 0, "Resume after sequence")
	flags.StringVar(&selectors.instance, "instance", "", "Broker instance ID for history/resume")
	flags.StringVar(&selectors.generation, "generation", "", "Source generation ID for history/resume")
	uint32Flag(flags, &selectors.pid, "pid", 0, "PID filter")
	uint32Flag(flags, &selectors.port, "port", 0, "Local or remote port filter")
	flags.StringVar(&selectors.protocol, "protocol", "", "Protocol filter")
	flags.StringVar(&selectors.address, "address", "", "Address filter")
	flags.StringVar(&selectors.state, "state", "", "Native state filter")
	flags.StringVar(&selectors.namespace, "namespace", "", "Namespace filter (current namespace only)")
	flags.BoolVar(&selectors.watch, "watch", false, "Watch this probe rather than list")
}

func uint32Flag(flags *flag.FlagSet, destination *uint32, name string, defaultValue uint32, description string) {
	*destination = defaultValue
	flags.Func(name, description, func(text string) error {
		parsed, err := strconv.ParseUint(text, 0, requestIntegerBits)
		if err != nil {
			return fmt.Errorf("parse unsigned 32-bit integer: %w", err)
		}
		*destination = uint32(parsed)
		return nil
	})
}

func validateOptions(options *cliOptions, selectors *requestFlags) error {
	if options.host == "" && !options.local {
		return errors.New("provide --host or --local")
	}
	if selectors.limit > maxPageSize {
		return fmt.Errorf("--limit must be at most %d", maxPageSize)
	}
	if selectors.port > math.MaxUint16 {
		return errors.New("--port must be at most 65535")
	}
	if options.duration < 0 {
		return errors.New("--duration must not be negative")
	}
	return validateFilesystemGrants(options)
}

func makeRequest(selected command, options *cliOptions, selectors *requestFlags) (*v1.Request, error) {
	intervalMillis, err := intervalMilliseconds(options.interval)
	if err != nil {
		return nil, err
	}
	if selected.operation == v1.Operation_HISTORY {
		selected.probe = selectors.source
	}
	if selectors.watch {
		selected.operation = v1.Operation_WATCH
	}
	if selectors.id != "" {
		if selected.operation != v1.Operation_LIST {
			return nil, errors.New("--id only applies to list/get")
		}
		selected.operation = v1.Operation_GET
	}
	request := &v1.Request{
		Probe:            selected.probe,
		Operation:        selected.operation,
		Limit:            selectors.limit,
		Id:               selectors.id,
		IntervalMs:       intervalMillis,
		AfterSequence:    selectors.after,
		InstanceId:       selectors.instance,
		SourceGeneration: selectors.generation,
		Filter:           makeFilter(selectors),
	}
	if selectors.fields != "" {
		request.Fields = strings.Split(selectors.fields, ",")
	}
	return request, nil
}

func intervalMilliseconds(interval time.Duration) (uint32, error) {
	milliseconds := interval / time.Millisecond
	if milliseconds < 0 || milliseconds > math.MaxUint32 {
		return 0, errors.New("sampling interval exceeds the protocol range")
	}
	if interval < minSampleInterval || interval > maxSampleInterval {
		return 0, fmt.Errorf("--interval must be between %s and %s", minSampleInterval, maxSampleInterval)
	}
	return uint32(milliseconds), nil
}

func makeFilter(selectors *requestFlags) *v1.Filter {
	groups := resourceGroupSelection(selectors)
	if selectors.pid == 0 && selectors.port == 0 && selectors.protocol == "" &&
		selectors.address == "" && selectors.state == "" && selectors.namespace == "" && groups == nil {
		return nil
	}
	return &v1.Filter{
		Pid:            selectors.pid,
		Port:           selectors.port,
		Protocol:       selectors.protocol,
		Address:        selectors.address,
		State:          selectors.state,
		Namespace:      selectors.namespace,
		ResourceGroups: groups,
	}
}

func usage(w io.Writer) error {
	_, err := fmt.Fprintln(w, `Usage: brokerctl COMMAND [flags]
  processes list|watch
  processes files|connections|threads --allow-process-inventory
    --host-id ID --boot-id ID --namespace NAMESPACE --pid PID --start-token TOKEN
    Reads one verified native process lifetime. Emits one bounded JSON batch.
  network sockets|watch|interfaces|routes|neighbors
  host metrics|filesystems|disks|sensors|zfs
  host drives --allow-drive-topology [--allow-enclosure-queries]
    Reads block topology, drive identities, enclosures and slots; serials and WWNs are sensitive.
  filesystem roots|stat|list|read
  capabilities | diagnostics
  services list|watch
  identity users|groups|current
  cgroups list|watch --root PATH [--root PATH] --depth N --max-groups N
    --fields cpu,memory,memory.stat,memory.events,swap,pids,io,pressure
    Reads Linux cgroup v2 groups below roots relative to /sys/fs/cgroup.
  history query --source PROBE --instance ID --generation GENERATION --after N
  trace process|network
  connect [user@host:port]
  policy validate [--format text|json] FILE...
  policy test FILE --fixtures DIR [--golden FILE [--update]] [--grant-sensitive]
  policy schema
    Offline collection policy tools; see docs/collection-policies.md.
  policy run FILE --collection-grants GRANTS.yaml [--host TARGET]
    Loads a policy into a broker started with the grant, lists each record
    type once as JSON lines, then unloads it.
Common flags: --local --broker PATH --host TARGET --key PATH --known-hosts PATH
              --artifacts DIR --manifest PATH --json --watch --interval 1s --duration 5s
              --limit 256 --id ID --fields executable,read_bytes --source PROBE
              --after N --instance ID --generation GENERATION --pid PID --port PORT
              --protocol PROTOCOL --address ADDRESS --state STATE --namespace NAMESPACE
Startup grants: --fs-root ID=PATH (repeatable) --fs-read-content ID (repeatable)
                --fs-observe-metadata ID (repeatable; independent of content reads)
                No implicit filesystem roots; --root does not grant access.
                --collection-grants FILE: sources collection policies may read
                (YAML or JSON CollectionGrants; none by default).
Filesystem flags: --root ID --path RELATIVE/UNICODE --components-json '["BASE64"]'
                  --limit 128 --metadata (list); --offset 0 --length 4096 --raw (read)
                  --json --duration 5s (all); no telemetry/watch/resume selectors.
                  Lists stream live native-order pages, not a directory snapshot.
                  Names and content are escaped by default; --raw emits exact bytes.`)
	if err != nil {
		return fmt.Errorf("write usage: %w", err)
	}
	return nil
}
