package fixture

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// Report is the normalized result of one replayed collection. Records are
// decoded with the synthesized schema, so a report also proves that every
// payload matches its declared record type.
type Report struct {
	Policy      string            `json:"policy"`
	Version     string            `json:"version"`
	Digest      string            `json:"digest"`
	Partial     bool              `json:"partial"`
	Records     []ReportRecord    `json:"records"`
	Limitations []json.RawMessage `json:"limitations"`
}

// ReportRecord is one decoded record.
type ReportRecord struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Fields json.RawMessage `json:"fields"`
}

// Render decodes a collection result into indented, deterministic JSON.
func Render(compiled *policy.Policy, result *policy.Result) ([]byte, error) {
	digest := compiled.Digest()
	report := Report{
		Policy: compiled.Name(), Version: compiled.Version(), Digest: "sha256:" + hex.EncodeToString(digest[:]),
		Partial: result.Partial, Records: []ReportRecord{}, Limitations: []json.RawMessage{},
	}
	marshal := protojson.MarshalOptions{UseProtoNames: true}
	for _, record := range result.Records {
		message := dynamicpb.NewMessage(compiled.MessageDescriptor(record.Type))
		if err := (proto.UnmarshalOptions{}).Unmarshal(record.Payload, message); err != nil {
			return nil, fmt.Errorf("decode %s record %q: %w", record.Type, record.ID, err)
		}
		fields, err := compact(marshal.Marshal(message))
		if err != nil {
			return nil, fmt.Errorf("render %s record %q: %w", record.Type, record.ID, err)
		}
		report.Records = append(report.Records, ReportRecord{Type: record.Type, ID: record.ID, Fields: fields})
	}
	for _, limitation := range result.Limitations {
		encoded, err := compact(marshal.Marshal(limitation))
		if err != nil {
			return nil, fmt.Errorf("render limitation: %w", err)
		}
		report.Limitations = append(report.Limitations, encoded)
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode report: %w", err)
	}
	return append(encoded, '\n'), nil
}

// compact removes protojson's deliberately unstable white space.
func compact(data []byte, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	if compactErr := json.Compact(&buffer, data); compactErr != nil {
		return nil, fmt.Errorf("compact JSON: %w", compactErr)
	}
	return buffer.Bytes(), nil
}
