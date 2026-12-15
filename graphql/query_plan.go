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

import "fmt"

type plannedField struct {
	name, alias string
	children    []*plannedField
}

// The tracer identifies a field by name, not response alias. Keep alternatives
// separate and use their maximum width, never their sum. Repeated selections of
// the same response alias are merged within their own parent before this step.
type selectionScope struct {
	fields   map[string]*selectionScope
	variants []*plannedField
	width    int
	keyBytes int
	mutation bool // set only on the operation's root scope
}

func selectionScopes(variants []*plannedField) *selectionScope {
	s := &selectionScope{fields: make(map[string]*selectionScope), variants: variants}
	groups := make(map[string][]*plannedField)
	for _, field := range variants {
		s.width = max(s.width, len(field.children))
		s.keyBytes = max(s.keyBytes, len(field.alias)+4)
		for _, child := range field.children {
			groups[child.name] = append(groups[child.name], child)
		}
	}
	for name, group := range groups {
		s.fields[name] = selectionScopes(group)
	}
	return s
}

func mergeSelections(dst, src []*plannedField) []*plannedField {
	for _, field := range src {
		var existing *plannedField
		for _, candidate := range dst {
			if candidate.alias == field.alias && candidate.name == field.name {
				existing = candidate
				break
			}
		}
		if existing == nil {
			dst = append(dst, field)
		} else {
			existing.children = mergeSelections(existing.children, field.children)
		}
	}
	return dst
}

type selectionParser struct {
	tokens    []string
	fragments map[string][]string
	i         int
}

func (p *selectionParser) peek() string {
	if p.i >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.i]
}

// Arguments and directives affect validation/execution in the library. Include
// skipped selections conservatively, but do not mistake input objects for sets.
func (p *selectionParser) skipArguments() error {
	depth := 0
	for p.i < len(p.tokens) {
		token := p.tokens[p.i]
		p.i++
		if token == "(" {
			depth++
		} else if token == ")" {
			depth--
			if depth == 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("unterminated GraphQL arguments")
}

func (p *selectionParser) seekSet() error {
	for p.peek() != "" && p.peek() != "{" {
		if p.peek() == "(" {
			if err := p.skipArguments(); err != nil {
				return err
			}
		} else {
			p.i++
		}
	}
	if p.peek() == "" {
		return fmt.Errorf("missing GraphQL selection set")
	}
	return nil
}

func (p *selectionParser) selections(depth int) ([]*plannedField, error) {
	if depth > maxSyntaxDepth || p.peek() != "{" {
		return nil, fmt.Errorf("invalid GraphQL selection nesting")
	}
	p.i++
	var fields []*plannedField
	for p.peek() != "}" {
		if p.peek() == "" {
			return nil, fmt.Errorf("unterminated GraphQL selection set")
		}
		if p.peek() == "." {
			if p.i+3 >= len(p.tokens) || p.tokens[p.i+1] != "." || p.tokens[p.i+2] != "." {
				return nil, fmt.Errorf("invalid GraphQL spread")
			}
			p.i += 3
			var children []*plannedField
			var err error
			if name := p.peek(); name != "on" && name != "@" && name != "{" {
				p.i++
				fragment := selectionParser{tokens: p.fragments[name], fragments: p.fragments}
				if err = fragment.seekSet(); err == nil {
					children, err = fragment.selections(depth + 1)
				}
			} else if err = p.seekSet(); err == nil {
				children, err = p.selections(depth + 1)
			}
			if err != nil {
				return nil, err
			}
			fields = mergeSelections(fields, children)
		} else {
			field := &plannedField{name: p.peek(), alias: p.peek()}
			p.i++
			if p.peek() == ":" {
				p.i++
				field.name = p.peek()
				p.i++
			}
			if p.peek() == "(" {
				if err := p.skipArguments(); err != nil {
					return nil, err
				}
			}
			if err := p.skipDirectives(); err != nil {
				return nil, err
			}
			if p.peek() == "{" {
				var err error
				field.children, err = p.selections(depth + 1)
				if err != nil {
					return nil, err
				}
			}
			fields = mergeSelections(fields, []*plannedField{field})
		}
		if err := p.skipDirectives(); err != nil {
			return nil, err
		}
	}
	p.i++
	return fields, nil
}

func (p *selectionParser) skipDirectives() error {
	for p.peek() == "@" {
		p.i += 2
		if p.peek() == "(" {
			if err := p.skipArguments(); err != nil {
				return err
			}
		}
	}
	return nil
}

func planOperations(root []string, fragments map[string][]string, plans map[string]*selectionScope) error {
	p := selectionParser{tokens: root, fragments: fragments}
	for p.peek() != "" {
		name := ""
		mutation := p.peek() == "mutation"
		if p.peek() != "{" {
			p.i++ // query, mutation, or subscription; validated by the library
			if next := p.peek(); next != "{" && next != "(" && next != "@" {
				name = next
				p.i++
			}
			if err := p.seekSet(); err != nil {
				return err
			}
		}
		fields, err := p.selections(0)
		if err != nil {
			return err
		}
		plans[name] = selectionScopes([]*plannedField{{children: fields}})
		plans[name].mutation = mutation
	}
	return nil
}
