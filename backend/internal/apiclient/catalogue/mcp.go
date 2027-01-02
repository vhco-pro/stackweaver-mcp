// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package catalogue

import "strings"

// MCPArgument names the tool argument and returns its member name for an indexed input.
func (i Input) MCPArgument() (name, member string) {
	raw := i.Name
	if i.Indexed {
		var suffix string
		raw, suffix, _ = strings.Cut(raw, "[{i}]")
		member = strings.TrimSuffix(strings.TrimPrefix(suffix, "["), "]")
	}
	return strings.ReplaceAll(strings.ReplaceAll(raw, "[", "_"), "]", ""), member
}
