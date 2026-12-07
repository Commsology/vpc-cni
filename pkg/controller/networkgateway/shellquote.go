package networkgateway

import "strings"

// shq quotes s as a single POSIX shell word. Single quotes keep every
// character literal, so the only one needing care is the single quote itself.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
