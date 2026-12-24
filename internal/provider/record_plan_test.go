package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordSchema returns the resource's schema and the type of its values.
func recordSchema(t *testing.T) (schema.Schema, tftypes.Object) {
	t.Helper()

	resp := &resource.SchemaResponse{}
	newRecordResource().Schema(t.Context(), resource.SchemaRequest{}, resp)
	objectType, ok := resp.Schema.Type().TerraformType(t.Context()).(tftypes.Object)
	require.True(t, ok)

	return resp.Schema, objectType
}

func TestKeepSpelling(t *testing.T) {
	cases := []struct {
		name      string
		attribute string
		zone      tftypes.Value
		typeName  tftypes.Value
		noState   bool
		state     types.String
		planned   types.String
		expected  types.String
	}{
		{
			name:      "a zone in another spelling",
			attribute: "zone",
			state:     types.StringValue("example.com"),
			planned:   types.StringValue("Example.COM."),
			expected:  types.StringValue("example.com"),
		},
		{
			name:      "a name in another spelling",
			attribute: "name",
			state:     types.StringValue("www"),
			planned:   types.StringValue("WWW.example.com"),
			expected:  types.StringValue("www"),
		},
		{
			name:      "a value in another spelling",
			attribute: "value",
			state:     types.StringValue("target.example.org"),
			planned:   types.StringValue("Target.Example.org."),
			expected:  types.StringValue("target.example.org"),
		},
		{
			name:      "no state",
			attribute: "zone",
			noState:   true,
			state:     types.StringValue("example.com"),
			planned:   types.StringValue("Example.COM."),
			expected:  types.StringValue("Example.COM."),
		},
		{
			name:      "a null state value",
			attribute: "zone",
			state:     types.StringNull(),
			planned:   types.StringValue("Example.COM."),
			expected:  types.StringValue("Example.COM."),
		},
		{
			name:      "an unknown planned value",
			attribute: "value",
			state:     types.StringValue("target.example.org"),
			planned:   types.StringUnknown(),
			expected:  types.StringUnknown(),
		},
		{
			name:      "a name in an unknown zone",
			attribute: "name",
			zone:      tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			state:     types.StringValue("www"),
			planned:   types.StringValue("WWW"),
			expected:  types.StringValue("WWW"),
		},
		{
			name:      "a value of an unknown type",
			attribute: "value",
			typeName:  tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			state:     types.StringValue("target.example.org"),
			planned:   types.StringValue("Target.Example.org"),
			expected:  types.StringValue("Target.Example.org"),
		},
		{
			name:      "another zone",
			attribute: "zone",
			state:     types.StringValue("example.com"),
			planned:   types.StringValue("example.org"),
			expected:  types.StringValue("example.org"),
		},
		{
			name:      "another name",
			attribute: "name",
			state:     types.StringValue("www"),
			planned:   types.StringValue("mail"),
			expected:  types.StringValue("mail"),
		},
		{
			name:      "another value",
			attribute: "value",
			state:     types.StringValue("target.example.org"),
			planned:   types.StringValue("other.example.org"),
			expected:  types.StringValue("other.example.org"),
		},
	}

	recordsSchema, objectType := recordSchema(t)
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			configuration := map[string]tftypes.Value{"zone": text("example.com"), "type": text("CNAME")}
			if testCase.zone.Type() != nil {
				configuration["zone"] = testCase.zone
			}
			if testCase.typeName.Type() != nil {
				configuration["type"] = testCase.typeName
			}
			state := nullsBut(objectType, configuration)
			if testCase.noState {
				state = tftypes.NewValue(objectType, nil)
			}
			req := planmodifier.StringRequest{
				Path:       path.Root(testCase.attribute),
				Config:     tfsdk.Config{Schema: recordsSchema, Raw: nullsBut(objectType, configuration)},
				State:      tfsdk.State{Schema: recordsSchema, Raw: state},
				StateValue: testCase.state,
				PlanValue:  testCase.planned,
			}
			resp := &planmodifier.StringResponse{PlanValue: testCase.planned}
			attribute, ok := recordsSchema.Attributes[testCase.attribute].(schema.StringAttribute)
			require.True(t, ok)

			// The first modifier of each of the three is keepSpelling's.
			attribute.PlanModifiers[0].PlanModifyString(t.Context(), req, resp)

			assert.Equal(t, testCase.expected, resp.PlanValue, "%s planned from %s", testCase.attribute, testCase.planned)
		})
	}
}
