// Copyright 2026 The go-qrl Authors
// This file is part of the go-qrl library.
//
// The go-qrl library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-qrl library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-qrl library. If not, see <http://www.gnu.org/licenses/>.

package graphql

import (
	"fmt"
	"strings"
	"text/scanner"
)

const (
	maxQueryTokens = 4096
	maxQueryName   = 256
	maxSyntaxDepth = 64
	maxInputWork   = 64 * 1024 * 1024
)

// queryShape bounds syntax and fragment expansion before the library parses,
// validates and expands the operation. Counting tokens conservatively includes
// arguments, skipped fields and unselected operations. Schema validation remains
// the library's responsibility. This uses the same scanner modes as its lexer.
func queryShape(query string, plans map[string]*selectionScope) (cost, nameBytes int, err error) {
	s := scanner.Scanner{Mode: scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanStrings}
	s.Init(strings.NewReader(query))
	s.Error = func(_ *scanner.Scanner, message string) { err = fmt.Errorf("invalid GraphQL query: %s", message) }
	var tokens []string
	depth := 0
	for tok := s.Scan(); tok != scanner.EOF; tok = s.Scan() {
		if err != nil {
			return 0, 0, err
		}
		if tok == '#' {
			for c := s.Next(); c != '\n' && c != '\r' && c != scanner.EOF; c = s.Next() {
			}
			continue
		}
		if tok == ',' {
			continue
		}
		value := s.TokenText()
		if tok == scanner.Ident {
			nameBytes = max(nameBytes, len(value))
			if nameBytes > maxQueryName {
				return 0, 0, fmt.Errorf("GraphQL name exceeds %d bytes", maxQueryName)
			}
		}
		if tok == scanner.String {
			value = "<string>" // Strings must not be interpreted as syntax or fragment names.
		}
		switch tok {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		}
		if depth < 0 || depth > maxSyntaxDepth {
			return 0, 0, fmt.Errorf("GraphQL syntax nesting exceeds limit")
		}
		tokens = append(tokens, value)
		if len(tokens) > maxQueryTokens {
			return 0, 0, fmt.Errorf("GraphQL query exceeds %d tokens", maxQueryTokens)
		}
	}
	if err != nil {
		return 0, 0, err
	}
	// Separate top-level fragment definitions from operation tokens.
	fragments := make(map[string][]string)
	var root []string
	depth = 0
	atDefinitionStart := true
	for i := 0; i < len(tokens); i++ {
		if atDefinitionStart && tokens[i] == "fragment" && i+1 < len(tokens) {
			name, start, parens := tokens[i+1], i, 0
			for ; i < len(tokens); i++ {
				if tokens[i] == "(" {
					parens++
				} else if tokens[i] == ")" {
					parens--
				} else if tokens[i] == "{" && parens == 0 {
					break
				}
			}
			braces := 1
			for i++; i < len(tokens) && braces > 0; i++ {
				if tokens[i] == "{" {
					braces++
				} else if tokens[i] == "}" {
					braces--
				}
			}
			if braces != 0 || i > len(tokens) {
				return 0, 0, fmt.Errorf("invalid GraphQL fragment")
			}
			if _, exists := fragments[name]; exists {
				return 0, 0, fmt.Errorf("duplicate GraphQL fragment %q", name)
			}
			fragments[name] = tokens[start:i]
			i--
			continue
		}
		switch tokens[i] {
		case "{", "[", "(":
			depth++
		case "}", "]", ")":
			depth--
		}
		root = append(root, tokens[i])
		atDefinitionStart = depth == 0 && tokens[i] == "}"
	}
	// Memoization avoids doing the same exponential expansion we are guarding.
	memo, visiting := make(map[string]int), make(map[string]bool)
	namedSpread := func(part []string, i int) bool {
		return i+3 < len(part) && part[i] == "." && part[i+1] == "." && part[i+2] == "." &&
			part[i+3] != "on" && part[i+3] != "@" && part[i+3] != "{"
	}
	var expanded func([]string, int) (int, error)
	expanded = func(part []string, depth int) (int, error) {
		if depth > maxSyntaxDepth {
			return 0, fmt.Errorf("GraphQL fragment nesting exceeds limit")
		}
		total := len(part)
		for i := 0; i+3 < len(part); i++ {
			if !namedSpread(part, i) {
				continue
			}
			name := part[i+3]
			if visiting[name] {
				return 0, fmt.Errorf("cyclic GraphQL fragment %q", name)
			}
			n, ok := memo[name]
			if !ok {
				visiting[name] = true
				var err error
				n, err = expanded(fragments[name], depth+1)
				if err != nil {
					return 0, err
				}
				visiting[name] = false
				memo[name] = n
			}
			total += n
			if total > maxQueryTokens {
				return 0, fmt.Errorf("expanded GraphQL query exceeds %d tokens", maxQueryTokens)
			}
		}
		return total, nil
	}
	// Also bound unused fragments, which are visited by schema validation.
	for _, fragment := range fragments {
		if _, err := expanded(fragment, 0); err != nil {
			return 0, 0, err
		}
	}
	n, err := expanded(root, 0)
	cost = len(tokens) + n - len(root)
	if err != nil {
		return 0, 0, err
	}
	if cost > maxQueryTokens {
		return 0, 0, fmt.Errorf("expanded GraphQL query exceeds %d tokens", maxQueryTokens)
	}
	// Build selection scopes only after proving fragment expansion is small.
	if plans != nil {
		if err := planOperations(root, fragments, plans); err != nil {
			return 0, 0, err
		}
	}
	return max(1, cost), nameBytes, nil
}
