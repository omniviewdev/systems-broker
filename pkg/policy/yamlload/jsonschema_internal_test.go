package yamlload

import (
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// TestSchemaRequiredFieldsExist keeps the required-field list in step with
// the protobuf schema: every listed message and field must exist.
func TestSchemaRequiredFieldsExist(t *testing.T) {
	t.Parallel()
	messages := pb.File_broker_policy_v1alpha1_policy_proto.Messages()
	for name, fields := range requiredFields() {
		message := messages.ByName(name)
		if message == nil {
			t.Errorf("message %s does not exist", name)
			continue
		}
		for _, field := range fields {
			if message.Fields().ByName(field) == nil {
				t.Errorf("field %s.%s does not exist", name, field)
			}
		}
	}
}
