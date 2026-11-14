# Formatting and lint policy

## Pinned baseline

Use **golangci-lint v2.15.0** with Go 1.27.4. The configuration derives from
[Marat Reimers's golden configuration](https://github.com/maratori/golangci-lint-config/blob/81dd6bb43a0119cc803491c940de40b18f50ec07/.golangci.yml),
commit `81dd6bb43a0119cc803491c940de40b18f50ec07`. `.golangci.yml` retains its MIT
copyright, attribution, and license. Update the tool pin, upstream revision, Makefile,
and workflow together; never discard unsupported configuration keys to run an older binary.

The broad upstream safety, style, complexity, readability, and test baseline remains
enabled. This includes error handling, security, cancellation, concurrency, unused
code, documentation, naming, function size, and complexity checks. Existing golden
false-positive presets and its explicit test exceptions remain unchanged; tests are
still analyzed. Do not add broad path exclusions, blanket `nolint` directives, or
issue filters to make an unexamined failure disappear.

## Commands

Run from the module root with `GOWORK=off` and `GOTOOLCHAIN=local`:

```sh
export GOWORK=off GOTOOLCHAIN=local
make lint-install
# Ensure the Go installation's bin directory is on PATH when invoking the tool directly.
export PATH="$(go env GOPATH)/bin:$PATH"
golangci-lint fmt ./...
golangci-lint run --timeout=10m ./...
```

`make lint-install` installs the pinned binary into `$(go env GOPATH)/bin` without
changing the module dependencies. `make fmt`, `make fmt-check`, and `make lint`
install that version automatically and invoke its explicit path. Existing Makefile
targets remain available.

- `make fmt` applies `goimports`, `golines`, and canonical Buf Protobuf formatting.
- `make fmt-check` prints Go and Protobuf formatting differences and fails without rewriting files.
- `make lint` checks Protobuf formatting and style, then runs the full Go lint and formatter checks.
- `golangci-lint fmt --diff ./...` prints formatter differences without rewriting
  files. The Makefile and CI explicitly fail if that output is nonempty.

`goimports` separates `github.com/omniviewdev/systems-broker` imports from third-party
imports. `golines` uses the golden 120-column target. Keep these tools as the single
formatting convention rather than adding competing import or wrapping rules.

## Protobuf formatting and linting

Use **Buf v1.75.0** through `scripts/proto.sh`, not an unpinned host binary. Official
release binaries have pinned platform-specific SHA-256 digests and run independently
of the broker's Go toolchain. Linux, macOS, and Windows Git Bash use the same script.

- `make proto-fmt` formats all handwritten schemas in place.
- `make proto-fmt-check` prints canonical differences and fails without rewriting.
- `make proto-lint` enforces Buf `STANDARD` and `COMMENTS` for every schema.
- `make generate` formats and lints schemas before pinned Protobuf generation.

`.github/workflows/protobuf.yml` checks formatting and lint on all three native
runner families. No formatting or comment-rule exemptions apply. Existing v1 enum
labels keep narrowly documented symbol-level naming compatibility directives;
changing public names or zero meanings for style would break their contract.
New symbols follow the normal rules.
See [Protobuf schema quality](protobuf.md) for pins, commands, units, presence,
identity and snapshot semantics, and the exact naming compatibility rationale.

## Performance and native layout

The golden performance checks remain enabled: `perfsprint`, `mirror`, `makezero`,
`unconvert`, `ineffassign`, and `wastedassign`. This project additionally enables
`prealloc` and the `gocritic` `performance` tag. These additions flag avoidable slice
allocation, repeated growth, expensive copies, and inefficient operations while
retaining `gocritic`'s default checks. Keep the upstream `perfsprint` settings;
readability and correct error behavior still matter.

Fix reports by making ownership, bounds, conversions, and allocation intent clear.
Use named constants and small, cohesive functions instead of suppressing complexity
or style findings. Do not replace readable code with needless abstraction merely
to satisfy a metric. A truly necessary suppression must name its linter and explain
the invariant that makes the exception safe.

`govet.fieldalignment` remains disabled, exactly as in the golden baseline. Native
Linux, Darwin, and Windows structs can mirror kernel or C ABI layouts. Field order,
padding, width, and offsets are correctness requirements, not optional packing
choices. Do not reshuffle those structs for an allocation or alignment suggestion.
Any other native-ABI exception must remain narrowly scoped and document the exact
ABI requirement; this policy adds no native-file exclusion.

## Generated code and platform coverage

Both linting and formatting use `generated: strict`: exclusion requires the standard
`// Code generated ... DO NOT EDIT.` marker. Generated protobuf files get no broad
`api/`, protobuf-extension, or package-path exemption. Handwritten code in the same
packages remains covered. Fix generated output through the pinned generator rather
than manual edits.

`.github/workflows/lint.yml` runs full lint and an explicit read-only format check on
native Linux, Darwin, and Windows runners. Native jobs select each platform's source
and analysis dependencies; a Linux-only run or cross-compilation is not a substitute.
The workflow pins golangci-lint v2.15.0 and action revisions, validates configuration,
and normalizes checkout line endings before formatting checks. It reports all issues,
not only changed lines. Lint success is static evidence, not proof of native runtime
support; platform runtime tests remain separate.
