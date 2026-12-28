//go:build darwin || linux

// The package owner serves only Linux and macOS Homebrew prefixes, and these
// tests pass POSIX operator paths such as /opt/owned-homebrew. Windows has no
// owner and rejects them as non-absolute.

package packageowner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func TestOwnerCLIRequiresExplicitSubcommand(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil, {"start"}, {"install"}, {"daemon"}, {"restart"}, {"serve-other"}, {"--state-dir", "/private/owner"},
	} {
		var stdout, stderr bytes.Buffer
		if err := Run(t.Context(), args, &stdout, &stderr); err == nil {
			t.Fatalf("implicit or unknown owner command accepted: %q", args)
		}
		if stdout.Len() != 0 {
			t.Fatalf("rejected owner command wrote stdout: %q", args)
		}
	}
}

func TestOwnerCLIHelpDisclosesWorkerSurvival(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if err := Run(t.Context(), []string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"serve", "inspect", "worker", "survive", "No command installs", "0700", "inspection-only even with a matching digest", "not protocol support or execution authority"} {
		if !strings.Contains(stdout.String(), text) {
			t.Fatalf("owner help omits %q", text)
		}
	}
	if stderr.Len() != 0 {
		t.Fatal("top-level help wrote stderr")
	}
	for _, command := range []string{"serve", "inspect", "worker"} {
		if err := Run(t.Context(), []string{command, "--help"}, io.Discard, io.Discard); err != nil {
			t.Fatalf("%s help: %v", command, err)
		}
	}
}

func TestOwnerCLIHelpDoesNotAuthorizeUnknownControlProfiles(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"serve", "inspect"} {
		var stderr bytes.Buffer
		if err := Run(t.Context(), []string{command, "--help"}, io.Discard, &stderr); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"inspection-only even with a matching digest", "not protocol support or execution authority", "does not authorize unreviewed control protocols"} {
			if !strings.Contains(stderr.String(), text) {
				t.Fatalf("%s help omits native control boundary %q", command, text)
			}
		}
	}
}

func TestOwnerCLIGrantsDefaultDeny(t *testing.T) {
	t.Parallel()
	base := []string{
		"--state-dir",
		"/private/owner/state",
		"--socket",
		"/private/owner/ipc/owner.sock",
		"--homebrew-prefix",
		"/opt/owned-homebrew",
	}
	if _, err := parseOwnerOptions("serve", base, io.Discard); err == nil {
		t.Fatal("empty native policy accepted")
	}
	if _, err := parseOwnerOptions(
		"serve",
		append(append([]string(nil), base...), "--allow-formula-upgrades"),
		io.Discard,
	); err == nil {
		t.Fatal("formula grant without native queries accepted")
	}
	options, err := parseOwnerOptions("serve", append(append([]string(nil), base...), "--allow-queries"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(options.Prefixes) != 1 || !options.Prefixes[0].AllowQueries || options.Prefixes[0].AllowFormulaUpgrades {
		t.Fatalf("query-only grant widened: %+v", options.Prefixes)
	}
	options, err = parseOwnerOptions(
		"serve",
		append(append([]string(nil), base...), "--allow-queries", "--allow-formula-upgrades"),
		io.Discard,
	)
	if err != nil || !options.Prefixes[0].AllowFormulaUpgrades {
		t.Fatalf("explicit formula grant missing: %+v, %v", options.Prefixes, err)
	}
}

func TestOwnerCLIDigestsBindEachExplicitPrefix(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	options, err := parseOwnerOptions("serve", []string{
		"--state-dir", "/private/owner/state", "--socket", "/private/owner/ipc/owner.sock", "--allow-queries",
		"--homebrew-prefix", "/opt/first", "--expected-code-digest", first,
		"--homebrew-prefix", "/opt/second", "--expected-code-digest", second,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(options.Prefixes) != 2 || options.Prefixes[0].ExpectedCodeDigest != first ||
		options.Prefixes[1].ExpectedCodeDigest != second {
		t.Fatalf("code identity pins lost prefix binding: %+v", options.Prefixes)
	}
}

func TestOwnerCLIRejectsUnboundOrMalformedDigests(t *testing.T) {
	t.Parallel()
	base := []string{"--state-dir", "/private/owner/state"}
	for _, extra := range [][]string{
		{"--expected-code-digest", strings.Repeat("a", 64), "--homebrew-prefix", "/opt/first"},
		{"--homebrew-prefix", "/opt/first", "--expected-code-digest", strings.Repeat("A", 64)},
		{"--homebrew-prefix", "/opt/first", "--expected-code-digest", strings.Repeat("g", 64)},
		{"--homebrew-prefix", "/opt/first", "--expected-code-digest", "short"},
		{"--homebrew-prefix", "/opt/first", "--expected-code-digest", strings.Repeat("a", 64), "--expected-code-digest", strings.Repeat("b", 64)},
		{"--homebrew-prefix", "/opt/first", "--homebrew-prefix", "/opt/first"},
	} {
		if _, err := parseOwnerOptions(
			"inspect",
			append(append([]string(nil), base...), extra...),
			io.Discard,
		); err == nil {
			t.Fatalf("invalid enrollment accepted: %q", extra)
		}
	}
}

func TestOwnerCLIInspectHasNoExecutionOrSocketFlags(t *testing.T) {
	t.Parallel()
	base := []string{"--state-dir", "/private/owner/state", "--homebrew-prefix", "/opt/owned-homebrew"}
	options, err := parseOwnerOptions("inspect", base, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if options.SocketPath != "" || options.Prefixes[0].AllowQueries || options.Prefixes[0].AllowFormulaUpgrades {
		t.Fatal("inspection authorized execution or a listener")
	}
	for _, extra := range [][]string{
		{"--allow-queries"}, {"--allow-formula-upgrades"}, {"--socket", "/private/owner/owner.sock"},
		{"--exec", "/bin/sh"}, {"--argv", "upgrade"}, {"--", "upgrade"},
	} {
		if _, err = parseOwnerOptions(
			"inspect",
			append(append([]string(nil), base...), extra...),
			io.Discard,
		); err == nil {
			t.Fatalf("inspection accepted execution or command input: %q", extra)
		}
	}
}

func TestOwnerCLIWorkerAcceptsOnlyTypedAdmissionReference(t *testing.T) {
	t.Parallel()
	state, job, err := parseWorkerOptions(
		[]string{"--state-dir", "/private/owner/state", "--job", "opaque-job"},
		io.Discard,
	)
	if err != nil || state != "/private/owner/state" || job != "opaque-job" {
		t.Fatalf("worker reference parse: %q %q %v", state, job, err)
	}
	for _, args := range [][]string{
		nil, {"--state-dir", "relative", "--job", "opaque"},
		{"--state-dir", "/private/owner/state"},
		{"--state-dir", "/private/owner/state", "--job", "../outside"},
		{"--state-dir", "/private/owner/state", "--job", "opaque", "--exec", "/bin/sh"},
		{"--state-dir", "/private/owner/state", "--job", "opaque", "--allow-queries"},
		{"--state-dir", "/private/owner/state", "--job", "opaque", "--git-trust-policy", "darwin-admin-git-v1"},
		{"--state-dir", "/private/owner/state", "--job", "opaque", "upgrade"},
	} {
		if _, _, err = parseWorkerOptions(args, io.Discard); err == nil {
			t.Fatalf("worker accepted non-admission input: %q", args)
		}
	}
}

func TestOwnerCLIRequiresContextAndOutputStreams(t *testing.T) {
	t.Parallel()
	for _, streams := range []struct {
		ctx context.Context
		out io.Writer
		err io.Writer
	}{
		{nil, io.Discard, io.Discard},
		{t.Context(), nil, io.Discard},
		{t.Context(), io.Discard, nil},
	} {
		if err := Run(streams.ctx, []string{"--help"}, streams.out, streams.err); err == nil {
			t.Fatal("missing caller boundary accepted")
		}
	}
}

func TestOwnerCLIGitTrustPolicyDefaultsStrictAndRequiresExactOptIn(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"serve", "inspect"} {
		base := ownerCLIGitTrustPolicyArgs(command)
		for _, test := range []struct {
			name   string
			flags  []string
			policy homebrewexec.GitTrustPolicy
		}{
			{name: "default", policy: homebrewexec.GitTrustStrict},
			{
				name:   "strict",
				flags:  []string{"--git-trust-policy", string(homebrewexec.GitTrustStrict)},
				policy: homebrewexec.GitTrustStrict,
			},
			{
				name:   "darwin-admin",
				flags:  []string{"--git-trust-policy", string(homebrewexec.GitTrustDarwinAdmin)},
				policy: homebrewexec.GitTrustDarwinAdmin,
			},
		} {
			t.Run(command+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				args := append(append([]string(nil), base...), test.flags...)
				options, err := parseOwnerOptions(command, args, io.Discard)
				if err != nil {
					t.Fatal(err)
				}
				for _, config := range options.Prefixes {
					if config.GitTrustPolicy != test.policy {
						t.Fatalf("%s changed operator policy for %q: %q", command, config.Prefix, config.GitTrustPolicy)
					}
				}
			})
		}
	}
}

func TestOwnerCLIGitTrustPolicyRejectsInexactOptIn(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"serve", "inspect"} {
		base := ownerCLIGitTrustPolicyArgs(command)
		for _, policy := range []string{"", "strict", "strict-v2", "true", "DARWIN-ADMIN-GIT-V1", " darwin-admin-git-v1", "darwin-admin-git-v1\n"} {
			args := append(append([]string(nil), base...), "--git-trust-policy="+policy)
			if _, err := parseOwnerOptions(command, args, io.Discard); err == nil {
				t.Fatalf("%s accepted non-exact operator Git trust flag %q", command, policy)
			}
		}
	}
}

func TestOwnerCLIGitTrustPolicyHelpDisclosesAuthorityBoundary(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"serve", "inspect"} {
		var help bytes.Buffer
		if err := Run(t.Context(), []string{command, "--help"}, io.Discard, &help); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"git-trust-policy", "strict-v1", "darwin-admin-git-v1", "administrators are adversarial"} {
			if !strings.Contains(help.String(), text) {
				t.Fatalf("%s help hides Git authority boundary %q", command, text)
			}
		}
	}
}

func ownerCLIGitTrustPolicyArgs(command string) []string {
	args := []string{
		"--state-dir",
		"/private/owner/state",
		"--homebrew-prefix",
		"/opt/first",
		"--homebrew-prefix",
		"/opt/second",
	}
	if command == "serve" {
		args = append(args, "--socket", "/private/owner/ipc/owner.sock", "--allow-queries")
	}
	return args
}

func TestOwnerInspectionReportsPolicyWithoutInventingGitAuthority(t *testing.T) {
	t.Parallel()
	for _, policy := range []homebrewexec.GitTrustPolicy{homebrewexec.GitTrustStrict, homebrewexec.GitTrustDarwinAdmin} {
		identity := homebrewexec.Identity{Git: homebrewexec.GitIdentity{TrustPolicy: policy}}
		inspection := projectOwnerInspection(&identity)
		if inspection.GitTrustPolicy != policy || inspection.GitValidated {
			t.Fatal("inspection erased operator policy or invented helper validation")
		}
		encoded, err := json.Marshal(&inspection)
		if err != nil || !strings.Contains(string(encoded), `"GitTrustPolicy":"`+string(policy)+`"`) ||
			!strings.Contains(string(encoded), `"GitValidated":false`) {
			t.Fatalf("inspect policy JSON contract changed: %s, %v", encoded, err)
		}
	}
}
