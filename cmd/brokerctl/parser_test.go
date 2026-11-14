package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestParseCommands(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args      string
		probe     string
		operation v1.Operation
	}{
		{args: "processes list", probe: processProbe, operation: v1.Operation_LIST},
		{args: "processes watch", probe: processProbe, operation: v1.Operation_WATCH},
		{args: "network sockets", probe: socketProbe, operation: v1.Operation_LIST},
		{args: "network watch", probe: socketProbe, operation: v1.Operation_WATCH},
		{args: "network interfaces", probe: "network.interfaces", operation: v1.Operation_LIST},
		{args: "network routes", probe: "network.routes", operation: v1.Operation_LIST},
		{args: "network neighbors", probe: "network.neighbors", operation: v1.Operation_LIST},
		{args: "host metrics", probe: "host.metrics", operation: v1.Operation_LIST},
		{args: "host filesystems", probe: "host.filesystems", operation: v1.Operation_LIST},
		{args: "host disks", probe: "host.disks", operation: v1.Operation_LIST},
		{args: "capabilities", probe: "capabilities", operation: v1.Operation_LIST},
		{args: "diagnostics", probe: "diagnostics", operation: v1.Operation_LIST},
		{args: "services list", probe: "services", operation: v1.Operation_LIST},
		{args: "services watch", probe: "services", operation: v1.Operation_WATCH},
		{args: "identity users", probe: "identity.users", operation: v1.Operation_LIST},
		{args: "identity groups", probe: "identity.groups", operation: v1.Operation_LIST},
		{args: "identity current", probe: "identity.current", operation: v1.Operation_LIST},
		{args: "history query", probe: processProbe, operation: v1.Operation_HISTORY},
		{args: "trace process", probe: "process.lifecycle", operation: v1.Operation_WATCH},
		{args: "trace network", probe: "network.lifecycle", operation: v1.Operation_WATCH},
		{args: "connect", probe: "capabilities", operation: v1.Operation_LIST},
	}
	for _, test := range cases {
		t.Run(test.args, func(t *testing.T) {
			t.Parallel()
			parsed, err := parseInvocation(strings.Fields(test.args))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.request.GetProbe() != test.probe || parsed.request.GetOperation() != test.operation {
				t.Fatalf("got probe=%q operation=%s", parsed.request.GetProbe(), parsed.request.GetOperation())
			}
			if !parsed.options.local || parsed.options.json || parsed.options.duration != 0 {
				t.Fatalf("unexpected connection/output defaults: %+v", parsed.options)
			}
			if parsed.request.GetLimit() != defaultPageSize || parsed.request.GetIntervalMs() != 1000 {
				t.Fatalf("unexpected request defaults: %s", parsed.request)
			}
			if parsed.request.GetFilter() != nil || len(parsed.request.GetFields()) != 0 {
				t.Fatalf("default request adds selectors or enrichment: %s", parsed.request)
			}
			if parsed.request.GetSourceGeneration() != "" {
				t.Fatalf("fresh request adds a source generation: %s", parsed.request)
			}
		})
	}
}

func TestParseAllFlags(t *testing.T) {
	t.Parallel()
	parsed, err := parseInvocation([]string{
		"processes", "list", "--local=false", "--broker", "path with spaces/broker",
		"--host", "operator@example.test:2222", "--key", "private.key", "--known-hosts", "trusted.hosts",
		"--artifacts", "release", "--manifest", "release/manifest.json", "--json",
		"--duration", "5s", "--interval", "250ms", "--limit", "4096", "--id", "stable-id",
		"--fields", "executable,read_bytes", "--after", "27", "--instance", "instance-1",
		"--generation", "generation-1",
		"--pid", "4294967295", "--port", "65535", "--protocol", "tcp", "--address", "::1",
		"--state", "LISTEN", "--namespace", "current",
	})
	if err != nil {
		t.Fatal(err)
	}
	options := &parsed.options
	if options.local || !options.json || options.broker != "path with spaces/broker" ||
		options.host != "operator@example.test:2222" || options.key != "private.key" ||
		options.knownHosts != "trusted.hosts" || options.artifacts != "release" ||
		options.manifest != "release/manifest.json" || options.duration != 5*time.Second {
		t.Fatalf("lost connection/output flags: %+v", options)
	}
	want := &v1.Request{
		Probe:            processProbe,
		Operation:        v1.Operation_GET,
		Limit:            maxPageSize,
		Id:               "stable-id",
		Fields:           []string{"executable", "read_bytes"},
		IntervalMs:       250,
		AfterSequence:    27,
		InstanceId:       "instance-1",
		SourceGeneration: "generation-1",
		Filter: &v1.Filter{
			Pid:       4294967295,
			Port:      65535,
			Protocol:  "tcp",
			Address:   "::1",
			State:     "LISTEN",
			Namespace: "current",
		},
	}
	if !proto.Equal(parsed.request, want) {
		t.Fatalf("request mismatch: got %s; want %s", parsed.request, want)
	}
}

func TestParseRequestOverrides(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args      string
		probe     string
		operation v1.Operation
	}{
		{args: "network interfaces --watch", probe: "network.interfaces", operation: v1.Operation_WATCH},
		{args: "history query --source host.metrics", probe: "host.metrics", operation: v1.Operation_HISTORY},
		{args: "history query --source services --watch", probe: "services", operation: v1.Operation_WATCH},
		{args: "identity users --id user-1", probe: "identity.users", operation: v1.Operation_GET},
	}
	for _, test := range cases {
		t.Run(test.args, func(t *testing.T) {
			t.Parallel()
			parsed, err := parseInvocation(strings.Fields(test.args))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.request.GetProbe() != test.probe || parsed.request.GetOperation() != test.operation {
				t.Fatalf("unexpected request: %s", parsed.request)
			}
		})
	}
}

func TestParseResumeIdentity(t *testing.T) {
	t.Parallel()
	for _, commandLine := range []string{"history query", "processes watch", "services list --watch"} {
		t.Run(commandLine, func(t *testing.T) {
			t.Parallel()
			args := append(strings.Fields(commandLine),
				"--instance", "instance-1", "--generation", "generation-1", "--after", "27")
			parsed, err := parseInvocation(args)
			if err != nil {
				t.Fatal(err)
			}
			request := parsed.request
			if request.GetInstanceId() != "instance-1" || request.GetSourceGeneration() != "generation-1" ||
				request.GetAfterSequence() != 27 {
				t.Fatalf("resume identity lost: %s", request)
			}
		})
	}
}

func TestParseConnectTarget(t *testing.T) {
	t.Parallel()
	parsed, err := parseInvocation([]string{"connect", "user@example.test:2222", "--local=false"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.options.host != "user@example.test:2222" || parsed.options.local {
		t.Fatalf("lost connect target: %+v", parsed.options)
	}
}

func TestParseRejectsInvalidUsage(t *testing.T) {
	t.Parallel()
	cases := []string{
		"", "badcommand", "processes", "processes missing", "network missing", "host missing",
		"services missing", "identity missing", "history missing", "trace missing",
		"capabilities extra", "capabilities --unknown", "capabilities --limit nope",
		"capabilities --limit 4097", "capabilities --limit -1", "capabilities --pid 4294967296",
		"capabilities --port 65536", "capabilities --interval 249ms", "capabilities --interval 61s",
		"capabilities --duration -1s", "processes watch --id process-1",
		"history query --id process-1", "capabilities --local=false",
	}
	for _, args := range cases {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			if _, err := parseInvocation(strings.Fields(args)); err == nil || errors.Is(err, flag.ErrHelp) {
				t.Fatalf("invalid usage returned %v", err)
			}
		})
	}
}

func TestRunHelpAndUsageStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args string
		help bool
	}{
		{args: "help", help: true},
		{args: "--help", help: true},
		{args: "-h", help: true},
		{args: "processes --help", help: true},
		{args: "processes list --help", help: true},
		{args: "connect --help", help: true},
		{args: ""},
		{args: "badcommand"},
		{args: "processes missing"},
		{args: "capabilities --unknown"},
	}
	for _, test := range cases {
		t.Run(test.args, func(t *testing.T) {
			t.Parallel()
			var out, diagnostics bytes.Buffer
			err := run(strings.Fields(test.args), &out, &diagnostics)
			if test.help {
				if err != nil || out.Len() == 0 || diagnostics.Len() != 0 {
					t.Fatalf("help failed: err=%v stdout=%q stderr=%q", err, out.String(), diagnostics.String())
				}
			} else if err == nil || out.Len() != 0 || diagnostics.Len() == 0 {
				t.Fatalf("usage status lost: err=%v stdout=%q stderr=%q", err, out.String(), diagnostics.String())
			}
		})
	}
}

func TestRunPropagatesUsageWriteErrors(t *testing.T) {
	t.Parallel()
	failure := errors.New("output unavailable")
	if err := run([]string{"help"}, errorWriter{err: failure}, io.Discard); !errors.Is(err, failure) {
		t.Fatalf("help write error lost: %v", err)
	}
	if err := run([]string{"badcommand"}, io.Discard, errorWriter{err: failure}); !errors.Is(err, failure) {
		t.Fatalf("usage write error lost: %v", err)
	}
}
