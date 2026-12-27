package client

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	collectionPolicyProbe = "collection.policy"
	invalidPolicySchema   = "invalid collection policy schema"
)

// PolicyError reports a policy the broker did not load: validation, grant,
// platform or name-conflict problems, each with a JSON Pointer.
type PolicyError struct {
	Diagnostics []*policyv1alpha1.PolicyDiagnostic
}

func (e *PolicyError) Error() string {
	if len(e.Diagnostics) == 0 {
		return "collection policy refused"
	}
	first := e.Diagnostics[0]
	code := strings.ToLower(strings.TrimPrefix(first.GetCode().String(), "DIAGNOSTIC_CODE_"))
	text := fmt.Sprintf("collection policy refused: %s at %q: %q", code, first.GetPointer(), first.GetMessage())
	if more := len(e.Diagnostics) - 1; more > 0 {
		text += fmt.Sprintf(" (and %d more)", more)
	}
	return text
}

// LoadedPolicy is a policy loaded into the broker session. Its record types
// are probes named in Probes; their records carry payloads that Decode turns
// into messages of the policy's schema.
type LoadedPolicy struct {
	Handle string
	Digest []byte
	// Probes holds the capability of each record type's probe.
	Probes []*v1.Capability
	// Warnings lists problems that did not stop the load.
	Warnings []*policyv1alpha1.PolicyDiagnostic
	files    *protoregistry.Files
}

// ValidatePolicy checks a policy in the broker without loading it. The
// result carries diagnostics, the digest and the schema; grants are not
// checked.
func (c *Client) ValidatePolicy(ctx context.Context, document *policyv1alpha1.CollectionPolicy) (
	*policyv1alpha1.CollectionPolicyResult, error,
) {
	batch, err := c.policyCall(ctx, &policyv1alpha1.CollectionPolicyRequest{
		Action: &policyv1alpha1.CollectionPolicyRequest_Validate{Validate: document},
	})
	if err != nil {
		return nil, err
	}
	return batch.GetCollectionPolicy(), nil
}

// LoadPolicy loads a policy into the session. The broker refuses it with a
// [*PolicyError] when it is invalid, needs a source the launch grant does
// not cover, does not support this platform, or conflicts with a loaded
// policy of the same name. Loading the same policy again returns the same
// handle.
func (c *Client) LoadPolicy(ctx context.Context, document *policyv1alpha1.CollectionPolicy) (*LoadedPolicy, error) {
	batch, err := c.policyCall(ctx, &policyv1alpha1.CollectionPolicyRequest{
		Action: &policyv1alpha1.CollectionPolicyRequest_Load{Load: document},
	})
	if err != nil {
		return nil, err
	}
	result := batch.GetCollectionPolicy()
	if result.GetHandle() == "" {
		return nil, &PolicyError{Diagnostics: result.GetDiagnostics()}
	}
	return newLoadedPolicy(result, batch.GetRecords())
}

// UnloadPolicy removes a loaded policy. Its probes leave the session at
// once; watches of them end with RESYNC_REQUIRED.
func (c *Client) UnloadPolicy(ctx context.Context, handle string) error {
	_, err := c.policyCall(ctx, &policyv1alpha1.CollectionPolicyRequest{
		Action: &policyv1alpha1.CollectionPolicyRequest_Unload{Unload: handle},
	})
	return err
}

// ListPolicies returns the policies loaded in the session.
func (c *Client) ListPolicies(ctx context.Context) ([]*LoadedPolicy, error) {
	batch, err := c.policyCall(ctx, &policyv1alpha1.CollectionPolicyRequest{
		Action: &policyv1alpha1.CollectionPolicyRequest_List{List: true},
	})
	if err != nil {
		return nil, err
	}
	loaded := make([]*LoadedPolicy, 0, len(batch.GetCollectionPolicy().GetLoaded()))
	for _, result := range batch.GetCollectionPolicy().GetLoaded() {
		policy, policyErr := newLoadedPolicy(result, batch.GetRecords())
		if policyErr != nil {
			return nil, policyErr
		}
		loaded = append(loaded, policy)
	}
	return loaded, nil
}

func (c *Client) policyCall(ctx context.Context, request *policyv1alpha1.CollectionPolicyRequest) (*v1.Batch,
	error,
) {
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: collectionPolicyProbe, Operation: v1.Operation_OPERATION_COLLECTION_POLICY, CollectionPolicy: request,
	})
	if err != nil {
		if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support collection policies"}
		}
		return nil, classifyResponseError(err)
	}
	if batch.GetInstanceId() != c.InstanceID() || batch.GetCollectionPolicy() == nil {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid collection policy response"}
	}
	return batch, nil
}

// newLoadedPolicy builds the decoder of a load or list result. It takes the
// capabilities of the probes whose descriptors name this policy's handle.
func newLoadedPolicy(result *policyv1alpha1.CollectionPolicyResult, records []*v1.Record) (*LoadedPolicy, error) {
	files, err := schemaFiles(result.GetSchema())
	if err != nil {
		return nil, err
	}
	loaded := &LoadedPolicy{
		Handle:   result.GetHandle(),
		Digest:   result.GetDigest(),
		Warnings: result.GetWarnings(),
		files:    files,
	}
	for _, record := range records {
		capability := record.GetCapability()
		if capability.GetDescriptor_().GetPolicy().GetHandle() == loaded.Handle {
			loaded.Probes = append(loaded.Probes, capability)
		}
	}
	return loaded, nil
}

func schemaFiles(schema []byte) (*protoregistry.Files, error) {
	set := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(schema, set); err != nil {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: invalidPolicySchema}
	}
	files := &protoregistry.Files{}
	for _, file := range set.GetFile() {
		resolver := &chainedFiles{local: files}
		descriptor, err := protodesc.NewFile(file, resolver)
		if err != nil {
			return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: invalidPolicySchema}
		}
		if err = files.RegisterFile(descriptor); err != nil {
			return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: invalidPolicySchema}
		}
	}
	return files, nil
}

// chainedFiles resolves the schema's own files first, then the broker.v1
// files every client links, such as ProcessRef.
type chainedFiles struct {
	local *protoregistry.Files
}

func (c *chainedFiles) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if file, err := c.local.FindFileByPath(path); err == nil {
		return file, nil
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (c *chainedFiles) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if descriptor, err := c.local.FindDescriptorByName(name); err == nil {
		return descriptor, nil
	}
	return protoregistry.GlobalFiles.FindDescriptorByName(name)
}

// Decode returns the message of one policy record. probe is the record's
// probe ID; the record type comes from that probe's descriptor.
func (p *LoadedPolicy) Decode(probe string, record *v1.Record) (*dynamicpb.Message, error) {
	var recordType string
	for _, capability := range p.Probes {
		if capability.GetDescriptor_().GetId() == probe {
			recordType = capability.GetDescriptor_().GetRecordType()
		}
	}
	descriptor, err := p.files.FindDescriptorByName(protoreflect.FullName(recordType))
	if err != nil {
		return nil, fmt.Errorf("probe %q is not a record type of this policy: %w", probe, err)
	}
	messageType, ok := descriptor.(protoreflect.MessageDescriptor)
	if !ok {
		return nil, fmt.Errorf("record type %q is not a message", recordType)
	}
	message := dynamicpb.NewMessage(messageType)
	if err = proto.Unmarshal(record.GetPayload(), message); err != nil {
		return nil, fmt.Errorf("decode %s record: %w", recordType, err)
	}
	if len(message.GetUnknown()) != 0 {
		return nil, fmt.Errorf("%s record carries fields its schema does not define", recordType)
	}
	return message, nil
}
