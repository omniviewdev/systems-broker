package client_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestWindowsArgumentUTF16EscapingUnits(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		argument string
		units    int
	}{
		{"empty", "", 2},
		{"fixed flag", "--stdio", 7},
		{"quoted executable", `C:\a b\broker.exe`, 19},
		{"supplementary unicode", `C:\λ\𝄞.exe`, 11},
		{"quoted trailing slash", `a b\`, 7},
		{"quote", `a"b`, 4},
		{"slash before quote", `a \"b`, 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := client.WindowsArgumentUnitsForTest(test.argument); got != test.units {
				t.Fatalf("escaped UTF-16 units for %q = %d, want %d", test.argument, got, test.units)
			}
		})
	}
}

func TestWindowsBrokerArgumentBudgetIncludesExecutableFlagsAndNUL(t *testing.T) {
	t.Parallel()
	const commandLineLimit = 32767
	const policyLimit = 16384
	for _, test := range []struct {
		name      string
		path      string
		pathUnits int
	}{
		{"plain executable", `C:\broker.exe`, 13},
		{"quoted supplementary executable", `C:\a 𝄞\broker.exe`, 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const argumentCapacity = 6
			args := make([]string, 0, argumentCapacity)
			args = append(args,
				"--stdio",
				"--filesystem-policy",
				strings.Repeat("a", policyLimit),
				"--service-control-policy",
				"",
			)
			fixedUnits := test.pathUnits + 1
			for _, argument := range args {
				fixedUnits += 1 + len(argument)
			}
			args[len(args)-1] = strings.Repeat("b", commandLineLimit-fixedUnits)
			if err := client.ValidateWindowsBrokerCommandLineForTest(test.path, args); err != nil {
				t.Fatalf("exact Windows boundary rejected: %v", err)
			}
			if err := client.ValidateWindowsBrokerCommandLineForTest(
				test.path+"𝄞",
				args,
			); !errors.Is(
				err,
				os.ErrInvalid,
			) {
				t.Fatalf("resolved executable UTF-16 growth was not counted: %v", err)
			}
			if err := client.ValidateWindowsBrokerCommandLineForTest(
				test.path,
				append(args, "--allow-process-control"),
			); !errors.Is(
				err,
				os.ErrInvalid,
			) {
				t.Fatalf("explicit process flag was not counted: %v", err)
			}
			args[len(args)-1] += "b"
			if err := client.ValidateWindowsBrokerCommandLineForTest(test.path, args); !errors.Is(err, os.ErrInvalid) {
				t.Fatalf("one-unit aggregate overflow accepted: %v", err)
			}
			args[len(args)-1] = strings.Repeat("b", policyLimit)
			if err := client.ValidateWindowsBrokerCommandLineForTest(test.path, args); !errors.Is(err, os.ErrInvalid) {
				t.Fatalf("two individually bounded maximum policies accepted: %v", err)
			}
		})
	}
}
