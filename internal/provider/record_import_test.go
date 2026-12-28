package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseImportID(t *testing.T) {
	cases := []struct {
		name     string
		id       string
		expected importID
		refused  bool
	}{
		{
			name:     "a record ID",
			id:       "example.com/abc",
			expected: importID{zone: "example.com", recordID: "abc"},
		},
		{
			name: "a name and a type",
			id:   "example.com/www/A",
			expected: importID{
				zone:       "example.com",
				name:       "www",
				recordType: "A",
			},
		},
		{
			name: "a value",
			id:   "example.com/www/A/192.0.2.1",
			expected: importID{
				zone:       "example.com",
				name:       "www",
				recordType: "A",
				value:      "192.0.2.1",
			},
		},
		{
			name: "a value with slashes",
			id:   "example.com/www/TXT/a/b//c",
			expected: importID{
				zone:       "example.com",
				name:       "www",
				recordType: "TXT",
				value:      "a/b//c",
			},
		},
		{
			name: "the root by @",
			id:   "example.com/@/TXT",
			expected: importID{
				zone:       "example.com",
				name:       "@",
				recordType: "TXT",
			},
		},
		{
			name:     "an empty name",
			id:       "example.com//TXT",
			expected: importID{zone: "example.com", recordType: "TXT"},
		},
		{
			name:    "one part",
			id:      "example.com",
			refused: true,
		},
		{
			name:    "nothing",
			id:      "",
			refused: true,
		},
		{
			name:    "an empty zone",
			id:      "/www/A",
			refused: true,
		},
		{
			name:    "an empty type",
			id:      "example.com/www/",
			refused: true,
		},
		{
			name:    "an empty record ID",
			id:      "example.com/",
			refused: true,
		},
		{
			name:    "an empty value",
			id:      "example.com/www/TXT/",
			refused: true,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual, err := parseImportID(testCase.id)

			assert.Equal(t, testCase.expected, actual, "parseImportID(%q)", testCase.id)
			if testCase.refused {
				assert.ErrorContains(t, err, "zone/record-id, zone/name/type or zone/name/type/value", "parseImportID(%q)", testCase.id)
				return
			}
			assert.NoError(t, err, "parseImportID(%q)", testCase.id)
		})
	}
}
