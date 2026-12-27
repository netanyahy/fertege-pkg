package main

import (
	"regexp"
	"strings"
)

var versionParts = regexp.MustCompile(`[0-9]+|[a-z]+|~`)

func numeric(s string) bool { return len(s) > 0 && s[0] >= '0' && s[0] <= '9' }

// Compare digit runs without overflowing on long timestamps.
func compareNumber(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

func prerelease(s string) bool {
	switch s {
	case "~", "dev", "alpha", "beta", "pre", "rc":
		return true
	}
	return false
}

func compareRelease(a, b string) int {
	x, y := versionParts.FindAllString(a, -1), versionParts.FindAllString(b, -1)
	for len(x) > 0 && len(y) > 0 {
		l, r := x[0], y[0]
		x, y = x[1:], y[1:]
		if l == r {
			continue
		}
		if l == "~" {
			return -1
		}
		if r == "~" {
			return 1
		}
		if numeric(l) && numeric(r) {
			if c := compareNumber(l, r); c != 0 {
				return c
			}
			continue
		}
		if numeric(l) {
			return 1
		}
		if numeric(r) {
			return -1
		}
		return strings.Compare(l, r)
	}
	if len(x) > 0 && prerelease(x[0]) {
		return -1
	}
	if len(y) > 0 && prerelease(y[0]) {
		return 1
	}
	return len(x) - len(y)
}

func splitBuild(v string) (string, string) {
	v = strings.ToLower(v)
	if i := strings.LastIndexByte(v, '-'); i > 0 && numeric(v[i+1:]) {
		return v[:i], v[i+1:]
	}
	return v, "0"
}

func buildNumber(build string) string {
	for i, c := range build {
		if c < '0' || c > '9' {
			return build[:i]
		}
	}
	return build
}

func newer(candidate, current string) bool {
	if candidate == current || candidate == "" {
		return false
	}
	if current == "empty record" || current == "" {
		return true
	}
	a, ab := splitBuild(candidate)
	b, bb := splitBuild(current)
	// Git hashes have no chronological order. WCL increments the build instead.
	if !(strings.HasPrefix(a, "git.") && strings.HasPrefix(b, "git.")) {
		if c := compareRelease(a, b); c != 0 {
			return c > 0
		}
	}
	return compareNumber(buildNumber(ab), buildNumber(bb)) > 0
}
