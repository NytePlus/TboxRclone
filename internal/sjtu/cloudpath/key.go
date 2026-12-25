// Package cloudpath supplies conservative comparison keys for SJTU's
// case-insensitive namespace. It never rewrites a path sent to the service.
package cloudpath

import (
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Key makes aliases conflict while leaving write authorization and receipt
// checks exact. Fold handles non-ASCII cases that lowercasing alone misses.
func Key(p string) string {
	return norm.NFC.String(cases.Fold().String(p))
}

// ValidatePath accepts an empty account root or a relative cloud path.
func ValidatePath(p string) error {
	if p == "" {
		return nil
	}
	if !utf8.ValidString(p) || strings.ContainsAny(p, "\x00\\") {
		return errors.New("invalid path")
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." {
			return errors.New("invalid path segment")
		}
	}
	return nil
}

// PathWithinRoot reports whether a validated cloud path is the configured
// remote root or one of its descendants. An empty root never authorizes a
// write: callers must select an explicit remote directory.
func PathWithinRoot(root, p string) bool {
	if root == "" || ValidatePath(root) != nil || ValidatePath(p) != nil {
		return false
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

// Descendant excludes the protected root itself.
func Descendant(root, p string) bool { return root != p && PathWithinRoot(root, p) }
