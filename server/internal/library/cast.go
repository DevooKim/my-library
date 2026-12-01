package library

import "strings"

// cleanCast drops empty and repeated names and keeps the first five.
func cleanCast(names []string) []string {
	out := make([]string, 0, 5)
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if out = append(out, n); len(out) == 5 {
			break
		}
	}
	return out
}

// CleanCast is cleanCast for other packages (CSV import).
func CleanCast(names []string) []string { return cleanCast(names) }
