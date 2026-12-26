package machine

// The part of TOML the registry needs: enough to find table headers and keys,
// and to step over any value a newer recado might write. Editing the file in
// place keeps content this version does not know byte for byte.

import (
	"fmt"
	"strconv"
	"strings"
)

// statement is a blank line, a comment, a table header or a key and its value
// with every line that value spans.
type statement struct {
	line int // where it starts, from 1
	text string
}

// trimmed is the statement without its indentation, and on the first line
// without a UTF-8 byte order mark.
func (st statement) trimmed() string {
	s := st.text
	if st.line == 1 {
		s = strings.TrimPrefix(s, "\ufeff")
	}
	return strings.TrimSpace(s)
}

// statements splits data without dropping a byte. On error the last statement
// is the one at fault.
func statements(data string) ([]statement, error) {
	var out []statement
	var quote string
	var depth, start, end int
	open := false
	for i, line := range strings.SplitAfter(data, "\n") {
		if line == "" {
			continue
		}
		if !open {
			start = end
			out = append(out, statement{line: i + 1})
		}
		end += len(line)
		st := &out[len(out)-1]
		st.text = data[start:end]
		if !open && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(line, "\ufeff")), "[") {
			continue
		}
		quote, depth = scanValue(line, quote, depth)
		if len(quote) == 1 || depth < 0 {
			return out, fmt.Errorf("unterminated value or unbalanced bracket")
		}
		open = quote != "" || depth > 0
	}
	if open {
		return out, fmt.Errorf("unterminated value")
	}
	return out, nil
}

// scanValue follows one line: quote is the string delimiter left open and depth
// counts the unclosed brackets and braces.
func scanValue(s, quote string, depth int) (string, int) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != "":
			if c == '\\' && quote[0] == '"' {
				i++
			} else if strings.HasPrefix(s[i:], quote) {
				if len(quote) == 3 {
					// Quotes just before the closing three belong to the string.
					for i+3 < len(s) && s[i+3] == c {
						i++
					}
					i += 2
				}
				quote = ""
			}
		case c == '#':
			return quote, depth
		case c == '"' || c == '\'':
			quote = s[i : i+1]
			if triple := strings.Repeat(quote, 3); strings.HasPrefix(s[i:], triple) {
				quote = triple
				i += 2
			}
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth--
		}
	}
	return quote, depth
}

// inlineTableHas reports whether the inline table beginning s sets one of the
// named keys at its top level. A malformed table reports true, so callers keep
// refusing it as a machine.
func inlineTableHas(s string, want ...string) bool {
	i := strings.IndexByte(s, '{')
	if i < 0 {
		return true
	}
	i++
	for {
		i = skipInlineSpace(s, i)
		if i >= len(s) {
			return true
		}
		if s[i] == '}' {
			return !commentOnly(s[i+1:])
		}
		path, rest, err := cutKey(s[i:])
		if err != nil || len(path) == 0 {
			return true
		}
		i = len(s) - len(rest)
		i = skipInlineSpace(s, i)
		if i >= len(s) || s[i] != '=' {
			return true
		}
		if len(path) == 1 {
			for _, key := range want {
				if path[0] == key {
					return true
				}
			}
		}
		end := inlineValueEnd(s, skipInlineSpace(s, i+1))
		if end < 0 {
			return true
		}
		i = skipInlineSpace(s, end)
		if i >= len(s) {
			return true
		}
		switch s[i] {
		case ',':
			i = skipInlineSpace(s, i+1)
			if i >= len(s) || s[i] == '}' {
				return true
			}
		case '}':
			return !commentOnly(s[i+1:])
		default:
			return true
		}
	}
}

func skipInlineSpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		default:
			return i
		}
	}
	return i
}

// inlineValueEnd returns the index of the comma or closing brace that ends a
// value inside an inline table, or -1 when it is unterminated.
func inlineValueEnd(s string, i int) int {
	var quote string
	depth := 0
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != "":
			if c == '\\' && quote[0] == '"' {
				i++
			} else if strings.HasPrefix(s[i:], quote) {
				if len(quote) == 3 {
					for i+3 < len(s) && s[i+3] == c {
						i++
					}
					i += 2
				}
				quote = ""
			}
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			quote = s[i : i+1]
			if triple := strings.Repeat(quote, 3); strings.HasPrefix(s[i:], triple) {
				quote = triple
				i += 2
			}
		case c == '[' || c == '{':
			depth++
		case c == ']':
			if depth == 0 {
				return -1
			}
			depth--
		case c == '}':
			if depth == 0 {
				return i
			}
			depth--
		case c == ',' && depth == 0:
			return i
		}
	}
	return -1
}

// header parses a table line such as [machines.pi] or [[pins]].
func header(s string) (path []string, array bool, err error) {
	open, closing := "[", "]"
	if strings.HasPrefix(s, "[[") {
		open, closing, array = "[[", "]]", true
	}
	path, rest, err := cutKey(s[len(open):])
	if err != nil || !strings.HasPrefix(rest, closing) || !commentOnly(rest[len(closing):]) {
		return nil, false, fmt.Errorf("invalid table %q", s)
	}
	return path, array, nil
}

// cutKey reads a dotted key from the start of s and returns what follows it.
func cutKey(s string) (path []string, rest string, err error) {
	for {
		s = strings.TrimLeft(s, " \t")
		var part string
		if s != "" && (s[0] == '"' || s[0] == '\'') {
			if part, s, err = cutString(s); err != nil {
				return nil, "", err
			}
		} else {
			// Looser than TOML's bare keys, so that a bad machine name is
			// reported as one.
			end := strings.IndexAny(s, ".=[]#\"' \t\r\n")
			if end < 0 {
				end = len(s)
			}
			if end == 0 {
				return nil, "", fmt.Errorf("expected a key")
			}
			part, s = s[:end], s[end:]
		}
		path = append(path, part)
		s = strings.TrimLeft(s, " \t")
		if !strings.HasPrefix(s, ".") {
			return path, s, nil
		}
		s = s[1:]
	}
}

func commentOnly(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "#")
}

func parseString(s string) (string, error) {
	v, rest, err := cutString(s)
	if err == nil && !commentOnly(rest) {
		err = fmt.Errorf("trailing text after value")
	}
	return v, err
}

// cutString reads a quoted string from the start of s and returns what follows it.
func cutString(s string) (value, rest string, err error) {
	if len(s) < 2 || (s[0] != '\'' && s[0] != '"') {
		return "", "", fmt.Errorf("expected quoted value")
	}
	quote := s[0]
	for i := 1; i < len(s); i++ {
		if quote == '"' && s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			if quote == '\'' {
				return s[1:i], s[i+1:], nil
			}
			value, err = strconv.Unquote(s[:i+1])
			return value, s[i+1:], err
		}
	}
	return "", "", fmt.Errorf("unterminated value")
}
