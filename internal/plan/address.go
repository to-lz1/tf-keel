package plan

import (
	"fmt"
	"strings"
)

// ModuleKey converts a module instance address such as
// `module.a["x"].module.b[0]` into its module call path ("a.b"), the key
// format used by .terraform/modules/modules.json. Instance keys are dropped
// because every instance of a module call shares the same source code.
func ModuleKey(addr string) (string, error) {
	if addr == "" {
		return "", nil
	}
	invalid := fmt.Errorf("invalid module address %q", addr)
	var names []string
	s := addr
	for {
		if !strings.HasPrefix(s, "module.") {
			return "", invalid
		}
		s = s[len("module."):]
		i := strings.IndexAny(s, ".[")
		if i < 0 {
			i = len(s)
		}
		if i == 0 {
			return "", invalid
		}
		names = append(names, s[:i])
		s = s[i:]
		if strings.HasPrefix(s, "[") {
			n := instanceKeyLen(s)
			if n == 0 {
				return "", invalid
			}
			s = s[n:]
		}
		if s == "" {
			return strings.Join(names, "."), nil
		}
		if s[0] != '.' {
			return "", invalid
		}
		s = s[1:]
	}
}

// instanceKeyLen returns the length of a leading `[0]` or `["key"]`
// (with backslash escapes inside the string), or 0 if malformed.
func instanceKeyLen(s string) int {
	if len(s) > 1 && s[1] == '"' {
		for i := 2; i < len(s); i++ {
			switch s[i] {
			case '\\':
				i++
			case '"':
				if i+1 < len(s) && s[i+1] == ']' {
					return i + 2
				}
				return 0
			}
		}
		return 0
	}
	j := strings.IndexByte(s, ']')
	if j < 2 {
		return 0
	}
	return j + 1
}
