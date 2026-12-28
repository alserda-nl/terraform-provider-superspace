package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

// validate returns an error for each value of the model the API would refuse or change, on that
// attribute's path. A value Terraform does not know yet is skipped.
func (m recordModel) validate() diag.Diagnostics {
	var diagnostics diag.Diagnostics
	if m.Type.IsUnknown() {
		return diagnostics
	}

	if _, ok := recordTypeOf(m.Type.ValueString()); !ok {
		diagnostics.AddAttributeError(
			path.Root("type"),
			"Unknown record type",
			fmt.Sprintf("%q is none of %s, in capitals.", m.Type.ValueString(), typeNames()),
		)
	}

	return diagnostics
}
