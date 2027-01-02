// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"strings"
	"testing"
)

func TestLogTailReadsEarlierWindow(t *testing.T) {
	const prefix = "first "
	const token = "tfe-example-token" //nolint:gosec // G101: synthetic test token.
	for _, tc := range []struct {
		name, middle, want string
		before             int64
	}{
		{name: "before long suffix", middle: "old content", before: 17, want: "first old content"},
		{name: "cut within a token", middle: token, before: 10, want: "first ****"},
		{name: "cut within a formatted token", middle: "tfe-\x1b[31mexample-token", before: 10, want: "first ****"},
		{name: "cut within UTF-8", middle: "résumé", before: 8, want: "first r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := logTail{limit: tc.before, before: tc.before, token: []byte(token)}
			raw := prefix + tc.middle + strings.Repeat(" later output", 24<<10)
			for chunk := range strings.SplitSeq(raw, "") {
				log.append([]byte(chunk))
			}
			got, start := log.result(int64(len(raw)))
			if got != tc.want || start != 0 {
				t.Fatalf("log window = %q at %d, want %q at 0", got, start, tc.want)
			}

			// Reading stops as soon as the window is settled, with the same answer.
			log = logTail{limit: tc.before, before: tc.before, token: []byte(token)}
			read := 0
			for read < len(raw) && !log.settled() {
				log.append([]byte{raw[read]})
				read++
			}
			if read > 100 {
				t.Errorf("read %d bytes for a window that ends at %d", read, tc.before)
			}
			if got, start := log.result(int64(read)); got != tc.want || start != 0 {
				t.Errorf("settled window = %q at %d, want %q at 0", got, start, tc.want)
			}
		})
	}
}

// A control that is never finished hides the rest of its line at most, and a stray byte hides only itself.
func TestLogTailUnfinishedControls(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"OSC":                     {"a\x1b]0;title\nError: b\n", "a\nError: b\n"},
		"DCS":                     {"a\x1bPqdata\nError: b\n", "a\nError: b\n"},
		"escape in a string":      {"a\x1b]0;title\x1b\nError: b\n", "a\nError: b\n"},
		"CSI":                     {"a\x1b[31\nError: b\n", "a\nError: b\n"},
		"UTF-8 DCS":               {"a\u0090data\nError: b\n", "a\nError: b\n"},
		"stray DCS byte":          {"a\x90 Error: b\n", "a Error: b\n"},
		"stray OSC byte":          {"a\x9d Error: b\n", "a Error: b\n"},
		"finished string":         {"a\x1b]0;title\x07b\n", "ab\n"},
		"stray byte in a control": {"a\x1b]0;t\x90itle\x07b\n", "ab\n"},
	} {
		t.Run(name, func(t *testing.T) {
			log := logTail{limit: 1 << 10, token: []byte("tfe-example-token")}
			for i := range len(tc.in) {
				log.append([]byte{tc.in[i]})
			}
			if got, _ := log.result(int64(len(tc.in))); got != tc.want {
				t.Errorf("log = %q, want %q", got, tc.want)
			}
		})
	}
}
