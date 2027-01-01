package main

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// parseDefines extracts object-like C integer definitions.
func parseDefines(source string) (map[string]string, error) {
	source = stripCComments(source)
	lines := strings.Split(source, "\n")
	joined := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		for strings.HasSuffix(strings.TrimRight(line, " \t\r"), "\\") && i+1 < len(lines) {
			line = strings.TrimSuffix(strings.TrimRight(line, " \t\r"), "\\") + " " + lines[i+1]
			i++
		}
		joined = append(joined, line)
	}
	defines := make(map[string]string)
	for _, line := range joined {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#define") || (len(line) > 7 && !unicode.IsSpace(rune(line[7]))) {
			continue
		}
		rest := strings.TrimSpace(line[len("#define"):])
		if rest == "" {
			continue
		}
		i := 0
		for i < len(rest) && (rest[i] == '_' || rest[i] >= 'A' && rest[i] <= 'Z' || rest[i] >= 'a' && rest[i] <= 'z' || rest[i] >= '0' && rest[i] <= '9') {
			i++
		}
		name := rest[:i]
		if name == "" || i < len(rest) && rest[i] == '(' {
			continue
		}
		value := strings.TrimSpace(rest[i:])
		value = stripLineComment(value)
		if value != "" {
			value = strings.TrimSpace(value)
			if prior, exists := defines[name]; exists && prior != value {
				left, leftErr := parseInteger(prior)
				right, rightErr := parseInteger(value)
				if leftErr != nil || rightErr != nil || left != right {
					return nil, fmt.Errorf("conflicting definition for %s: %q vs %q", name, prior, value)
				}
			}
			defines[name] = value
		}
	}
	return defines, nil
}

// parseEnumValues reads integer enum members; expressions are deliberately skipped.
func parseEnumValues(source string) (map[string]uint64, error) {
	clean := maskCStringLiterals(stripCComments(source))
	blocks := regexp.MustCompile(`(?s)\benum(?:\s+[A-Za-z_]\w*)?\s*\{([^{}]*)\}\s*(?:[A-Za-z_]\w*)?\s*;`)
	member := regexp.MustCompile(`^([A-Za-z_]\w*)(?:\s*=\s*(.*))?$`)
	literal := regexp.MustCompile(`^(0[xX][0-9a-fA-F]+|[0-9]+)(?:[uU][lL]{0,2}|[lL]{1,2}[uU]?)?$`)
	values := make(map[string]uint64)
	for _, block := range blocks.FindAllStringSubmatch(clean, -1) {
		next, implicit := uint64(0), true
		for _, part := range strings.Split(block[1], ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			m := member.FindStringSubmatch(part)
			if m == nil {
				implicit = false
				continue
			}
			var value uint64
			if m[2] != "" {
				text := strings.TrimSpace(m[2])
				if !literal.MatchString(text) {
					implicit = false
					continue
				}
				for len(text) > 0 && strings.ContainsRune("uUlL", rune(text[len(text)-1])) {
					text = text[:len(text)-1]
				}
				base := 10
				if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
					base, text = 16, text[2:]
				}
				var err error
				value, err = strconv.ParseUint(text, base, 64)
				if err != nil {
					implicit = false
					continue
				}
			} else if implicit {
				value = next
			} else {
				continue
			}
			if prior, exists := values[m[1]]; exists && prior != value {
				return nil, fmt.Errorf("conflicting enum value for %s: 0x%x vs 0x%x", m[1], prior, value)
			}
			values[m[1]] = value
			implicit = value < math.MaxUint64
			if implicit {
				next = value + 1
			}
		}
	}
	return values, nil
}

func maskCStringLiterals(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inString {
			if ch == '\n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
		} else if ch == '"' {
			inString = true
			b.WriteByte(' ')
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func stripCComments(s string) string {
	var b strings.Builder
	inBlock, inString, escaped := false, false, false
	for i := 0; i < len(s); i++ {
		if inBlock {
			if i+1 < len(s) && s[i] == '*' && s[i+1] == '/' {
				inBlock = false
				i++
			} else if s[i] == '\n' {
				b.WriteByte('\n')
			}
			continue
		}
		if inString {
			b.WriteByte(s[i])
			if escaped {
				escaped = false
			} else if s[i] == '\\' {
				escaped = true
			} else if s[i] == '"' {
				inString = false
			}
			continue
		}
		if s[i] == '"' {
			inString = true
			b.WriteByte(s[i])
		} else if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			inBlock = true
			i++
		} else if i+1 < len(s) && s[i] == '/' && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func stripLineComment(s string) string {
	inString, escaped := false, false
	for i := 0; i+1 < len(s); i++ {
		if inString {
			if escaped {
				escaped = false
			} else if s[i] == '\\' {
				escaped = true
			} else if s[i] == '"' {
				inString = false
			}
			continue
		}
		if s[i] == '"' {
			inString = true
		} else if s[i:i+2] == "//" {
			return s[:i]
		}
	}
	return s
}

func resolveDefines(defs map[string]string) (map[string]uint64, error) {
	values := make(map[string]uint64)
	state := make(map[string]uint8)
	var resolve func(string, int) (uint64, error)
	resolve = func(name string, depth int) (uint64, error) {
		if depth > 256 {
			return 0, fmt.Errorf("constant %q exceeds resolution depth", name)
		}
		if state[name] == 2 {
			return values[name], nil
		}
		if state[name] == 1 {
			return 0, fmt.Errorf("circular constant reference involving %q", name)
		}
		expr, ok := defs[name]
		if !ok {
			return 0, fmt.Errorf("unknown identifier %q", name)
		}
		state[name] = 1
		v, err := evalExpression(expr, func(id string) (uint64, error) { return resolve(id, depth+1) })
		if err != nil {
			state[name] = 0
			return 0, fmt.Errorf("%s: %w", name, err)
		}
		state[name], values[name] = 2, v
		return v, nil
	}
	for name := range defs {
		if _, err := resolve(name, 0); err != nil {
			// Non-integer definitions are intentionally ignored until mapped.
			if strings.Contains(defs[name], "\"") {
				continue
			}
			return nil, err
		}
	}
	return values, nil
}
