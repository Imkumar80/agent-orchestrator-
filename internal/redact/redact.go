// Package redact hides credentials in text that came from an agent.
//
// Terminal codes and invisible characters can stand between the parts of a key,
// or between a key and the word before it. So keys are searched in the text as a
// person would see it, and then replaced in the original text.
package redact

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const mask = "[redacted]"

// Error hides everything in an error message that could be a credential, also
// the value of any assignment like "token=...".
func Error(text string) string { return hide(text, true) }

// Event hides known key formats and authorization values. Agents often show
// source code, so other assignments are kept.
func Event(text string) string { return hide(text, false) }

// JSON applies Event to every string in valid JSON. All other bytes are kept.
func JSON(data []byte) []byte {
	var out []byte
	copied := 0
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(data) && data[i] != '"'; i++ {
			if data[i] == '\\' {
				i++
			}
		}
		if i >= len(data) {
			break
		}
		var text string
		if json.Unmarshal(data[start:i+1], &text) != nil {
			continue
		}
		if hidden := Event(text); hidden != text {
			value, _ := json.Marshal(hidden)
			out = append(append(out, data[copied:start]...), value...)
			copied = i + 1
		}
	}
	if copied == 0 {
		return data
	}
	return append(out, data[copied:]...)
}

func hide(text string, anyValue bool) string {
	ranges := find(view(text, false), anyValue)
	if strings.ContainsAny(text, "\\\x1b\u0090\u0098\u009b\u009d\u009e\u009f") {
		// Without the codes, text that only looks like part of one would be
		// missed; with them, a key that a code splits. So look at both.
		ranges = append(ranges, find(view(text, true), anyValue)...)
	}
	if len(ranges) == 0 {
		return text
	}
	slices.SortFunc(ranges, func(a, b [2]int) int { return a[0] - b[0] })
	var out strings.Builder
	end := 0
	for i, r := range ranges {
		if i == 0 || r[0] >= end {
			out.WriteString(text[end:r[0]])
			out.WriteString(mask)
		}
		end = max(end, r[1])
	}
	out.WriteString(text[end:])
	return out.String()
}

// visible is text without its hidden parts. Marks are the places where it
// differs from the original, in order.
type visible struct {
	text  string
	marks []hiddenPart
}

// hiddenPart says that original[from:to] is hidden before position at.
type hiddenPart struct{ at, from, to int }

// view removes invisible characters. With codes, it also removes whole terminal
// codes, and reads escapes that are written out, like \u001b in quoted JSON.
func view(text string, codes bool) visible {
	var v visible
	var out strings.Builder
	copied := 0
	for i := 0; i < len(text); {
		c := text[i]
		if c >= ' ' && c < 0x7f && (c != '\\' || !codes) || c == '\n' || c == '\t' {
			i++
			continue
		}
		start := i
		r, size := rune(c), 1
		written := c == '\\' && codes
		if written {
			if r, size = writtenEscape(text[i:]); size == 0 {
				for i < len(text) && text[i] == '\\' {
					i++
				}
				continue
			}
		} else if c >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		i += size
		space := unicode.IsSpace(r) && !unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp)
		hidden := r != '\n' && r != '\t' && !space && invisible(r)
		if !hidden && !space && !written {
			continue
		}
		if codes {
			i += codeLength(r, text[i:], written)
		}
		out.WriteString(text[copied:start])
		copied = i
		if hidden {
			v.marks = append(v.marks, hiddenPart{out.Len(), start, i})
			continue
		}
		if space {
			r = ' '
		}
		v.marks = append(v.marks, hiddenPart{out.Len(), start, start})
		out.WriteRune(r)
		v.marks = append(v.marks, hiddenPart{out.Len(), i, i})
	}
	if len(v.marks) == 0 {
		return visible{text: text}
	}
	out.WriteString(text[copied:])
	v.text = out.String()
	return v
}

// invisible includes combining marks and the character for broken encoding.
func invisible(r rune) bool {
	return r == utf8.RuneError || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Cs, unicode.M, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point)
}

var escapePattern = regexp.MustCompile(`^\\+(?:u\{([0-9A-Fa-f]{1,6})\}|u([0-9A-Fa-f]{4})|x([0-9A-Fa-f]{2})|(033)|([nrtbfaev0"'/]))`)

// writtenEscape reads an escape such as \u200b, \u{200b}, \x1b, \033 or \n, also
// with repeated backslashes. The size is 0 if there is none.
func writtenEscape(text string) (rune, int) {
	n := 0
	for n < len(text) && text[n] == '\\' {
		n++
	}
	if n == len(text) || !strings.ContainsRune(`ux0nrtbfaev"'/`, rune(text[n])) {
		return 0, 0
	}
	match := escapePattern.FindStringSubmatch(text[n-1 : min(len(text), n+10)])
	if match == nil {
		return 0, 0
	}
	size := n - 1 + len(match[0])
	if hex := match[1] + match[2] + match[3]; hex != "" {
		value, _ := strconv.ParseInt(hex, 16, 32)
		return rune(value), size
	}
	switch match[5] {
	case "", "e":
		return 0x1b, size
	case "n":
		return '\n', size
	case "t":
		return '\t', size
	case `"`, "'", "/":
		return rune(match[5][0]), size
	}
	return 0, size // Another control character.
}

// codeLength returns how much of rest belongs to the terminal code that r starts.
func codeLength(r rune, rest string, written bool) int {
	n := 0
	if r == 0x1b {
		if rest == "" {
			return 0
		}
		switch rest[0] {
		case '[':
			r, n = 0x9b, 1
		case ']', 'P', 'X', '^', '_':
			r, n = 0x9d, 1
		case '\\': // The end of a string code.
			for n < len(rest) && rest[n] == '\\' {
				n++
			}
			if _, size := writtenEscape(rest); written && size > 0 {
				return 0
			}
			return n
		default:
			for n < len(rest) && rest[n] >= ' ' && rest[n] <= '/' {
				n++
			}
			if n > 0 && n < len(rest) { // Such as a choice of character set.
				return n + 1
			}
			return 0 // See start: the next character may belong to it.
		}
	}
	switch r {
	case 0x9b:
		for n < len(rest) && rest[n] >= ' ' && rest[n] <= '?' {
			n++
		}
		if n < len(rest) && rest[n] >= '@' && rest[n] <= '~' {
			return n + 1
		}
	case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
		for ; n < min(len(rest), 4096); n++ { // Longer ones are not titles or links.
			switch {
			case rest[n] == '\a':
				return n + 1
			case rest[n] == '\n':
				return 0
			case strings.HasPrefix(rest[n:], "\u009c"):
				return n + len("\u009c")
			case rest[n] == 0x1b, written && rest[n] == '\\', rest[n] == 0xc2 && n+1 < len(rest) && strings.IndexByte("\x90\x98\x9d\x9e\x9f", rest[n+1]) >= 0:
				return n // What follows is a code of its own.
			}
		}
	}
	return 0
}

// original returns the part of the original text that shows as text[from:to].
func (v visible) original(from, to int) [2]int {
	place := func(at, i int) int { // i is the first mark that is too late.
		if i == 0 {
			return at
		}
		return v.marks[i-1].to + at - v.marks[i-1].at
	}
	start := place(from, sort.Search(len(v.marks), func(i int) bool { return v.marks[i].at > from }))
	i := sort.Search(len(v.marks), func(i int) bool { return v.marks[i].at >= to })
	if i < len(v.marks) && v.marks[i].at == to {
		return [2]int{start, v.marks[i].from}
	}
	return [2]int{start, place(to, i)}
}

var (
	anyValuePattern = regexp.MustCompile(`(?i)(?:bearer\s+|(?:api[_-]?key|token|password|secret|authorization)["']?\s*[:=]\s*["']?(?:(?:bearer|basic)\s+)?)([^\s"',;]+)`)
	bearerPattern   = regexp.MustCompile(`(?i)(bearer|basic)\s+([A-Za-z0-9._~+/=-]{8,})`)
	capitalWords    = regexp.MustCompile(`^(?:[A-Z][a-z]+)+\.?$`)
	headerPattern   = regexp.MustCompile(`(?i)authorization["']?\s*[:=]\s*["']?$`)
)

// find returns the ranges of the original text that hold a credential.
func find(v visible, anyValue bool) [][2]int {
	var ranges [][2]int
	if anyValue {
		for _, m := range anyValuePattern.FindAllStringSubmatchIndex(v.text, -1) {
			ranges = append(ranges, v.original(m[2], m[3]))
		}
	} else {
		for _, m := range bearerPattern.FindAllStringSubmatchIndex(v.text, -1) {
			inHeader := headerPattern.MatchString(v.text[max(0, m[0]-40):m[0]])
			bearer := m[3]-m[2] == len("bearer")
			value := v.text[m[4]:m[5]]
			if inHeader || bearer && random(value) && !capitalWords.MatchString(value) {
				ranges = append(ranges, v.original(m[4], m[5]))
			}
		}
	}
	next := 0 // The first mark that is not before i.
	for i := 0; i < len(v.text); i++ {
		switch v.text[i] {
		case 's', 'g', 'x', 'A', 'S', 'G', 'X', 'a':
		default:
			continue
		}
		for next < len(v.marks) && v.marks[next].at < i {
			next++
		}
		if !v.start(i, next) {
			continue
		}
		if size := keyLength(v.text[i:], anyValue); size > 0 {
			ranges = append(ranges, v.original(i, i+size))
			i += size - 1
		}
	}
	return ranges
}

// start reports whether a key may start at i: after a character that is not part
// of a word, or where something was hidden. next is the first mark at or after i.
func (v visible) start(i, next int) bool {
	if i == 0 || !keyCharacter(v.text[i-1]) || v.text[i-1] == '-' || next < len(v.marks) && v.marks[next].at == i {
		return true
	}
	// Some terminal codes are ESC and one letter or digit.
	return next > 0 && v.marks[next-1].at == i-1 && strings.IndexByte("78cDEHMNOZ", v.text[i-1]) >= 0
}

func keyCharacter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

var (
	knownKey = regexp.MustCompile(`^(?:sk-|sk_(?:live|test)_|gh[oprsu]_|github_pat_|xox[a-z]-)`)
	anyKey   = regexp.MustCompile(`(?i)^(?:sk|gh[a-z]|github_pat|xox[a-z])[-_]`)
	// Without a separator, only digits tell a key from a word like "skeleton".
	joinedKey = regexp.MustCompile(`(?i)^(?:sk|gh[a-z]|github_pat|xox[a-z])[a-z]*[0-9][a-z]*[0-9]`)
)

// keyLength returns the length of the key at the start of text, or 0.
func keyLength(text string, anyFormat bool) int {
	const minimum = 12 // Characters after the prefix.
	head := text[:min(len(text), 64)]
	run := func(from int) int {
		for from < len(text) && keyCharacter(text[from]) {
			from++
		}
		return from
	}
	if len(head) >= 4 && (head[:4] == "AKIA" || anyFormat && strings.EqualFold(head[:4], "AKIA")) {
		if anyFormat {
			if end := run(4); end >= 4+minimum {
				return end
			}
			return 0
		}
		end := 4
		for end < len(text) && (text[end] >= 'A' && text[end] <= 'Z' || text[end] >= '0' && text[end] <= '9') {
			end++
		}
		if end >= 4+16 {
			return end
		}
		return 0
	}
	if !anyFormat {
		prefix := len(knownKey.FindString(head))
		if prefix == 0 {
			return 0
		}
		if end := run(prefix); end >= prefix+minimum && (random(text[prefix:end]) || end >= prefix+40) {
			return end
		}
		return 0
	}
	if prefix := len(anyKey.FindString(head)); prefix > 0 {
		if end := run(prefix); end >= prefix+minimum {
			return end
		}
		return 0
	}
	if joinedKey.MatchString(head) {
		if end := run(0); end >= 2+minimum {
			return end
		}
	}
	return 0
}

// random tells a key from words such as "sk-learn-contrib-packages": it has a
// long part with a digit or a capital letter, or one that is longer than words.
func random(text string) bool {
	length, mixed := 0, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !keyCharacter(c) || c == '-' || c == '_' {
			length, mixed = 0, false
			continue
		}
		length++
		mixed = mixed || c < 'a'
		if length >= 8 && mixed || length >= 16 {
			return true
		}
	}
	return false
}
