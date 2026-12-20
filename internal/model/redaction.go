package model

import (
	"regexp/syntax"
	"unicode/utf8"
)

// Estimate compiled size before expanding counted repetitions. Compilation
// separately checks the actual instruction count.
func boundedRule(r *syntax.Regexp, limit int) bool {
	var size func(*syntax.Regexp) int
	size = func(r *syntax.Regexp) int {
		if r.Op == syntax.OpLiteral {
			return len(r.Rune)
		}
		n := 2
		for _, sub := range r.Sub {
			n += size(sub)
			if n > limit {
				return limit + 1
			}
		}
		if r.Op == syntax.OpRepeat {
			count := r.Max
			if count < 0 {
				count = r.Min + 1
			}
			n *= max(1, count)
		}
		return n
	}
	return size(r) <= limit
}

// Reject rules that could match zero bytes. Treat assertions conservatively:
// for example, a word boundary can match in nonempty text but not in "".
func emptyRule(p *syntax.Prog) bool {
	seen := make([]bool, len(p.Inst))
	var reachesMatch func(uint32) bool
	reachesMatch = func(pc uint32) bool {
		if seen[pc] {
			return false
		}
		seen[pc] = true
		i := &p.Inst[pc]
		switch i.Op {
		case syntax.InstMatch:
			return true
		case syntax.InstAlt, syntax.InstAltMatch:
			return reachesMatch(i.Out) || reachesMatch(i.Arg)
		case syntax.InstCapture, syntax.InstEmptyWidth, syntax.InstNop:
			return reachesMatch(i.Out)
		}
		return false
	}
	return reachesMatch(uint32(p.Start))
}

type textSpan struct{ start, end int }

func mergeSpan(spans []textSpan, span textSpan) []textSpan {
	for len(spans) != 0 {
		last := spans[len(spans)-1]
		if last.end < span.start {
			break
		}
		span.start = min(span.start, last.start)
		span.end = max(span.end, last.end)
		spans = spans[:len(spans)-1]
	}
	return append(spans, span)
}

type ruleThread struct {
	pc    uint32
	start int
}

// regexp.FindAll returns non-overlapping matches (even in Longest mode).
// Walk the bounded RE2 program to find the union of all matches, including
// those from another start inside an existing hit. At a given instruction
// and position, only the earliest start matters: any later start can cover
// only a subset of the bytes. Threads are visited in that start order.
func overlappingSpans(p *syntax.Prog, text string) []textSpan {
	var spans []textSpan
	current := make([]ruleThread, 0, len(p.Inst))
	next := make([]ruleThread, 0, len(p.Inst))
	seen := make([]int, len(p.Inst))
	var assertions syntax.EmptyOp
	var pos int
	var follow func(pc uint32, start int)
	follow = func(pc uint32, start int) {
		if seen[pc] == pos+1 {
			return
		}
		seen[pc] = pos + 1
		i := &p.Inst[pc]
		switch i.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			follow(i.Out, start)
			follow(i.Arg, start)
		case syntax.InstCapture, syntax.InstNop:
			follow(i.Out, start)
		case syntax.InstEmptyWidth:
			if want := syntax.EmptyOp(i.Arg); assertions&want == want {
				follow(i.Out, start)
			}
		case syntax.InstMatch:
			spans = mergeSpan(spans, textSpan{start, pos})
		case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
			current = append(current, ruleThread{pc, start})
		}
	}
	for prev := rune(-1); ; {
		r, width := utf8.DecodeRuneInString(text[pos:])
		if width == 0 {
			r = -1
		}
		assertions = syntax.EmptyOpContext(prev, r)
		for _, thread := range next {
			follow(thread.pc, thread.start)
		}
		follow(uint32(p.Start), pos)
		if width == 0 {
			break
		}
		next = next[:0]
		for _, thread := range current {
			i := &p.Inst[thread.pc]
			if i.Op == syntax.InstRuneAny || i.Op == syntax.InstRuneAnyNotNL && r != '\n' ||
				(i.Op == syntax.InstRune || i.Op == syntax.InstRune1) && i.MatchRune(r) {
				next = append(next, ruleThread{i.Out, thread.start})
			}
		}
		current = current[:0]
		pos += width
		prev = r
	}
	return spans
}
