package parse

import (
	"regexp"
	"regexp/syntax"
	"strings"
)

// pattern is an anchored, lowercase regexp plus the set of bytes a match can
// start with. findAll checks the first byte before calling the regexp: Go's
// matcher has a high fixed cost per call, and most patterns cannot match at
// most word starts, so this skips the large majority of calls.
type pattern struct {
	re    *regexp.Regexp
	first [256]bool
}

// ci compiles a pattern that findAll runs against the ASCII-lowercased name,
// anchored at word starts. Matching lowercase input with lowercase patterns
// avoids (?i), whose case folding dominates Go's backtracking matcher.
func ci(pat string) *pattern {
	if strings.ToLower(pat) != pat {
		panic("parse: findAll pattern must be lowercase: " + pat)
	}
	p := &pattern{re: regexp.MustCompile(`^(?:` + pat + `)`)}
	tree, err := syntax.Parse(pat, syntax.Perl)
	if err != nil {
		panic(err)
	}
	if nullable := firstBytes(tree.Simplify(), &p.first); nullable {
		// Can match the empty string: any position may match.
		for i := range p.first {
			p.first[i] = true
		}
	}
	return p
}

// firstBytes adds to set every byte a match of re can begin with and reports
// whether re can match the empty string. Non-ASCII runes mark all bytes
// >= 0x80 (UTF-8 lead bytes), which is conservative.
func firstBytes(re *syntax.Regexp, set *[256]bool) (nullable bool) {
	switch re.Op {
	case syntax.OpLiteral:
		if len(re.Rune) == 0 {
			return true
		}
		addRune(set, re.Rune[0], re.Flags&syntax.FoldCase != 0)
		return false
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			lo, hi := re.Rune[i], re.Rune[i+1]
			for r := lo; r <= hi && r < 0x80; r++ {
				set[r] = true
			}
			if hi >= 0x80 {
				markHigh(set)
			}
		}
		return false
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		for i := range set {
			set[i] = true
		}
		return false
	case syntax.OpCapture:
		return firstBytes(re.Sub[0], set)
	case syntax.OpStar, syntax.OpQuest:
		firstBytes(re.Sub[0], set)
		return true
	case syntax.OpPlus:
		return firstBytes(re.Sub[0], set)
	case syntax.OpRepeat:
		n := firstBytes(re.Sub[0], set)
		return n || re.Min == 0
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			if !firstBytes(sub, set) {
				return false
			}
		}
		return true
	case syntax.OpAlternate:
		any := false
		for _, sub := range re.Sub {
			if firstBytes(sub, set) {
				any = true
			}
		}
		return any
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	default:
		// Unknown op: be conservative.
		for i := range set {
			set[i] = true
		}
		return true
	}
}

func addRune(set *[256]bool, r rune, fold bool) {
	if r >= 0x80 {
		markHigh(set)
		return
	}
	set[r] = true
	if fold {
		set[asciiLower(string(r))[0]] = true
		set[strings.ToUpper(string(r))[0]] = true
	}
}

func markHigh(set *[256]bool) {
	for i := 0x80; i < 0x100; i++ {
		set[i] = true
	}
}
