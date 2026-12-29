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
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

type command struct {
	arguments  []string
	result     string
	shouldFail bool
}

// testRunner is a fake runner for testing, since with batch we are not really
// interested in testing the actual command execution but the layer on top of
// that (parsing command, processing template and sequencing execution) we can
// fake all test executions.
type testRunner struct {
	commands []*command
}

func (tr *testRunner) findCommand(name string, args ...string) *command {
	for _, curr := range tr.commands {
		if reflect.DeepEqual(curr.arguments, append([]string{name}, args...)) {
			return curr
		}
	}
	return nil
}

func (tr *testRunner) WithContext(ctx context.Context, opts Options) (*Result, error) {
	cmd := tr.findCommand(opts.Name, opts.Args...)
	if cmd == nil {
		return nil, fmt.Errorf("command %s not found", opts.Name)
	}
	if cmd.shouldFail {
		return nil, fmt.Errorf("command %s should fail", opts.Name)
	}
	return &Result{Output: cmd.result, OutputType: OutputCombined}, nil
}

func prepareTest(t *testing.T) *testRunner {
	t.Helper()
	result := &testRunner{}

	defaultClient := Client
	Client = result

	t.Cleanup(func() {
		Client = defaultClient
	})

	return result
}

func TestCommandSpecSuccess(t *testing.T) {
	type commandData struct {
		Data string
	}

	tests := []struct {
		name    string
		spec    CommandSpec
		data    commandData
		command string
	}{
		{
			name:    "success_echo_data",
			spec:    CommandSpec{"echo {{.Data}}", "failed to echo {{.Data}}"},
			data:    commandData{"foobar"},
			command: "echo foobar",
		},
		{
			name:    "success_cat_data",
			spec:    CommandSpec{"cat {{.Data}}", "failed to cat file {{.Data}}"},
			data:    commandData{"/proc/cpuinfo"},
			command: "cat /proc/cpuinfo",
		},
		{
			name:    "success_echo_foobar_data",
			spec:    CommandSpec{"echo 'foobar' >> {{.Data}}", "failed to write to file {{.Data}}"},
			data:    commandData{"/tmp/file.data"},
			command: "echo 'foobar' >> /tmp/file.data",
		},
	}

	testRunner := prepareTest(t)
	for _, curr := range tests {
		testRunner.commands = append(testRunner.commands, &command{
			arguments:  strings.Split(curr.command, " "),
			shouldFail: false,
		})
	}

	for _, curr := range tests {
		t.Run(curr.name, func(t *testing.T) {
			if err := curr.spec.WithContext(context.Background(), curr.data); err != nil {
				t.Errorf("RunQuiet(%v) = %v, want: nil", curr.data, err)
			}
		})
	}
}

func TestCommandSpecFailure(t *testing.T) {
	type commandData struct {
		Data string
	}

	tests := []struct {
		name          string
		spec          CommandSpec
		data          any
		command       string
		result        string
		internalError error
	}{
		{
			name:          "empty_command",
			spec:          CommandSpec{"", "failed to echo {{.Data}}"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "invalid_field",
			spec:          CommandSpec{"invalid field {{.UnknownField}}", "failed to echo {{.Data}}"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "invalid_template",
			spec:          CommandSpec{"echo {{.Data}}", "invalid data {{.UnknownField}}"},
			data:          commandData{"foobar"},
			command:       "echo foobar",
			internalError: ErrTemplateError,
		},
		{
			name:    "invalid_data_command",
			spec:    CommandSpec{"echoxx {{.Data}}", "invalid data {{.Data}}"},
			data:    commandData{"foobar"},
			command: "echoxx foobar",
			result:  "invalid data foobar",
		},
		{
			name:          "malformed_command_template",
			spec:          CommandSpec{"echo {{.Data", "failed to echo {{.Data}}"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "malformed_error_template",
			spec:          CommandSpec{"echo ok", "failed {{.Data"},
			data:          commandData{"foobar"},
			internalError: ErrTemplateError,
		},
		{
			name:          "empty_rendered_command",
			spec:          CommandSpec{"{{.Data}} arg", "failed to run"},
			data:          commandData{""},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "whitespace_only_command",
			spec:          CommandSpec{" \t\n", "failed to run"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "whitespace_only_rendered_command",
			spec:          CommandSpec{"{{.Data}} arg", "failed to run"},
			data:          commandData{"   "},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "missing_map_key_command",
			spec:          CommandSpec{"echo {{.Missing}}", "failed to run"},
			data:          map[string]string{},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "missing_map_key_error",
			spec:          CommandSpec{"echo ok", "failed {{.Missing}}"},
			data:          map[string]string{},
			internalError: ErrTemplateError,
		},
		{
			name:          "control_block_rejected",
			spec:          CommandSpec{"echo {{if .Data}}{{.Data}}{{end}}", "failed to run"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
		{
			name:          "variable_decl_rejected",
			spec:          CommandSpec{"{{$x := .Data}} echo {{$x}}", "failed to run"},
			data:          commandData{"foobar"},
			internalError: ErrCommandTemplate,
		},
	}

	for _, curr := range tests {
		t.Run(curr.name, func(t *testing.T) {
			err := curr.spec.WithContext(t.Context(), curr.data)
			if curr.internalError != nil && err != curr.internalError {
				t.Errorf("WithContext(t.Context(), %v) = %v, want %v", curr.data, err, curr.internalError)
			} else if err == nil {
				t.Errorf("WithContext(t.Context(), %v) = nil, want non-nil error", curr.data)
			}
		})
	}
}

func TestCommandFormat(t *testing.T) {
	type commandData struct {
		Data string
	}

	tests := []struct {
		name string
		cmd  string
		data commandData
		want []string
	}{
		{
			name: "preserves_spaces_in_interpolated_value",
			cmd:  "ip link delete {{.Data}}",
			data: commandData{"eth0 dev --extra"},
			want: []string{"ip", "link", "delete", "eth0 dev --extra"},
		},
		{
			name: "spaces_inside_template_action",
			cmd:  "echo {{ .Data }}",
			data: commandData{"a b"},
			want: []string{"echo", "a b"},
		},
		{
			name: "prefix_and_braces_in_action",
			cmd:  `echo key={{printf "a}}b"}} val={{.Data}}`,
			data: commandData{"x y"},
			want: []string{"echo", "key=a}}b", "val=x y"},
		},
		{
			name: "rune_literals_and_comments",
			cmd:  `echo {{/* " */}} {{printf "%c" '"'}} arg {{printf "%c" '"'}}`,
			data: commandData{},
			want: []string{"echo", `"`, "arg", `"`},
		},
		{
			name: "leading_trailing_and_repeated_whitespace",
			cmd:  "  echo \t  {{.Data}}  \n",
			data: commandData{"a b"},
			want: []string{"echo", "a b"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (CommandSpec{Command: tc.cmd}).commandFormat(tc.data)
			if err != nil {
				t.Fatalf("commandFormat(%q, %+v) = %v, want nil", tc.cmd, tc.data, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("commandFormat(%q, %+v) returned diff (-want +got):\n%s", tc.cmd, tc.data, diff)
			}
		})
	}
}
