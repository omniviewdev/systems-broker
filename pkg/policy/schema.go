package policy

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Package returns the synthesized protobuf package, policy.<name>.v<major>.
func (p *Policy) Package() string {
	major, _, _ := strings.Cut(p.Version(), ".")
	return "policy." + strings.ReplaceAll(p.Name(), "-", "_") + ".v" + major
}

// Schema returns a deterministic google.protobuf.FileDescriptorSet of the
// synthesized record types. broker.v1 files it imports are not included;
// consumers resolve them from their compiled broker.v1 package.
func (p *Policy) Schema() []byte {
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{p.schema}}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(set)
	if err != nil {
		// A descriptor that protodesc accepted always marshals.
		panic(fmt.Sprintf("policy: marshal synthesized schema: %v", err))
	}
	return encoded
}

// synthesize builds one proto3 file with a message per record type. Scalars
// use explicit presence, so an absent value never reads as zero.
func (c *compiler) synthesize() error {
	policy := c.policy
	file := &descriptorpb.FileDescriptorProto{
		Name:    new(strings.ReplaceAll(policy.Package(), ".", "/") + "/records.proto"),
		Package: new(policy.Package()),
		Syntax:  new("proto3"),
	}
	for _, record := range policy.records {
		message := &descriptorpb.DescriptorProto{Name: new(record.name)}
		for _, member := range record.fields {
			describeField(message, member, file)
		}
		file.MessageType = append(file.MessageType, message)
	}
	resolved, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	if err != nil {
		return fmt.Errorf("build descriptor: %w", err)
	}
	policy.file = resolved
	policy.schema = file
	for index, record := range policy.records {
		record.message = resolved.Messages().Get(index)
	}
	return nil
}

func describeField(message *descriptorpb.DescriptorProto, member *field, file *descriptorpb.FileDescriptorProto) {
	described := &descriptorpb.FieldDescriptorProto{
		Name:     new(member.name),
		Number:   new(int32(member.number)),
		JsonName: new(jsonName(member.name)),
		Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
	}
	switch member.kind {
	case pb.FieldType_FIELD_TYPE_UINT64:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_UINT64.Enum()
	case pb.FieldType_FIELD_TYPE_INT64, pb.FieldType_FIELD_TYPE_TIMESTAMP, pb.FieldType_FIELD_TYPE_DURATION:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_INT64.Enum()
	case pb.FieldType_FIELD_TYPE_DOUBLE:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum()
	case pb.FieldType_FIELD_TYPE_BOOL:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum()
	case pb.FieldType_FIELD_TYPE_STRING:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
	case pb.FieldType_FIELD_TYPE_ENUM:
		enumName := upperCamel(member.name)
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum()
		described.TypeName = new("." + file.GetPackage() + "." + message.GetName() + "." + enumName)
		message.EnumType = append(message.EnumType, describeEnum(enumName, member))
	case pb.FieldType_FIELD_TYPE_PROCESS_REF:
		described.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
		reference := (&v1.ProcessRef{}).ProtoReflect().Descriptor()
		described.TypeName = new("." + string(reference.FullName()))
		if !slices.Contains(file.GetDependency(), reference.ParentFile().Path()) {
			file.Dependency = append(file.Dependency, reference.ParentFile().Path())
		}
		message.Field = append(message.Field, described)
		return
	case pb.FieldType_FIELD_TYPE_UNSPECIFIED:
	}
	described.Proto3Optional = new(true)
	described.OneofIndex = new(int32(len(message.GetOneofDecl()))) //nolint:gosec // at most MaxFields
	message.OneofDecl = append(message.OneofDecl, &descriptorpb.OneofDescriptorProto{
		Name: new("_" + member.name),
	})
	message.Field = append(message.Field, described)
}

func describeEnum(name string, member *field) *descriptorpb.EnumDescriptorProto {
	prefix := strings.ToUpper(member.name) + "_"
	enum := &descriptorpb.EnumDescriptorProto{
		Name: new(name),
		Value: []*descriptorpb.EnumValueDescriptorProto{{
			Name: new(prefix + "UNSPECIFIED"), Number: proto.Int32(0),
		}},
	}
	for index, value := range member.names {
		enum.Value = append(enum.Value, &descriptorpb.EnumValueDescriptorProto{
			Name:   new(prefix + enumValueName(value)),
			Number: new(int32(index + 1)),
		})
	}
	return enum
}

func jsonName(name string) string {
	parts := strings.Split(name, "_")
	for index := 1; index < len(parts); index++ {
		if parts[index] != "" {
			parts[index] = strings.ToUpper(parts[index][:1]) + parts[index][1:]
		}
	}
	return strings.Join(parts, "")
}

func upperCamel(name string) string {
	camel := jsonName(name)
	return strings.ToUpper(camel[:1]) + camel[1:]
}

func itoa(value int) string {
	return strconv.Itoa(value)
}
