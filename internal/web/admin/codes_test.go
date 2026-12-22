package admin

import (
	"net/url"
	"slices"
	"testing"
)

func TestCodesRoundTrip(t *testing.T) {
	tests := []struct {
		in    string
		boxes []string
		other string
		out   string
	}{
		{"200-299", []string{"200-299"}, "", "200-299"},
		{"200-209,301", []string{"301"}, "200-209", "200-209,301"},
		{"301, 200 - 299,404", []string{"301", "200-299", "404"}, "", "200-299,301,404"},
		{"418,500-510", nil, "418,500-510", "418,500-510"},
		{"200-1999", nil, "200-1999", "200-1999"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			boxes, other := splitCodes(tt.in)
			if !slices.Equal(boxes, tt.boxes) || other != tt.other {
				t.Fatalf("галочки %v, остаток %q", boxes, other)
			}
			if got := joinCodes(&Form{Values: url.Values{"code": boxes, "codes": {other}}}); got != tt.out {
				t.Errorf("собрано %q, нужно %q", got, tt.out)
			}
		})
	}
	// A code inside a checked class is redundant.
	if got := joinCodes(&Form{Values: url.Values{"code": {"200", "200-299", "301"}}}); got != "200-299,301" {
		t.Errorf("класс и код: %q", got)
	}
}
