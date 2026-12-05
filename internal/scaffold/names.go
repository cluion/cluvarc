package scaffold

import (
	"fmt"
	"go/token"
	"regexp"
	"strings"
	"unicode"
)

// names are the forms of a generated item's name that templates use.
type names struct {
	Package string // the module's package name, such as billing
	Name    string // exported Go name, such as UserProfile
	Lower   string // unexported Go name, such as userProfile
	Snake   string // file and table name, such as user_profile
	Kebab   string // URL path, such as user-profile
	Words   string // prose, such as user profile
}

var namePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// newNames splits name into words at underscores, hyphens and case changes, keeping acronyms such as HTTP together.
// A trailing suffix word, such as Controller in UserController, is dropped.
func newNames(name, suffix string) (names, error) {
	if !namePattern.MatchString(name) {
		return names{}, fmt.Errorf("invalid name %q: use letters, digits, underscores and hyphens, starting with a letter", name)
	}
	ws := words(name)
	if n := len(ws); n > 1 && suffix != "" && strings.EqualFold(ws[n-1], suffix) {
		ws = ws[:n-1]
	}
	var n names
	for i, w := range ws {
		lower := strings.ToLower(w)
		exported := w
		if strings.ToUpper(w) != w {
			exported = strings.ToUpper(w[:1]) + lower[1:]
		}
		n.Name += exported
		if i == 0 {
			n.Lower = lower
		} else {
			n.Lower += exported
		}
	}
	lower := make([]string, len(ws))
	for i, w := range ws {
		lower[i] = strings.ToLower(w)
	}
	n.Snake = strings.Join(lower, "_")
	n.Kebab = strings.Join(lower, "-")
	n.Words = strings.Join(lower, " ")
	return n, nil
}

// reservedPackages are names the go command gives a meaning, so modules/<name> would not build or not be found.
var reservedPackages = map[string]bool{"main": true, "init": true, "internal": true, "vendor": true, "testdata": true}

// packageName returns the package and module ID for a module name, such as orderitem for OrderItem or order_item.
func packageName(module string) (string, error) {
	n, err := newNames(module, "")
	if err != nil {
		return "", err
	}
	pkg := strings.ReplaceAll(n.Snake, "_", "")
	if token.IsKeyword(pkg) {
		return "", fmt.Errorf("invalid module name %q: %s is a Go keyword", module, pkg)
	}
	if reservedPackages[pkg] {
		return "", fmt.Errorf("invalid module name %q: the go command treats a %s package or directory specially", module, pkg)
	}
	return pkg, nil
}

func words(s string) []string {
	var ws []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '-' }) {
		rs := []rune(part)
		start := 0
		for i := 1; i < len(rs); i++ {
			// A word starts at an upper-case letter after a lower-case one or a digit, or before a lower-case one, as in HTTP|Client.
			if unicode.IsUpper(rs[i]) && (!unicode.IsUpper(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
				ws = append(ws, string(rs[start:i]))
				start = i
			}
		}
		ws = append(ws, string(rs[start:]))
	}
	return ws
}
