package config

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// StatusCodes lists accepted HTTP status codes. In YAML each entry is a code
// or a range: [200-299, 401].
type StatusCodes []int

// UnmarshalYAML expands ranges into codes.
func (s *StatusCodes) UnmarshalYAML(node *yaml.Node) error {
	var entries []string
	if err := node.Decode(&entries); err != nil {
		return fmt.Errorf("expected_status must be a list of codes or ranges: %w", err)
	}
	var codes StatusCodes
	for _, entry := range entries {
		lo, hi, err := ParseStatusRange(entry)
		if err != nil {
			return fmt.Errorf("line %d: expected_status: %w", node.Line, err)
		}
		for code := lo; code <= hi; code++ {
			codes = append(codes, code)
		}
	}
	*s = codes
	return nil
}

// ParseStatusRange parses "404" or "200-299" into an inclusive range of
// valid HTTP status codes.
func ParseStatusRange(entry string) (lo, hi int, err error) {
	entry = strings.TrimSpace(entry)
	from, to, isRange := strings.Cut(entry, "-")
	lo, err = strconv.Atoi(strings.TrimSpace(from))
	hi = lo
	if err == nil && isRange {
		hi, err = strconv.Atoi(strings.TrimSpace(to))
	}
	if err != nil || lo < 100 || hi > 599 || lo > hi {
		return 0, 0, fmt.Errorf("%q is not a status code (100-599) or a range such as 200-299", entry)
	}
	return lo, hi, nil
}
