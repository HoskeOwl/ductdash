package probe

import (
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
)

func TestParseHTTPCodes(t *testing.T) {
	tests := []struct {
		in      string
		match   []int
		noMatch []int
		err     string
	}{
		{in: "200-299", match: []int{200, 250, 299}, noMatch: []int{199, 300, 404}},
		{in: "200-209,301,302", match: []int{200, 209, 301, 302}, noMatch: []int{210, 300, 303}},
		{in: " 200 - 204 , 418 ", match: []int{204, 418}, noMatch: []int{205}},
		{in: "301", match: []int{301}, noMatch: []int{302}},
		{in: "*", match: []int{100, 200, 404, 503, 599}},
		{in: "200,*", match: []int{503}},
		{in: "500-500", match: []int{500}, noMatch: []int{501}},
		{in: "", err: "no codes"},
		{in: "200,", err: "empty item"},
		{in: "abc", err: "not an HTTP code"},
		{in: "20", err: "from 100 to 599. Fix 20"},
		{in: "2000", err: "from 100 to 599. Fix 2000"},
		{in: "099", err: "from 100 to 599. Fix 099"},
		{in: "600", err: "from 100 to 599. Fix 600"},
		{in: "300-200", err: "start is greater than the end"},
		{in: "200-", err: "not an HTTP code"},
		{in: "200-2x9", err: "not an HTTP code"},
	}
	for _, tt := range tests {
		c, err := ParseHTTPCodes(tt.in)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("ParseHTTPCodes(%q) = %v, ожидалась ошибка «%s»", tt.in, err, tt.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseHTTPCodes(%q): %v", tt.in, err)
			continue
		}
		for _, code := range tt.match {
			if !c.Match(code) {
				t.Errorf("%q не принял %d", tt.in, code)
			}
		}
		for _, code := range tt.noMatch {
			if c.Match(code) {
				t.Errorf("%q принял %d", tt.in, code)
			}
		}
	}
}

func TestParseGRPCCodes(t *testing.T) {
	tests := []struct {
		in      []string
		match   []codes.Code
		noMatch []codes.Code
		err     string
	}{
		{in: []string{"OK"}, match: []codes.Code{codes.OK}, noMatch: []codes.Code{codes.Unimplemented, codes.Unavailable}},
		{in: []string{"OK", "UNIMPLEMENTED"}, match: []codes.Code{codes.OK, codes.Unimplemented}, noMatch: []codes.Code{codes.NotFound}},
		{in: []string{"cancelled", " Unauthenticated "}, match: []codes.Code{codes.Canceled, codes.Unauthenticated}},
		{in: []string{"*"}, match: []codes.Code{codes.OK, codes.Unavailable, codes.DeadlineExceeded, codes.DataLoss}},
		{in: nil, err: "no codes"},
		{in: []string{"OK", "SERVING"}, err: "not a gRPC code"},
		{in: []string{"CANCELED"}, err: "not a gRPC code"}, // the specification has CANCELLED
	}
	for _, tt := range tests {
		c, err := ParseGRPCCodes(tt.in)
		if tt.err != "" {
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("ParseGRPCCodes(%q) = %v, ожидалась ошибка «%s»", tt.in, err, tt.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseGRPCCodes(%q): %v", tt.in, err)
			continue
		}
		for _, code := range tt.match {
			if !c.Match(code) {
				t.Errorf("%q не принял %v", tt.in, code)
			}
		}
		for _, code := range tt.noMatch {
			if c.Match(code) {
				t.Errorf("%q принял %v", tt.in, code)
			}
		}
	}
}

func TestGRPCCodeNames(t *testing.T) {
	if len(grpcNames) != 17 {
		t.Fatalf("кодов %d, ожидалось 17", len(grpcNames))
	}
	for i, n := range grpcNames {
		if int(n.code) != i || GRPCCodeName(n.code) != n.name {
			t.Errorf("код %d: %s", i, n.name)
		}
	}
}
