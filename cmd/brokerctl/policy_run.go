package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

// loadGrants reads a YAML or JSON collection grant and validates it.
func loadGrants(path string) (*pb.CollectionGrants, error) {
	data, err := readBounded(path, yamlload.MaxInputBytes)
	if err != nil {
		return nil, err
	}
	grants := &pb.CollectionGrants{}
	if _, err = yamlload.Unmarshal(path, data, grants); err != nil {
		return nil, fmt.Errorf("load collection grants: %w", err)
	}
	if err = policy.ValidateGrants(grants); err != nil {
		return nil, fmt.Errorf("load collection grants: %w", err)
	}
	return grants, nil
}

type runRecord struct {
	Probe  string          `json:"probe"`
	ID     string          `json:"id"`
	Record json.RawMessage `json:"record"`
}

// policyRun loads a policy into a local or remote broker started with a
// collection grant, lists every record type once, prints the decoded records
// as JSON lines and the limitations as diagnostics, then unloads it.
func policyRun(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("policy run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options cliOptions
	connectionFlags(flags, &options, "")
	files, err := parseInterleaved(flags, args)
	if err != nil {
		return fmt.Errorf("%w: %w", errPolicyArguments, err)
	}
	if len(files) != 1 {
		return fmt.Errorf("%w: usage: policy run FILE --collection-grants GRANTS [--host TARGET | --broker PATH]",
			errPolicyArguments)
	}
	compiled, positions, problems, err := loadPolicyPositions(files[0])
	if err != nil {
		return err
	}
	if len(problems) != 0 {
		return reportProblems(problems, diagnostics, errPolicyInvalid)
	}
	connection, err := connect(ctx, &options)
	if err != nil {
		return err
	}
	loaded, err := connection.LoadPolicy(ctx, compiled.Document())
	if refused, ok := errors.AsType[*client.PolicyError](err); ok {
		located := locateAll(positions, diagnosticsOf(refused.Diagnostics))
		return errors.Join(reportProblems(located, diagnostics, errPolicyRefused), closeConnection(connection))
	}
	if err != nil {
		return errors.Join(fmt.Errorf("load policy: %w", err), closeConnection(connection))
	}
	runErr := printWarnings(locateAll(positions, diagnosticsOf(loaded.Warnings)), diagnostics)
	if runErr == nil {
		runErr = printPolicyRecords(ctx, connection, loaded, out, diagnostics)
	}
	unloadErr := connection.UnloadPolicy(ctx, loaded.Handle)
	if unloadErr != nil {
		unloadErr = fmt.Errorf("unload policy: %w", unloadErr)
	}
	return errors.Join(runErr, unloadErr, closeConnection(connection))
}

func diagnosticsOf(wire []*pb.PolicyDiagnostic) policy.Diagnostics {
	diagnostics := make(policy.Diagnostics, 0, len(wire))
	for _, diagnostic := range wire {
		diagnostics = append(diagnostics, policy.Diagnostic{
			Pointer: diagnostic.GetPointer(), Code: diagnostic.GetCode(), Message: diagnostic.GetMessage(),
		})
	}
	return diagnostics
}

func closeConnection(connection *client.Client) error {
	if err := connection.Close(); err != nil {
		return fmt.Errorf("close broker connection: %w", err)
	}
	return nil
}

func printPolicyRecords(ctx context.Context, connection *client.Client, loaded *client.LoadedPolicy,
	out, diagnostics io.Writer,
) error {
	encoder := json.NewEncoder(out)
	for _, capability := range loaded.Probes {
		probe := capability.GetDescriptor_().GetId()
		request := &v1.Request{Probe: probe, Operation: v1.Operation_LIST, Limit: maxPageSize}
		for {
			batch, err := connection.Call(ctx, request)
			if err != nil {
				return fmt.Errorf("list %s: %w", probe, err)
			}
			if err = printPolicyBatch(loaded, probe, batch, encoder, diagnostics); err != nil {
				return err
			}
			if batch.GetNextCursor() == "" {
				break
			}
			request.Cursor = batch.GetNextCursor()
		}
	}
	return nil
}

// printPolicyBatch prints one page: limitations as escaped diagnostics and
// records as decoded JSON lines.
func printPolicyBatch(loaded *client.LoadedPolicy, probe string, batch *v1.Batch, encoder *json.Encoder,
	diagnostics io.Writer,
) error {
	for _, limitation := range batch.GetMetadata().GetLimitations() {
		if err := writeAll(diagnostics, []byte(yamlload.Printable(probe+": "+limitation)+"\n")); err != nil {
			return err
		}
	}
	for _, record := range batch.GetRecords() {
		message, err := loaded.Decode(probe, record)
		if err != nil {
			return err
		}
		encoded, err := protojson.Marshal(message)
		if err != nil {
			return fmt.Errorf("encode %s record: %w", probe, err)
		}
		if err = encoder.Encode(runRecord{Probe: probe, ID: record.GetId(), Record: encoded}); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}
	return nil
}
