package probe

import (
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"

	"github.com/HoskeOwl/ductdash/internal/i18n"
)

// AnyCode is "Any code" and "All codes": any server response matches.
const AnyCode = "*"

// HTTPCodes holds parsed HTTP success codes: ranges like 200-209,301,302 or "*".
type HTTPCodes struct {
	any    bool
	ranges [][2]int
}

// ParseHTTPCodes parses a string of success codes. An empty string is an error: the caller
// supplies the default value.
func ParseHTTPCodes(s string) (HTTPCodes, error) {
	var c HTTPCodes
	if strings.TrimSpace(s) == "" {
		return c, i18n.M("no codes specified")
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return HTTPCodes{}, i18n.M("empty item in the code list")
		}
		if part == AnyCode {
			c.any = true
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := parseHTTPCode(strings.TrimSpace(lo))
		if err != nil {
			return HTTPCodes{}, err
		}
		b := a
		if isRange {
			if b, err = parseHTTPCode(strings.TrimSpace(hi)); err != nil {
				return HTTPCodes{}, err
			}
			if a > b {
				return HTTPCodes{}, i18n.M("in the range {from}-{to} the start is greater than the end", "from", a, "to", b)
			}
		}
		c.ranges = append(c.ranges, [2]int{a, b})
	}
	return c, nil
}

func parseHTTPCode(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, i18n.M("“{code}” is not an HTTP code: it must have three digits", "code", s)
	}
	if n < 100 || n > 599 || len(s) != 3 {
		return 0, i18n.M("codes range from 100 to 599. Fix {code}", "code", s)
	}
	return n, nil
}

// Match reports whether the response code is one of the success codes.
func (c HTTPCodes) Match(code int) bool {
	if c.any {
		return true
	}
	for _, r := range c.ranges {
		if code >= r[0] && code <= r[1] {
			return true
		}
	}
	return false
}

// grpcNames are the 17 standard gRPC codes as spelled in the specification.
var grpcNames = []struct {
	name string
	code codes.Code
}{
	{"OK", codes.OK},
	{"CANCELLED", codes.Canceled},
	{"UNKNOWN", codes.Unknown},
	{"INVALID_ARGUMENT", codes.InvalidArgument},
	{"DEADLINE_EXCEEDED", codes.DeadlineExceeded},
	{"NOT_FOUND", codes.NotFound},
	{"ALREADY_EXISTS", codes.AlreadyExists},
	{"PERMISSION_DENIED", codes.PermissionDenied},
	{"RESOURCE_EXHAUSTED", codes.ResourceExhausted},
	{"FAILED_PRECONDITION", codes.FailedPrecondition},
	{"ABORTED", codes.Aborted},
	{"OUT_OF_RANGE", codes.OutOfRange},
	{"UNIMPLEMENTED", codes.Unimplemented},
	{"INTERNAL", codes.Internal},
	{"UNAVAILABLE", codes.Unavailable},
	{"DATA_LOSS", codes.DataLoss},
	{"UNAUTHENTICATED", codes.Unauthenticated},
}

// GRPCCodeName returns the code name as spelled in the specification: UNAVAILABLE, CANCELLED.
func GRPCCodeName(c codes.Code) string {
	for _, n := range grpcNames {
		if n.code == c {
			return n.name
		}
	}
	return "CODE_" + strconv.Itoa(int(c))
}

// GRPCCodes is a set of gRPC success codes.
type GRPCCodes struct {
	any bool
	set map[codes.Code]bool
}

// ParseGRPCCodes checks the code names. An empty list is an error: the caller
// supplies the default value.
func ParseGRPCCodes(names []string) (GRPCCodes, error) {
	c := GRPCCodes{set: map[codes.Code]bool{}}
	if len(names) == 0 {
		return c, i18n.M("no codes specified")
	}
next:
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == AnyCode {
			c.any = true
			continue
		}
		for _, g := range grpcNames {
			if strings.EqualFold(n, g.name) {
				c.set[g.code] = true
				continue next
			}
		}
		return GRPCCodes{}, i18n.M("“{code}” is not a gRPC code", "code", n)
	}
	return c, nil
}

// Match reports whether the call status is one of the success codes.
func (c GRPCCodes) Match(code codes.Code) bool {
	return c.any || c.set[code]
}

// GRPCCodeNames returns the names of all gRPC codes ordered by number.
func GRPCCodeNames() []string {
	out := make([]string, len(grpcNames))
	for i, n := range grpcNames {
		out[i] = n.name
	}
	return out
}
