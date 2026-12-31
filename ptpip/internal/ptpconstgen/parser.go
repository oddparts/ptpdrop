package main

import (
	"fmt"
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
			defines[name] = strings.TrimSpace(value)
		}
	}
	return defines, nil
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
