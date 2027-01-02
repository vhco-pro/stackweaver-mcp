// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"bytes"
	"slices"
	"sort"
	"unicode/utf8"
)

type terminalControl uint8

const (
	logText terminalControl = iota
	logEscape
	logEscapeIntermediate
	logCSI
	logControlString
	logStringEscape
)

// logTail keeps raw offsets for the visible bytes so controls do not change the
// meaning of tail_bytes or start. It retains any unmatched token prefix across chunks.
type logTail struct {
	limit     int64
	before    int64
	token     []byte
	state     terminalControl
	osc       bool
	pending   []byte
	offset    int64
	text      []byte
	offsets   []int64
	checked   int
	runeBytes [utf8.UTFMax]byte
	runeMask  [utf8.UTFMax]bool
	runeLen   int
}

func (l *logTail) append(chunk []byte) {
	if len(l.token) == 0 {
		l.consume(chunk, false)
	} else {
		l.pending = append(l.pending, chunk...)
		l.consumePending(false)
	}
	l.maskVisible()
	cut := min(l.checked, l.indexAt(l.start(l.offset)))
	l.text = l.text[:copy(l.text, l.text[cut:])]
	l.offsets = l.offsets[:copy(l.offsets, l.offsets[cut:])]
	l.checked -= cut
	if l.before > 0 {
		// Keep any unchecked bytes after the window until a token crossing
		// the boundary has been resolved.
		end := l.indexAt(l.before)
		for end < l.checked && !utf8.RuneStart(l.text[end]) {
			end++
		}
		end = min(l.checked, end)
		l.text = slices.Delete(l.text, end, l.checked)
		l.offsets = slices.Delete(l.offsets, end, l.checked)
		l.checked = end
	}
}

// settled reports whether the window before the requested offset is complete: nothing read later
// can change it, because every token that starts inside it has been resolved.
func (l *logTail) settled() bool {
	return l.before > 0 && l.offset-int64(l.runeLen) > l.before && l.indexAt(l.before) <= l.checked
}

// consumePending masks literal tokens while keeping the original bytes for the
// terminal parser. A control can consume part of a literal token.
func (l *logTail) consumePending(final bool) {
	raw := l.pending
	for {
		match := bytes.Index(raw, l.token)
		if match < 0 {
			break
		}
		end := match + len(l.token)
		l.consume(raw[:match], false)
		l.consume(raw[match:end], true)
		raw = raw[end:]
	}
	keep := 0
	if !final {
		keep = min(len(raw), len(l.token)-1)
	}
	l.consume(raw[:len(raw)-keep], false)
	l.pending = l.pending[:copy(l.pending, raw[len(raw)-keep:])]
}

func (l *logTail) consume(raw []byte, mask bool) {
	for _, b := range raw {
		if b < utf8.RuneSelf && l.runeLen == 0 {
			if l.visible(rune(b)) {
				l.appendByte(b, mask, l.offset)
			}
			l.offset++
			continue
		}
		l.runeBytes[l.runeLen] = b
		l.runeMask[l.runeLen] = mask
		l.runeLen++
		l.offset++
		l.consumeRunes(false)
	}
}

func (l *logTail) consumeRunes(final bool) {
	for l.runeLen > 0 {
		pending := l.runeBytes[:l.runeLen]
		if !final && !utf8.FullRune(pending) {
			return
		}
		r, width := utf8.DecodeRune(pending)
		shown := false
		if r == utf8.RuneError && width == 1 {
			// A standalone C1 byte is also a terminal control. Valid UTF-8
			// continuation bytes are consumed as part of their rune. One that would
			// open a control string is more likely a stray byte, and hides nothing.
			if r = rune(pending[0]); !opensString(r) {
				shown = l.visible(r)
			}
		} else {
			shown = l.visible(r)
		}
		if shown {
			start := l.offset - int64(l.runeLen)
			for i, b := range pending[:width] {
				l.appendByte(b, l.runeMask[i], start+int64(i))
			}
		}
		l.runeLen = copy(pending, pending[width:])
		copy(l.runeMask[:], l.runeMask[width:])
	}
}

func (l *logTail) appendByte(b byte, mask bool, offset int64) {
	if mask {
		b = '*'
	}
	l.text = append(l.text, b)
	l.offsets = append(l.offsets, offset)
}

func (l *logTail) maskVisible() {
	if len(l.token) == 0 {
		l.checked = len(l.text)
	} else {
		for {
			match := bytes.Index(l.text[l.checked:], l.token)
			if match < 0 {
				l.checked = max(l.checked, len(l.text)-len(l.token)+1)
				break
			}
			start := l.checked + match
			l.checked = start + len(l.token)
			for i := start; i < l.checked; i++ {
				l.text[i] = '*'
			}
		}
	}
}

func (l *logTail) end(size int64) int64 {
	if l.before > 0 {
		return min(size, l.before)
	}
	return size
}

func (l *logTail) start(size int64) int64 {
	return max(0, l.end(size)-l.limit)
}

func (l *logTail) indexAt(offset int64) int {
	return sort.Search(len(l.offsets), func(i int) bool { return l.offsets[i] >= offset })
}

func (l *logTail) result(size int64) (string, int64) {
	if len(l.pending) > 0 {
		l.consumePending(true)
	}
	l.consumeRunes(true)
	l.maskVisible()
	start := l.start(size)
	cut, end := l.indexAt(start), l.indexAt(l.end(size))
	for end > cut && end < len(l.text) && !utf8.RuneStart(l.text[end]) {
		end--
	}
	for cut < end && !utf8.RuneStart(l.text[cut]) {
		start = l.offsets[cut] + 1
		cut++
	}
	return string(l.text[cut:end]), start
}

// opensString reports whether a C1 control opens a control string: DCS, SOS, OSC, PM or APC.
func opensString(b rune) bool {
	switch b {
	case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
		return true
	}
	return false
}

// visible strips terminal controls and the log buffer's STX and ETX markers.
// The state persists because an offset response can end inside a control.
func (l *logTail) visible(b rune) bool {
	// A control that is still open at the end of its line was never finished. It must
	// not hide the lines after it, which can hold the error.
	if b == '\n' {
		l.state = logText
		return true
	}
	// CAN and SUB cancel an in-progress terminal sequence.
	if b == 0x18 || b == 0x1a {
		l.state = logText
		return false
	}
	// C1 controls have single-byte forms as well as ESC-prefixed forms.
	if b >= 0x80 && b <= 0x9f {
		if b == 0x9c {
			l.state = logText
		} else if l.state != logControlString && l.state != logStringEscape {
			switch b {
			case 0x9b:
				l.state = logCSI
			default:
				if opensString(b) {
					l.state = logControlString
					l.osc = b == 0x9d
				}
			}
		}
		return false
	}
	switch l.state {
	case logEscape:
		switch {
		case b == '[':
			l.state = logCSI
		case b == ']' || b == 'P' || b == 'X' || b == '^' || b == '_':
			// OSC, DCS, SOS, PM and APC are terminated by ST (ESC backslash).
			l.state = logControlString
			l.osc = b == ']'
		case b >= 0x20 && b <= 0x2f:
			// A designator can carry intermediates before its final byte.
			l.state = logEscapeIntermediate
		case b >= 0x30 && b <= 0x7e:
			l.state = logText
		}
	case logEscapeIntermediate:
		switch {
		case b == 0x1b:
			l.state = logEscape
		case b >= 0x30 && b <= 0x7e:
			l.state = logText
		}
	case logCSI:
		switch {
		case b == 0x1b:
			l.state = logEscape
		case b >= '@' && b <= '~':
			l.state = logText
		}
	case logControlString:
		switch {
		case b == 0x07 && l.osc:
			l.state = logText
		case b == 0x1b:
			l.state = logStringEscape
		}
	case logStringEscape:
		switch {
		case b == '\\' || b == 0x07 && l.osc:
			l.state = logText
		case b == 0x1b:
		default:
			l.state = logControlString
		}
	case logText:
		if b == 0x1b {
			l.state = logEscape
			return false
		}
		return b >= 0x20 && b != 0x7f || b == '\n' || b == '\r' || b == '\t'
	}
	return false
}
