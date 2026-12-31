package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type exprParser struct {
	tokens []string
	pos    int
	lookup func(string) (uint64, error)
}

func evalExpression(s string, lookup func(string) (uint64, error)) (uint64, error) {
	p := &exprParser{tokens: tokenize(s), lookup: lookup}
	if len(p.tokens) == 0 {
		return 0, fmt.Errorf("empty integer expression")
	}
	v, err := p.parseOr()
	if err != nil {
		return 0, err
	}
	if p.pos != len(p.tokens) {
		return 0, fmt.Errorf("unexpected token %q", p.tokens[p.pos])
	}
	return v, nil
}

func tokenize(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		if unicode.IsSpace(rune(s[i])) {
			i++
			continue
		}
		if i+1 < len(s) && (s[i:i+2] == "<<" || s[i:i+2] == ">>") {
			out = append(out, s[i:i+2])
			i += 2
			continue
		}
		if strings.ContainsRune("|&^+-~()", rune(s[i])) {
			out = append(out, s[i:i+1])
			i++
			continue
		}
		start := i
		for i < len(s) && (unicode.IsLetter(rune(s[i])) || unicode.IsDigit(rune(s[i])) || s[i] == '_') {
			i++
		}
		if start == i {
			out = append(out, s[i:i+1])
			i++
		} else {
			out = append(out, s[start:i])
		}
	}
	return out
}

func (p *exprParser) take(want string) bool {
	if p.pos < len(p.tokens) && p.tokens[p.pos] == want {
		p.pos++
		return true
	}
	return false
}

func (p *exprParser) parseOr() (uint64, error) {
	v, err := p.parseXor()
	for err == nil && p.take("|") {
		var rhs uint64
		rhs, err = p.parseXor()
		v |= rhs
	}
	return v, err
}

func (p *exprParser) parseXor() (uint64, error) {
	v, err := p.parseAnd()
	for err == nil && p.take("^") {
		var rhs uint64
		rhs, err = p.parseAnd()
		v ^= rhs
	}
	return v, err
}

func (p *exprParser) parseAnd() (uint64, error) {
	v, err := p.parseShift()
	for err == nil && p.take("&") {
		var rhs uint64
		rhs, err = p.parseShift()
		v &= rhs
	}
	return v, err
}

func (p *exprParser) parseShift() (uint64, error) {
	v, err := p.parseAdd()
	for err == nil {
		if p.take("<<") {
			shift, e := p.parseAdd()
			if e != nil {
				return 0, e
			}
			if shift >= 64 {
				return 0, fmt.Errorf("shift count %d out of range", shift)
			}
			v <<= shift
		} else if p.take(">>") {
			shift, e := p.parseAdd()
			if e != nil {
				return 0, e
			}
			if shift >= 64 {
				return 0, fmt.Errorf("shift count %d out of range", shift)
			}
			v >>= shift
		} else {
			break
		}
	}
	return v, err
}

func (p *exprParser) parseAdd() (uint64, error) {
	v, err := p.parseUnary()
	for err == nil {
		if p.take("+") {
			rhs, e := p.parseUnary()
			if e != nil {
				return 0, e
			}
			if ^uint64(0)-v < rhs {
				return 0, fmt.Errorf("integer overflow")
			}
			v += rhs
		} else if p.take("-") {
			rhs, e := p.parseUnary()
			if e != nil {
				return 0, e
			}
			if rhs > v {
				return 0, fmt.Errorf("negative integer result")
			}
			v -= rhs
		} else {
			break
		}
	}
	return v, err
}

func (p *exprParser) parseUnary() (uint64, error) {
	if p.take("~") {
		v, err := p.parseUnary()
		return ^v, err
	}
	if p.take("+") {
		return p.parseUnary()
	}
	if p.take("-") {
		return 0, fmt.Errorf("negative integer result")
	}
	return p.parsePrimary()
}

func (p *exprParser) parsePrimary() (uint64, error) {
	if p.take("(") {
		v, err := p.parseOr()
		if !p.take(")") && err == nil {
			return 0, fmt.Errorf("missing closing parenthesis")
		}
		return v, err
	}
	if p.pos >= len(p.tokens) {
		return 0, fmt.Errorf("unexpected end of expression")
	}
	t := p.tokens[p.pos]
	p.pos++
	if t[0] >= '0' && t[0] <= '9' {
		return parseInteger(t)
	}
	if t[0] == '"' {
		return 0, fmt.Errorf("string is not an integer")
	}
	return p.lookup(t)
}

func parseInteger(s string) (uint64, error) {
	s = strings.TrimRight(s, "uUlL")
	if s == "" {
		return 0, fmt.Errorf("invalid integer literal")
	}
	base := 10
	if len(s) > 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		base = 16
		s = s[2:]
	} else if len(s) > 1 && s[0] == '0' {
		base = 8
	}
	v, err := strconv.ParseUint(s, base, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid integer literal %q: %w", s, err)
	}
	return v, nil
}
