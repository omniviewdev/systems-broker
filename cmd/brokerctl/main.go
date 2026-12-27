// Command brokerctl exercises the same SDK used by embedding applications.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, "brokerctl:", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}

func run(args []string, out, diagnostics io.Writer) error {
	if len(args) != 0 && args[0] == "policy" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runPolicy(ctx, args[1:], out, diagnostics)
	}
	invocation, err := parseInvocation(args)
	if errors.Is(err, flag.ErrHelp) {
		return usage(out)
	}
	if err != nil {
		return errors.Join(err, usage(diagnostics))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if invocation.options.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, invocation.options.duration)
		defer cancel()
	}
	return execute(ctx, &invocation, out)
}

func execute(ctx context.Context, invocation *invocation, out io.Writer) error {
	connection, err := connect(ctx, &invocation.options)
	if err != nil {
		return err
	}

	var operationErr error
	operation := invocation.request.GetOperation()
	switch {
	case invocation.filesystem != nil:
		operationErr = consumeFilesystem(ctx, connection, invocation, out)
	case invocation.driveTopology:
		topology, topologyErr := connection.DriveTopology(ctx)
		if topologyErr != nil {
			operationErr = fmt.Errorf("read drive topology: %w", topologyErr)
		} else {
			if !invocation.options.json {
				sortDriveTopology(topology.Batch)
			}
			operationErr = printBatch(out, topology.Batch, invocation.options.json)
		}
	case operation == v1.Operation_OPERATION_PROCESS_INVENTORY:
		batch, processInventoryErr := connection.ProcessInventory(
			ctx,
			invocation.request.GetProcessInventory().GetRef(),
			invocation.request.GetProcessInventory().GetSection(),
		)
		if processInventoryErr != nil {
			operationErr = fmt.Errorf("read process inventory: %w", processInventoryErr)
		} else {
			operationErr = printBatch(out, batch, true)
		}
	case operation == v1.Operation_WATCH || operation == v1.Operation_HISTORY:
		operationErr = consumeSubscription(ctx, connection, invocation, out)
	default:
		operationErr = consumePages(ctx, connection, invocation, out)
	}
	closeErr := connection.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close broker connection: %w", closeErr)
	}
	return errors.Join(operationErr, closeErr)
}

func connect(ctx context.Context, options *cliOptions) (*client.Client, error) {
	if options.host != "" {
		return remote(ctx, options)
	}
	connection, err := client.Local(ctx, options.broker, &client.LocalOptions{
		FilesystemRoots:       options.filesystemRoots,
		AllowProcessInventory: options.allowProcessInventory,
		AllowDriveTopology:    options.allowDriveTopology,
		AllowEnclosureQueries: options.allowEnclosureQueries,
		CollectionGrants:      options.collectionGrants,
	})
	if err != nil {
		return nil, fmt.Errorf("start local broker: %w", err)
	}
	return connection, nil
}

func consumePages(ctx context.Context, connection *client.Client, invocation *invocation, out io.Writer) error {
	request := invocation.request
	for {
		batch, err := connection.Call(ctx, request)
		if err != nil {
			return fmt.Errorf("query %s: %w", request.GetProbe(), err)
		}
		if printErr := printBatch(out, batch, invocation.options.json); printErr != nil {
			return printErr
		}
		if batch.GetNextCursor() == "" {
			return nil
		}
		request.Cursor = batch.GetNextCursor()
	}
}

func consumeSubscription(ctx context.Context, connection *client.Client, invocation *invocation, out io.Writer) error {
	subscription, err := connection.Watch(ctx, invocation.request)
	if err != nil {
		return fmt.Errorf("subscribe to %s: %w", invocation.request.GetProbe(), err)
	}

	receiveErr := receiveBatches(ctx, subscription, out, invocation.options.json)
	closeErr := subscription.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close subscription: %w", closeErr)
	}
	return errors.Join(receiveErr, closeErr)
}

func receiveBatches(ctx context.Context, subscription *client.Subscription, out io.Writer, jsonOutput bool) error {
	for {
		batch, err := subscription.Recv(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return nil
			}
			return fmt.Errorf("receive batch: %w", err)
		}
		if printErr := printBatch(out, batch, jsonOutput); printErr != nil {
			return printErr
		}
	}
}
