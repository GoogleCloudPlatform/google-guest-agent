//  Copyright 2024 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"text/template/parse"
	"unicode"
	"unicode/utf8"

	"github.com/GoogleCloudPlatform/galog"
)

var (
	// ErrCommandTemplate is the error returned when a CommandSpec's Command
	// template is boggus.
	ErrCommandTemplate = errors.New("invalid command format template")

	// ErrTemplateError is the error returned when a CommandSpec's Error template
	// is boggus.
	ErrTemplateError = errors.New("invalid error format template")
)

// CommandSpec defines a Command template and an Error template. The data
// structure to be used with the templates is up to the user to define.
type CommandSpec struct {
	// Command is a text/template string rendered into an argv slice (for
	// example, "echo {{.MyDataString}}"). Only literal text is split on Unicode
	// whitespace, so interpolated values containing spaces stay within a single
	// argument (shell-style quotes are passed literally). Each argument is
	// executed independently with missingkey=error; only literal text and plain
	// actions (without variable declarations or control blocks such as
	// if/range/with/template) are supported.
	Command string

	// Error is the error template rendered with missingkey=error when the
	// command fails, for example "failed to parse file {{.FileName}}".
	Error string
}

// CommandSet is set of commands to be executed together, IOW a command batch.
type CommandSet []CommandSpec

// WithContext runs all the commands in a CommandSet, no command output is
// handled. All commands are run as a batch.
func (s CommandSet) WithContext(ctx context.Context, data any) error {
	for _, curr := range s {
		if err := curr.WithContext(ctx, data); err != nil {
			return err
		}
	}
	return nil
}

// splitCommandNodes partitions a parsed template's top-level AST nodes into
// per-argument node slices by splitting only literal TextNodes on whitespace.
// Only literal text and plain ActionNodes (without variable declarations) are
// accepted; unsupported top-level control blocks return ErrCommandTemplate.
func splitCommandNodes(root *parse.ListNode) ([][]parse.Node, error) {
	var args [][]parse.Node
	var cur []parse.Node

	for _, node := range root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
			text := n.Text
			for len(text) > 0 {
				r, size := utf8.DecodeRune(text)
				if unicode.IsSpace(r) {
					if len(cur) > 0 {
						args = append(args, cur)
						cur = nil
					}
					text = text[size:]
					continue
				}
				end := size
				for end < len(text) {
					r, sz := utf8.DecodeRune(text[end:])
					if unicode.IsSpace(r) {
						break
					}
					end += sz
				}
				cur = append(cur, &parse.TextNode{
					NodeType: parse.NodeText,
					Text:     text[:end],
				})
				text = text[end:]
			}
		case *parse.ActionNode:
			if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
				return nil, ErrCommandTemplate
			}
			cur = append(cur, n)
		default:
			return nil, ErrCommandTemplate
		}
	}
	if len(cur) > 0 {
		args = append(args, cur)
	}
	return args, nil
}

// commandFormat formats the CommandSpec's Command field. The data is passed in
// to the template parsing and execution.
func (c CommandSpec) commandFormat(data any) ([]string, error) {
	tmpl, err := template.New("").Option("missingkey=error").Parse(c.Command)
	if err != nil {
		galog.Debugf("Error parsing command format: %v", err)
		return nil, ErrCommandTemplate
	}

	argNodes, err := splitCommandNodes(tmpl.Tree.Root)
	if err != nil || len(argNodes) == 0 {
		return nil, ErrCommandTemplate
	}

	tokens := make([]string, len(argNodes))
	var buffer bytes.Buffer
	for i, nodes := range argNodes {
		argTmpl, err := tmpl.Clone()
		if err != nil {
			galog.Debugf("Error cloning command template: %v", err)
			return nil, ErrCommandTemplate
		}
		argTree := &parse.Tree{
			Name: tmpl.Name(),
			Root: &parse.ListNode{
				NodeType: parse.NodeList,
				Nodes:    nodes,
			},
		}
		if _, err := argTmpl.AddParseTree(tmpl.Name(), argTree); err != nil {
			galog.Debugf("Error building argument template: %v", err)
			return nil, ErrCommandTemplate
		}

		buffer.Reset()
		if err := argTmpl.Execute(&buffer, data); err != nil {
			galog.Debugf("Error executing command format: %v", err)
			return nil, ErrCommandTemplate
		}
		tokens[i] = buffer.String()
	}

	if strings.TrimSpace(tokens[0]) == "" {
		return nil, ErrCommandTemplate
	}

	return tokens, nil
}

// errorFormat formats the CommandSpec's Error field. The data is passed in to
// the template parsing and execution.
func (c CommandSpec) errorFormat(data any) (string, error) {
	tmpl, err := template.New("").Option("missingkey=error").Parse(c.Error)
	if err != nil {
		galog.Debugf("Error parsing error format: %v", err)
		return "", ErrTemplateError
	}

	var buffer bytes.Buffer
	if err := tmpl.Execute(&buffer, data); err != nil {
		galog.Debugf("Error executing error format: %v", err)
		return "", ErrTemplateError
	}

	return buffer.String(), nil
}

// WithContext runs a CommandSpec command, no command output is handled.
func (c CommandSpec) WithContext(ctx context.Context, data any) error {
	tokens, err := c.commandFormat(data)
	if err != nil {
		return err
	}

	errorMsg, err := c.errorFormat(data)
	if err != nil {
		return err
	}

	opts := Options{
		Name:       tokens[0],
		Args:       tokens[1:],
		OutputType: OutputNone,
	}

	if _, err := Client.WithContext(ctx, opts); err != nil {
		return fmt.Errorf("%w; %s: %d", err, errorMsg, len(tokens))
	}

	return nil
}
