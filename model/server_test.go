package model

import (
	"slices"
	"testing"
)

func TestGetHosts(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		want        []string
	}{
		{name: "empty"},
		{name: "only separators", input: ", \t,,"},
		{name: "single", input: "example.org", want: []string{"example.org"}},
		{name: "leading separators", input: ", \t, example.org ,", want: []string{"example.org"}},
		{
			name:  "trim and deduplicate in order",
			input: " 152.175.38.13, , 2405:84c0:8012:c00::,152.175.38.13,\texample.org ,2405:84c0:8012:c00::,",
			want:  []string{"152.175.38.13", "2405:84c0:8012:c00::", "example.org"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetHosts(tt.input); !slices.Equal(got, tt.want) {
				t.Fatalf("GetHosts(%q) = %q, want %q", tt.input, got, tt.want)
			}
			var first string
			if len(tt.want) > 0 {
				first = tt.want[0]
			}
			if got := GetFirstHost(tt.input); got != first {
				t.Errorf("GetFirstHost(%q) = %q, want %q", tt.input, got, first)
			}
		})
	}
}
