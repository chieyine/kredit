package bankdebit

import "strings"

// PathSegment reports whether a reference can be one segment of a provider URL.
// url.PathEscape leaves "." and ".." alone, and either would address a
// different resource.
func PathSegment(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value && value != "." && value != ".." && !strings.ContainsAny(value, "/\\?#\x00\r\n")
}
