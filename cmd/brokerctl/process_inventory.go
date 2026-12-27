package main

import (
	"errors"
	"flag"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

func inventorySection(action string) v1.ProcessInventorySection {
	switch action {
	case "files":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	case "connections":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
	case "threads":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	default:
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED
	}
}

func processInventoryFlags(flags *flag.FlagSet, options *cliOptions, ref *v1.ProcessRef) {
	flags.BoolVar(
		&options.allowProcessInventory,
		"allow-process-inventory",
		false,
		"Explicitly authorize selected process inventory on the target",
	)
	flags.StringVar(&ref.HostId, "host-id", "", "Observed target host ID")
	flags.StringVar(&ref.BootId, "boot-id", "", "Observed target boot ID")
	flags.StringVar(&ref.Namespace, "namespace", "", "Observed target PID namespace")
	uint32Flag(flags, &ref.Pid, "pid", 0, "Observed PID")
	flags.Uint64Var(&ref.StartToken, "start-token", 0, "Observed native process creation token")
	flags.BoolVar(&options.json, "json", true, "Emit a Protobuf JSON batch")
	flags.DurationVar(&options.duration, "duration", 0, "Bound total operation duration")
}

func makeProcessInventoryRequest(selected command, options *cliOptions, ref *v1.ProcessRef) (*v1.Request, error) {
	if !options.allowProcessInventory {
		return nil, errors.New("selected process inventory requires --allow-process-inventory")
	}
	if !processinventory.ValidRef(ref) {
		return nil, errors.New(
			"selected process inventory requires --host-id, --boot-id, --namespace, --pid and --start-token",
		)
	}
	if !options.json {
		return nil, errors.New("selected process inventory requires JSON output")
	}
	return &v1.Request{
		Probe: processinventory.Probe, Operation: selected.operation,
		ProcessInventory: &v1.ProcessInventoryRequest{Ref: ref, Section: selected.inventorySection},
	}, nil
}
