package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/fixture"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const (
	policyFormatText = "text"
	policyFormatJSON = "json"
	goldenFileMode   = 0o644
)

var (
	errPolicyInvalid   = errors.New("policy validation failed")
	errGoldenDiffers   = errors.New("output differs from the golden file")
	errPolicyArguments = errors.New("invalid policy arguments")
)

// runPolicy implements the offline policy commands. They use the same
// validator, catalog and mapping engine as the broker and never connect.
func runPolicy(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: use policy validate, test or schema", errPolicyArguments)
	}
	switch args[0] {
	case "validate":
		return policyValidate(args[1:], out, diagnostics)
	case "test":
		return policyTest(ctx, args[1:], out, diagnostics)
	case "schema":
		if len(args) != 1 {
			return fmt.Errorf("%w: policy schema takes no arguments", errPolicyArguments)
		}
		schema, err := yamlload.JSONSchema(&pb.CollectionPolicy{})
		if err != nil {
			return err
		}
		return writeAll(out, schema)
	default:
		return fmt.Errorf("%w: unknown policy command %q; use validate, test or schema", errPolicyArguments, args[0])
	}
}

func writeAll(out io.Writer, data []byte) error {
	if _, err := out.Write(data); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// loadPolicy reads, converts and compiles one policy file. Problems carry
// file, line, column and JSON Pointer.
func loadPolicy(file string) (*policy.Policy, []yamlload.Problem, error) {
	data, err := readBounded(file, yamlload.MaxInputBytes)
	if err != nil {
		return nil, nil, err
	}
	document, positions, err := yamlload.Policy(file, data)
	if err != nil {
		if loadErr, ok := errors.AsType[*yamlload.Error](err); ok {
			return nil, loadErr.Problems, nil
		}
		return nil, nil, err
	}
	compiled, diagnostics := policy.Compile(document)
	problems := make([]yamlload.Problem, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		problems = append(problems, positions.Locate(diagnostic))
	}
	return compiled, problems, nil
}

type validationReport struct {
	File        string          `json:"file"`
	Valid       bool            `json:"valid"`
	Digest      string          `json:"digest,omitempty"`
	RecordTypes []string        `json:"record_types,omitempty"`
	Problems    []problemReport `json:"problems"`
}

type problemReport struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Pointer string `json:"pointer"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func policyValidate(args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("policy validate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	format := flags.String("format", policyFormatText, "text or json")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errPolicyArguments, err)
	}
	if flags.NArg() == 0 || (*format != policyFormatText && *format != policyFormatJSON) {
		return fmt.Errorf("%w: usage: policy validate [--format text|json] FILE [FILE]", errPolicyArguments)
	}
	reports := make([]validationReport, 0, flags.NArg())
	invalid := 0
	for _, file := range flags.Args() {
		compiled, problems, err := loadPolicy(file)
		if err != nil {
			return err
		}
		report := validationReport{File: file, Valid: len(problems) == 0, Problems: []problemReport{}}
		for index := range problems {
			report.Problems = append(report.Problems, toProblemReport(&problems[index]))
		}
		if compiled != nil {
			digest := compiled.Digest()
			report.Digest = "sha256:" + hex.EncodeToString(digest[:])
			report.RecordTypes = compiled.RecordTypes()
		}
		if !report.Valid {
			invalid++
		}
		reports = append(reports, report)
	}
	if err := printValidation(reports, *format, out, diagnostics); err != nil {
		return err
	}
	if invalid != 0 {
		return fmt.Errorf("%w: %d of %d files", errPolicyInvalid, invalid, len(reports))
	}
	return nil
}

func toProblemReport(problem *yamlload.Problem) problemReport {
	return problemReport{
		File: problem.File, Line: problem.Position.Line, Column: problem.Position.Column, Pointer: problem.Pointer,
		Code:    strings.ToLower(strings.TrimPrefix(problem.Code.String(), "DIAGNOSTIC_CODE_")),
		Message: problem.Message,
	}
}

func printValidation(reports []validationReport, format string, out, diagnostics io.Writer) error {
	if format == policyFormatJSON {
		encoded, err := json.MarshalIndent(reports, "", "  ")
		if err != nil {
			return fmt.Errorf("encode validation report: %w", err)
		}
		return writeAll(out, append(encoded, '\n'))
	}
	var problems, summary bytes.Buffer
	for _, report := range reports {
		for _, problem := range report.Problems {
			fmt.Fprintf(&problems, "%s:%d:%d: %s: %s\n", problem.File, problem.Line, problem.Column,
				problem.Pointer, problem.Message)
		}
		if report.Valid {
			fmt.Fprintf(&summary, "%s: valid, %s, record types %s\n", report.File, report.Digest,
				strings.Join(report.RecordTypes, ", "))
		}
	}
	if err := writeAll(diagnostics, problems.Bytes()); err != nil {
		return err
	}
	return writeAll(out, summary.Bytes())
}

type testOptions struct {
	fixtures       string
	golden         string
	update         bool
	grantSensitive bool
}

func policyTest(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("policy test", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options testOptions
	flags.StringVar(&options.fixtures, "fixtures", "", "fixture directory")
	flags.StringVar(&options.golden, "golden", "", "expected output file")
	flags.BoolVar(&options.update, "update", false, "rewrite the golden file")
	flags.BoolVar(&options.grantSensitive, "grant-sensitive", false, "simulate a grant that includes read_sensitive")
	file, rest := "", args
	if len(args) != 0 && !strings.HasPrefix(args[0], "-") {
		file, rest = args[0], args[1:]
	}
	if err := flags.Parse(rest); err != nil {
		return fmt.Errorf("%w: %w", errPolicyArguments, err)
	}
	if file == "" || flags.NArg() != 0 || options.fixtures == "" || (options.update && options.golden == "") {
		return fmt.Errorf("%w: usage: policy test FILE --fixtures DIR [--golden FILE [--update]] [--grant-sensitive]",
			errPolicyArguments)
	}
	compiled, problems, err := loadPolicy(file)
	if err != nil {
		return err
	}
	if len(problems) != 0 {
		return reportProblems(problems, diagnostics)
	}
	sources, err := fixture.Load(options.fixtures, compiled)
	if err != nil {
		if loadErr, ok := errors.AsType[*yamlload.Error](err); ok {
			return reportProblems(loadErr.Problems, diagnostics)
		}
		return err
	}
	classes := []pb.DataClass{pb.DataClass_DATA_CLASS_READ, pb.DataClass_DATA_CLASS_READ_EXPENSIVE}
	if options.grantSensitive {
		classes = append(classes, pb.DataClass_DATA_CLASS_READ_SENSITIVE)
	}
	result, err := compiled.Collect(ctx, sources, &policy.Options{Classes: classes})
	if err != nil {
		return fmt.Errorf("replay fixtures: %w", err)
	}
	rendered, err := fixture.Render(compiled, result)
	if err != nil {
		return err
	}
	return compareGolden(rendered, &options, out)
}

func reportProblems(problems []yamlload.Problem, diagnostics io.Writer) error {
	var buffer bytes.Buffer
	for index := range problems {
		buffer.WriteString(problems[index].String())
		buffer.WriteByte('\n')
	}
	if err := writeAll(diagnostics, buffer.Bytes()); err != nil {
		return err
	}
	return fmt.Errorf("%w: %d problems", errPolicyInvalid, len(problems))
}

func compareGolden(rendered []byte, options *testOptions, out io.Writer) error {
	if options.golden == "" {
		return writeAll(out, rendered)
	}
	if options.update {
		if err := os.WriteFile(options.golden, rendered, goldenFileMode); err != nil { //nolint:gosec // operator path
			return fmt.Errorf("write golden file: %w", err)
		}
		return nil
	}
	expected, err := os.ReadFile(options.golden)
	if err != nil {
		return fmt.Errorf("read golden file: %w", err)
	}
	if bytes.Equal(expected, rendered) {
		return nil
	}
	return fmt.Errorf("%w %s: %s; check the change, then rerun with --update", errGoldenDiffers, options.golden,
		firstDifference(expected, rendered))
}

func firstDifference(expected, actual []byte) string {
	want, got := strings.Split(string(expected), "\n"), strings.Split(string(actual), "\n")
	for index := range max(len(want), len(got)) {
		var wantLine, gotLine string
		if index < len(want) {
			wantLine = want[index]
		}
		if index < len(got) {
			gotLine = got[index]
		}
		if wantLine != gotLine {
			return "line " + strconv.Itoa(index+1) + " expected " + strconv.Quote(wantLine) + ", got " +
				strconv.Quote(gotLine)
		}
	}
	return "files differ"
}
