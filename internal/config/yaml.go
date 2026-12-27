// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
// Package config loads InfoHub YAML configuration and local settings overrides.
package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ParseYAML parses a YAML document whose root is a mapping (or empty).
// Supports comments, nested block maps, block sequences, flow [...]/{...},
// single/double-quoted and plain strings, ints, floats, bools, and nulls.
func ParseYAML(data []byte) (map[string]any, error) {
	p := newYAMLParser(string(data))
	val, err := p.parseDoc()
	if err != nil {
		return nil, err
	}
	if val == nil {
		return map[string]any{}, nil
	}
	m, ok := val.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("yaml: root must be a mapping, got %T", val)
	}
	return m, nil
}

// ParseYAMLValue parses an arbitrary YAML value (for tests and helpers).
func ParseYAMLValue(text string) (any, error) {
	p := newYAMLParser(text)
	return p.parseDoc()
}

type yamlLine struct {
	num    int
	indent int
	text   string // trimmed of leading spaces and trailing comment/space
}

type yamlParser struct {
	lines []yamlLine
	pos   int
}

func newYAMLParser(src string) *yamlParser {
	src = strings.TrimPrefix(src, "\uFEFF")
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	raw := strings.Split(src, "\n")
	lines := make([]yamlLine, 0, len(raw))
	for i, line := range raw {
		indent := 0
		for indent < len(line) && line[indent] == ' ' {
			indent++
		}
		if indent >= len(line) || line[indent] == '#' {
			continue
		}
		trimmed := strings.TrimSpace(line[indent:])
		if trimmed == "---" || trimmed == "..." {
			continue
		}
		lines = append(lines, yamlLine{num: i + 1, indent: indent, text: line[indent:]})
	}
	return &yamlParser{lines: lines}
}

func (p *yamlParser) parseDoc() (any, error) {
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	return p.parseBlock(p.lines[p.pos].indent)
}

func (p *yamlParser) parseBlock(minIndent int) (any, error) {
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	ln := p.lines[p.pos]
	if ln.indent < minIndent {
		return nil, nil
	}
	clean := stripComment(ln.text)
	if isSeqItem(clean) {
		return p.parseSeq(ln.indent)
	}
	if _, _, ok := splitMapLine(clean); ok {
		return p.parseMap(ln.indent)
	}
	if strings.HasPrefix(clean, "[") || strings.HasPrefix(clean, "{") {
		return p.parseFlowFromLines(ln.indent)
	}
	p.pos++
	return parseScalar(clean)
}

func (p *yamlParser) parseSeq(seqIndent int) ([]any, error) {
	out := []any{}
	for p.pos < len(p.lines) {
		ln := p.lines[p.pos]
		if ln.indent < seqIndent {
			break
		}
		if ln.indent > seqIndent {
			return nil, fmt.Errorf("yaml line %d: unexpected indentation %d in sequence (expected %d)", ln.num, ln.indent, seqIndent)
		}
		clean := stripComment(ln.text)
		if !isSeqItem(clean) {
			break
		}
		afterDash := clean[1:]
		spaceCount := 0
		for spaceCount < len(afterDash) && afterDash[spaceCount] == ' ' {
			spaceCount++
		}
		rest := strings.TrimSpace(afterDash[spaceCount:])
		p.pos++
		if rest == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > seqIndent {
				v, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			} else {
				out = append(out, nil)
			}
			continue
		}
		if k, vStr, ok := splitMapLine(rest); ok {
			itemIndent := seqIndent + 1 + spaceCount
			m := map[string]any{}
			v, err := p.parseInlineOrChild(vStr, itemIndent, ln.num)
			if err != nil {
				return nil, err
			}
			m[k] = v
			for p.pos < len(p.lines) && p.lines[p.pos].indent >= itemIndent {
				sub := p.lines[p.pos]
				if sub.indent > itemIndent {
					return nil, fmt.Errorf("yaml line %d: unexpected indentation %d in sequence map", sub.num, sub.indent)
				}
				subClean := stripComment(sub.text)
				sk, svStr, sok := splitMapLine(subClean)
				if !sok {
					break
				}
				p.pos++
				sv, err := p.parseInlineOrChild(svStr, itemIndent, sub.num)
				if err != nil {
					return nil, err
				}
				m[sk] = sv
			}
			out = append(out, m)
			continue
		}
		if strings.HasPrefix(rest, "[") || strings.HasPrefix(rest, "{") {
			v, err := p.parseFlowInline(rest, ln.num)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		if isSeqItem(rest) {
			p.pos--
			orig := p.lines[p.pos]
			itemIndent := seqIndent + 1 + spaceCount
			p.lines[p.pos] = yamlLine{num: orig.num, indent: itemIndent, text: rest}
			v, err := p.parseSeq(itemIndent)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		v, err := parseScalar(rest)
		if err != nil {
			return nil, fmt.Errorf("yaml line %d: %w", ln.num, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func (p *yamlParser) parseMap(mapIndent int) (map[string]any, error) {
	out := map[string]any{}
	for p.pos < len(p.lines) {
		ln := p.lines[p.pos]
		if ln.indent < mapIndent {
			break
		}
		if ln.indent > mapIndent {
			return nil, fmt.Errorf("yaml line %d: unexpected indentation %d in mapping (expected %d)", ln.num, ln.indent, mapIndent)
		}
		clean := stripComment(ln.text)
		key, valStr, ok := splitMapLine(clean)
		if !ok {
			if isSeqItem(clean) {
				break
			}
			return nil, fmt.Errorf("yaml line %d: expected mapping entry, got %q", ln.num, clean)
		}
		p.pos++
		val, err := p.parseInlineOrChild(valStr, mapIndent, ln.num)
		if err != nil {
			return nil, err
		}
		out[key] = val
	}
	return out, nil
}

func (p *yamlParser) parseInlineOrChild(valStr string, parentIndent, lineNum int) (any, error) {
	if valStr == "" {
		if p.pos < len(p.lines) {
			next := p.lines[p.pos]
			if next.indent > parentIndent {
				return p.parseBlock(next.indent)
			}
			// YAML allows block sequences at the same indent as the mapping key.
			if next.indent == parentIndent && isSeqItem(stripComment(next.text)) {
				return p.parseSeq(next.indent)
			}
		}
		return nil, nil
	}
	if strings.HasPrefix(valStr, "[") || strings.HasPrefix(valStr, "{") {
		return p.parseFlowInline(valStr, lineNum)
	}
	v, err := parseScalar(valStr)
	if err != nil {
		return nil, fmt.Errorf("yaml line %d: %w", lineNum, err)
	}
	return v, nil
}

func (p *yamlParser) parseFlowFromLines(minIndent int) (any, error) {
	start := p.lines[p.pos]
	var sb strings.Builder
	sb.WriteString(stripComment(start.text))
	p.pos++
	for !flowBalanced(sb.String()) && p.pos < len(p.lines) {
		sb.WriteByte(' ')
		sb.WriteString(stripComment(p.lines[p.pos].text))
		p.pos++
	}
	val, rest, err := parseFlowValue(sb.String(), start.num)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(rest) != "" {
		return nil, fmt.Errorf("yaml line %d: trailing text after flow value: %q", start.num, rest)
	}
	_ = minIndent
	return val, nil
}

func (p *yamlParser) parseFlowInline(first string, lineNum int) (any, error) {
	var sb strings.Builder
	sb.WriteString(first)
	for !flowBalanced(sb.String()) && p.pos < len(p.lines) {
		sb.WriteByte(' ')
		sb.WriteString(stripComment(p.lines[p.pos].text))
		p.pos++
	}
	val, rest, err := parseFlowValue(sb.String(), lineNum)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(rest) != "" {
		return nil, fmt.Errorf("yaml line %d: trailing text after flow value: %q", lineNum, rest)
	}
	return val, nil
}

func isSeqItem(s string) bool {
	return s == "-" || strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "-\t")
}

// stripComment removes an unquoted YAML comment (starting with # at line start
// or after whitespace) and trims trailing whitespace.
func stripComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '"' {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				quote = 0
			}
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

// splitMapLine splits "key: value" where ':' is followed by space, tab, or EOL.
func splitMapLine(s string) (key, val string, ok bool) {
	if s == "" || strings.HasPrefix(s, "[") || strings.HasPrefix(s, "{") || isSeqItem(s) {
		return "", "", false
	}
	if s[0] == '"' || s[0] == '\'' {
		k, rest, err := readQuoted(s)
		if err != nil {
			return "", "", false
		}
		rest = strings.TrimLeft(rest, " \t")
		if len(rest) == 0 || rest[0] != ':' {
			return "", "", false
		}
		if len(rest) > 1 && rest[1] != ' ' && rest[1] != '\t' {
			return "", "", false
		}
		return k, strings.TrimSpace(rest[1:]), true
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			k := strings.TrimSpace(s[:i])
			if k == "" {
				return "", "", false
			}
			return k, strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func flowBalanced(s string) bool {
	var quote byte
	depth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '"' {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				quote = 0
			}
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		}
	}
	return depth <= 0 && quote == 0
}

func parseFlowValue(s string, lineNum int) (any, string, error) {
	s = strings.TrimLeft(s, " \t\n")
	if s == "" {
		return nil, "", fmt.Errorf("yaml line %d: unexpected end of flow value", lineNum)
	}
	switch s[0] {
	case '[':
		return parseFlowSeq(s, lineNum)
	case '{':
		return parseFlowMap(s, lineNum)
	case '"', '\'':
		str, rest, err := readQuoted(s)
		if err != nil {
			return nil, "", fmt.Errorf("yaml line %d: %w", lineNum, err)
		}
		return str, rest, nil
	default:
		end := 0
		for end < len(s) && s[end] != ',' && s[end] != ']' && s[end] != '}' {
			end++
		}
		raw := strings.TrimSpace(s[:end])
		v, err := parseScalar(raw)
		if err != nil {
			return nil, "", fmt.Errorf("yaml line %d: %w", lineNum, err)
		}
		return v, s[end:], nil
	}
}

func parseFlowSeq(s string, lineNum int) ([]any, string, error) {
	s = s[1:] // skip '['
	out := []any{}
	for {
		s = strings.TrimLeft(s, " \t\n")
		if s == "" {
			return nil, "", fmt.Errorf("yaml line %d: unclosed '['", lineNum)
		}
		if s[0] == ']' {
			return out, s[1:], nil
		}
		v, rest, err := parseFlowValue(s, lineNum)
		if err != nil {
			return nil, "", err
		}
		out = append(out, v)
		s = strings.TrimLeft(rest, " \t\n")
		if s == "" {
			return nil, "", fmt.Errorf("yaml line %d: unclosed '['", lineNum)
		}
		if s[0] == ',' {
			s = s[1:]
			continue
		}
		if s[0] == ']' {
			return out, s[1:], nil
		}
		return nil, "", fmt.Errorf("yaml line %d: expected ',' or ']' in flow sequence, got %q", lineNum, s)
	}
}

func parseFlowMap(s string, lineNum int) (map[string]any, string, error) {
	s = s[1:] // skip '{'
	out := map[string]any{}
	for {
		s = strings.TrimLeft(s, " \t\n")
		if s == "" {
			return nil, "", fmt.Errorf("yaml line %d: unclosed '{'", lineNum)
		}
		if s[0] == '}' {
			return out, s[1:], nil
		}
		var key string
		var rest string
		if s[0] == '"' || s[0] == '\'' {
			var err error
			key, rest, err = readQuoted(s)
			if err != nil {
				return nil, "", fmt.Errorf("yaml line %d: %w", lineNum, err)
			}
			rest = strings.TrimLeft(rest, " \t\n")
			if rest == "" || rest[0] != ':' {
				return nil, "", fmt.Errorf("yaml line %d: expected ':' after quoted key", lineNum)
			}
			rest = rest[1:]
		} else {
			idx := -1
			for i := 0; i < len(s); i++ {
				if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' || s[i+1] == ',' || s[i+1] == '}') {
					idx = i
					break
				}
			}
			if idx < 0 {
				return nil, "", fmt.Errorf("yaml line %d: expected ':' in flow map near %q", lineNum, s)
			}
			key = strings.TrimSpace(s[:idx])
			rest = s[idx+1:]
		}
		rest = strings.TrimLeft(rest, " \t\n")
		var val any
		if rest != "" && (rest[0] == ',' || rest[0] == '}') {
			val = nil
		} else {
			var err error
			val, rest, err = parseFlowValue(rest, lineNum)
			if err != nil {
				return nil, "", err
			}
		}
		out[key] = val
		s = strings.TrimLeft(rest, " \t\n")
		if s == "" {
			return nil, "", fmt.Errorf("yaml line %d: unclosed '{'", lineNum)
		}
		if s[0] == ',' {
			s = s[1:]
			continue
		}
		if s[0] == '}' {
			return out, s[1:], nil
		}
		return nil, "", fmt.Errorf("yaml line %d: expected ',' or '}' in flow map, got %q", lineNum, s)
	}
}

func readQuoted(s string) (string, string, error) {
	if len(s) < 2 {
		return "", "", fmt.Errorf("unterminated quote")
	}
	if s[0] == '\'' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String(), s[i+1:], nil
			}
			b.WriteByte(s[i])
		}
		return "", "", fmt.Errorf("unterminated single-quoted string")
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return b.String(), s[i+1:], nil
		}
		if c == '\\' {
			i++
			if i >= len(s) {
				return "", "", fmt.Errorf("unterminated escape sequence")
			}
			switch s[i] {
			case '"', '\\', '/':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case '0':
				b.WriteByte(0)
			case 'u':
				if i+4 >= len(s) {
					return "", "", fmt.Errorf("invalid \\u escape")
				}
				r, err := strconv.ParseUint(s[i+1:i+5], 16, 32)
				if err != nil {
					return "", "", fmt.Errorf("invalid \\u escape: %w", err)
				}
				i += 4
				if utf16.IsSurrogate(rune(r)) && i+6 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
					r2, err2 := strconv.ParseUint(s[i+3:i+7], 16, 32)
					if err2 == nil {
						b.WriteRune(utf16.DecodeRune(rune(r), rune(r2)))
						i += 6
						continue
					}
				}
				b.WriteRune(rune(r))
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(c)
	}
	return "", "", fmt.Errorf("unterminated double-quoted string")
}

func parseScalar(s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if s[0] == '"' || s[0] == '\'' {
		str, rest, err := readQuoted(s)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(rest) != "" {
			return nil, fmt.Errorf("unexpected trailing text %q after quoted scalar", rest)
		}
		return str, nil
	}
	lower := strings.ToLower(s)
	switch lower {
	case "null", "~":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	case ".inf", "+.inf":
		return math.Inf(1), nil
	case "-.inf":
		return math.Inf(-1), nil
	case ".nan":
		return math.NaN(), nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		if n, err := strconv.ParseInt(s[2:], 16, 64); err == nil {
			return n, nil
		}
	}
	if strings.ContainsAny(s, ".eE") {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, nil
		}
	}
	return s, nil
}
