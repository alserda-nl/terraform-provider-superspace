package provider

import (
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/alserda-nl/go-superspace/models"
	"github.com/alserda-nl/go-superspace/normalize"
)

// The limits the API puts on numbers.
const (
	minTTL    = 30
	maxTTL    = 604799
	maxWeight = 100
)

// validate returns an error for each value of the model the API would refuse or change, on that
// attribute's path. A value Terraform does not know yet is skipped.
func (m recordModel) validate() diag.Diagnostics {
	var diagnostics diag.Diagnostics
	m.validateName(&diagnostics)
	m.validateTTL(&diagnostics)

	// What follows depends on the type.
	if m.Type.IsNull() || m.Type.IsUnknown() {
		return diagnostics
	}

	recordType, ok := recordTypeOf(m.Type.ValueString())
	if !ok {
		diagnostics.AddAttributeError(
			path.Root("type"),
			"Unknown record type",
			fmt.Sprintf("%q is none of %s, in capitals.", m.Type.ValueString(), typeNames()),
		)

		return diagnostics
	}

	m.validateValue(recordType, &diagnostics)
	// The fields the type has are the ones that are left of a record with all five.
	owned := models.Record{
		Type:     recordType,
		Priority: new(int),
		Weight:   new(int),
		Port:     new(int),
		Flags:    new(int),
		Tag:      new(string),
	}.OwnFields()
	validateField(&diagnostics, recordType, "priority", m.Priority, owned.Priority != nil)
	validateField(&diagnostics, recordType, "weight", m.Weight, owned.Weight != nil)
	validateField(&diagnostics, recordType, "port", m.Port, owned.Port != nil)
	validateField(&diagnostics, recordType, "flags", m.Flags, owned.Flags != nil)
	validateField(&diagnostics, recordType, "tag", m.Tag, owned.Tag != nil)

	// An unknown number is 0 here, and passes.
	if recordType == models.TypeSRV && m.Weight.ValueInt64() > maxWeight && m.Weight.ValueInt64() <= math.MaxInt32 {
		diagnostics.AddAttributeError(
			path.Root("weight"),
			"Invalid weight",
			fmt.Sprintf("A weight of %d is over %d.", m.Weight.ValueInt64(), maxWeight),
		)
	}

	return diagnostics
}

// validateName adds what normalize.Name refuses, once the zone and the name are known.
func (m recordModel) validateName(diagnostics *diag.Diagnostics) {
	if m.Zone.IsNull() || m.Zone.IsUnknown() || m.Name.IsNull() || m.Name.IsUnknown() {
		return
	}

	if _, err := normalize.Name(m.Zone.ValueString(), m.Name.ValueString()); err != nil {
		diagnostics.AddAttributeError(path.Root("name"), "Invalid name", err.Error())
	}
}

// validateTTL adds an error for a TTL the API refuses.
func (m recordModel) validateTTL(diagnostics *diag.Diagnostics) {
	if m.TTL.IsNull() || m.TTL.IsUnknown() {
		return
	}

	if ttl := m.TTL.ValueInt64(); ttl < minTTL || ttl > maxTTL {
		diagnostics.AddAttributeError(
			path.Root("ttl"),
			"Invalid TTL",
			fmt.Sprintf("A TTL of %d is outside %d to %d.", ttl, minTTL, maxTTL),
		)
	}
}

// validateValue adds an error for a value the API would refuse or change for a record of this type.
func (m recordModel) validateValue(recordType models.RecordType, diagnostics *diag.Diagnostics) {
	if m.Value.IsNull() || m.Value.IsUnknown() {
		return
	}

	if problem := valueProblem(recordType, m.Value.ValueString()); problem != "" {
		diagnostics.AddAttributeError(path.Root("value"), "Invalid value", problem)
	}
}

// valueProblem returns what is wrong with the value of a record of this type, or an empty text.
func valueProblem(recordType models.RecordType, value string) string {
	switch recordType {
	case models.TypeTXT:
		quoted := len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`)
		if quoted || value != strings.Trim(value, " \t\r\n") {
			return "A TXT value cannot start or end with a space, a tab or a line break, or stand between quotes: Superspace stores it without them."
		}
	case models.TypeA:
		if address, err := netip.ParseAddr(value); err != nil || !address.Is4() {
			return fmt.Sprintf("%q is not an IPv4 address.", value)
		}
	case models.TypeAAAA:
		if address, err := netip.ParseAddr(value); err != nil || !address.Is6() || address.Zone() != "" {
			return fmt.Sprintf("%q is not an IPv6 address without a zone.", value)
		}
	case models.TypeCNAME, models.TypeMX, models.TypeNS, models.TypeSRV:
		// "." alone stands for no host; which types take it is left to the API.
		if value != "." && !isHostName(normalize.Value(recordType, value)) {
			problem := fmt.Sprintf("%q is not a host name: it needs two labels or more, none of them empty, and no white space.", value)
			// A value as a zone file has it holds the numbers in front of the host.
			switch recordType {
			case models.TypeMX:
				return fmt.Sprintf("%s The priority goes in `priority`.", problem)
			case models.TypeSRV:
				return fmt.Sprintf("%s `priority`, `weight` and `port` go in their own arguments.", problem)
			}

			return problem
		}
	case models.TypeSVCB, models.TypeHTTPS:
		number, _, spaced := strings.Cut(value, " ")
		if _, err := strconv.ParseUint(number, 10, 16); err != nil || !spaced {
			return fmt.Sprintf("%q does not start with a number from 0 to 65535 and a space, as `1 . alpn=h2` does.", value)
		}
	case models.TypeTLSA:
		if len(strings.Fields(value)) != 4 {
			return fmt.Sprintf("%q is not the four parts of a TLSA value separated by spaces: usage, selector, matching type and data.", value)
		}
	}

	return ""
}

// isHostName reports whether host has two labels or more, none empty, and no white space.
func isHostName(host string) bool {
	labels := strings.Split(host, ".")

	return len(labels) >= 2 && !slices.Contains(labels, "") && !strings.ContainsFunc(host, unicode.IsSpace)
}

// validateField adds an error for an attribute that the type needs and lacks, or has and takes none of.
func validateField(diagnostics *diag.Diagnostics, recordType models.RecordType, attribute string, value attr.Value, takes bool) {
	// Zero for the tag, which is no number, and for a number that is null or unknown.
	number, _ := value.(types.Int64)

	switch {
	case takes && value.IsNull():
		diagnostics.AddAttributeError(
			path.Root(attribute),
			"Missing argument",
			fmt.Sprintf("A record of type %s needs %s.", recordType, attribute),
		)
	case !takes && !value.IsNull() && !value.IsUnknown():
		diagnostics.AddAttributeError(
			path.Root(attribute),
			"Unexpected argument",
			fmt.Sprintf("A record of type %s has no %s.", recordType, attribute),
		)
	// The client takes an int, which is 32 bits on some platforms.
	case takes && number.ValueInt64() > math.MaxInt32:
		diagnostics.AddAttributeError(
			path.Root(attribute),
			"Number too large",
			fmt.Sprintf("A %s of %d is more than the provider can send.", attribute, number.ValueInt64()),
		)
	}
}
