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

//go:build linux

package run

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestQuietSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	dataFile := filepath.Join(tmpDir, "data")

	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "success_grep",
			command: fmt.Sprintf("grep -R data %s", tmpDir), // NOLINT
		},
		{
			name:    "success_echo_data",
			command: fmt.Sprintf("echo 'foobar' >> %s", dataFile), // NOLINT
		},
		{
			name:    "success_rm",
			command: fmt.Sprintf("rm -Rf %s", tmpDir), // NOLINT
		},
		{
			name:    "success_echo_no_data",
			command: "echo",
		},
	}

	if err := os.WriteFile(dataFile, []byte("random data"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%s, []byte('random data'), 0644) failed: %v", dataFile, err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: OutputNone}
			if _, err := WithContext(context.Background(), opts); err != nil {
				t.Errorf("run.WithContext(%v) failed with error: %v, expected success.", opts, err)
			}
		})
	}
}

func TestQuietFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_datax",
			command: "grep -R datax /root/data",
		},
		{
			name:    "fail_rm",
			command: "rm -R /root/data",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: OutputNone}
			if _, err := WithContext(context.Background(), opts); err == nil {
				t.Errorf("run.WithContext(%v) command succeed, expected failure.", opts)
			}
		})
	}
}

func TestOutputSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	dataFile := filepath.Join(tmpDir, "data")
	tests := []struct {
		name       string
		cmd        string
		input      string
		output     string
		OutputType OutputType
	}{
		{
			name:       "success_grep",
			cmd:        fmt.Sprintf("grep -R data %s", tmpDir), // NOLINT
			output:     fmt.Sprintf("%s:random data\n", dataFile),
			OutputType: OutputCombined,
		},
		{
			name:       "success_echo_foobar",
			cmd:        "echo foobar",
			output:     "foobar\n",
			OutputType: OutputCombined,
		},
		{
			name:       "success_echo_n_foobar",
			cmd:        "echo -n foobar",
			output:     "foobar",
			OutputType: OutputStdout,
		},
		{
			name:       "success_cat_data",
			cmd:        fmt.Sprintf("cat %s", dataFile), // NOLINT
			output:     "random data",
			OutputType: OutputStdout,
		},
		{
			name:       "success_cat_stdin",
			cmd:        "cat -",
			input:      "random data",
			output:     "random data",
			OutputType: OutputStdout,
		},
	}

	if err := os.WriteFile(dataFile, []byte("random data"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%s, []byte('random data'), 0644) failed: %v", dataFile, err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.cmd, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: tc.OutputType, ExecMode: ExecModeSync, Input: tc.input}
			res, err := WithContext(context.Background(), opts)
			if xerr, ok := AsExitError(err); ok {
				t.Errorf("run.WithContext(%v) failed with exitCode: %d, expected success.", opts, xerr.ExitCode())
			}
			if res.Output != tc.output {
				t.Errorf("run.WithOutput(%v) failed with stdout: %v, want: %v.", opts, res.Output, tc.output)
			}
		})
	}
}

func TestOutputFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_foobar",
			command: "grep -R foobar /root/data",
		},
		{
			name:    "fail_cat_foobar",
			command: "cat /root/foobar",
		},
		{
			name:    "fail_grep_stdin",
			command: "grep foobar /dev/stdin",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: OutputStderr}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}
		})
	}
}

func TestCombinedOutputSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	dataFile := filepath.Join(tmpDir, "data")

	tests := []struct {
		name   string
		cmd    string
		output string
		input  string
	}{
		{
			name:   "success_grep",
			cmd:    fmt.Sprintf("grep -R data %s", tmpDir), // NOLINT
			output: fmt.Sprintf("%s:random data\n", dataFile),
		},
		{
			name:   "success_echo_foobar",
			cmd:    "echo foobar",
			output: "foobar\n",
		},
		{
			name:   "success_echo_n_foobar",
			cmd:    "echo -n foobar",
			output: "foobar",
		},
		{
			name:   "success_cat_data",
			cmd:    fmt.Sprintf("cat %s", dataFile), // NOLINT
			output: "random data",
		},
		{
			name:   "success_cat_stdin",
			cmd:    "cat -",
			output: "random data",
			input:  "random data",
		},
	}

	if err := os.WriteFile(dataFile, []byte("random data"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%s, []byte('random data'), 0644) failed: %v", dataFile, err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.cmd, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: OutputCombined, Input: tc.input}
			res, err := WithContext(context.Background(), opts)
			if xerr, ok := AsExitError(err); ok {
				t.Errorf("run.WithContext(%v) failed with exitCode: %d, expected success.", opts, xerr.ExitCode())
			}
			if res.Output != tc.output {
				t.Errorf("run.WithContext(%v) failed with stdout: %s, expected empty stdout.", opts, res.Output)
			}
		})
	}
}

func TestCombinedOutputFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_foobar",
			command: "grep -R foobar /tmp/data",
		},
		{
			name:    "fail_cat_foobar",
			command: "cat /root/foobar",
		},
		{
			name:    "fail_grep_stdin",
			command: "grep foobar /dev/stdin",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Name: tokens[0], Args: tokens[1:], OutputType: OutputCombined}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}
		})
	}
}

func TestOutputTimeoutSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	dataFile := filepath.Join(tmpDir, "data")

	tests := []struct {
		name   string
		cmd    string
		output string
	}{
		{
			name:   "success_grep",
			cmd:    fmt.Sprintf("grep -R data %s", tmpDir), // NOLINT
			output: fmt.Sprintf("%s:random data\n", dataFile),
		},
		{
			name:   "success_echo_foobar",
			cmd:    "echo foobar",
			output: "foobar\n",
		},
		{
			name:   "success_echo_n_foobar",
			cmd:    "echo -n foobar",
			output: "foobar",
		},
		{
			name:   "success_cat_data",
			cmd:    fmt.Sprintf("cat %s", dataFile), // NOLINT
			output: "random data",
		},
		{
			name:   "success_cat_data_2",
			cmd:    "sleep 10", // NOLINT
			output: "random data",
		},
	}

	if err := os.WriteFile(dataFile, []byte("random data"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%s, []byte('random data'), 0644) failed: %v", dataFile, err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.cmd, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:], OutputType: OutputStdout}
			res, err := WithContext(context.Background(), opts)
			if xerr, ok := AsExitError(err); ok {
				t.Errorf("run.WithContext(%v) command failed with exitcode: %d, expected 0.", opts, xerr.ExitCode())
			}
			if res != nil && res.Output != tc.output {
				t.Errorf("run.WithContext(%v) command failed with stdout: %s, expected empty stdout.", opts, res.Output)
			}
		})
	}
}

func TestOutputTimeoutFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_foobar",
			command: "grep -R foobar /tmp/data",
		},
		{
			name:    "fail_cat_foobar",
			command: "cat /root/foobar",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:]}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}
		})
	}
}

func TestExecModeAsyncFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_foobar",
			command: "grepx _invalid_command_",
		},
		{
			name:    "fail_cat_foobar",
			command: "catx _invalid_command_",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:], ExecMode: ExecModeAsync}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}

			if xerr, ok := AsExitError(err); ok {
				t.Errorf("run.WithContext(%v) command failed with ExitError: %d, expected a non ExitError.", opts, xerr.ExitCode())
			}
		})
	}
}

func TestExecModeAsyncSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	dataFile := filepath.Join(tmpDir, "data")

	tests := []struct {
		name    string
		command string
		input   string
	}{
		{
			name:    "success_grep_foobar",
			command: fmt.Sprintf("grep data %s", tmpDir), // NOLINT
		},
		{
			name:    "fail_cat_foobar",
			command: fmt.Sprintf("cat %s", dataFile), // NOLINT
		},
		{
			name:    "success_cat_stdin",
			command: "cat -",
			input:   "data",
		},
	}

	if err := os.WriteFile(dataFile, []byte("random data"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%s, []byte('random data'), 0644) failed: %v", dataFile, err)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:], ExecMode: ExecModeDetach, Input: tc.input}
			res, err := WithContext(context.Background(), opts)
			if err != nil {
				t.Errorf("run.WithContext(%v) command failed with: %v, expected nil.", opts, err)
			}

			if res.OutputType != OutputNone {
				t.Errorf("run.WithContext(%v) command failed with outputType: %v, expected: %v.", opts, res.OutputType, OutputNone)
			}

			if res.Pid == 0 {
				t.Errorf("run.WithContext(%v) command failed with pid: %d, expected non-zero.", opts, res.Pid)
			}
		})
	}
}

func TestExitErrorFail(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{
			name:    "fail_grep_foobar",
			command: "grep -ZZ",
		},
		{
			name:    "fail_cat_foobar",
			command: "cat -ZZ",
		},
		{
			name:    "fail_grep_stdin",
			command: "grep foobar /dev/stdin",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tokens := strings.Split(tc.command, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:], ExecMode: ExecModeSync}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}

			if xerr, ok := AsExitError(err); !ok {
				t.Errorf("run.WithContext(%v) command failed with non ExitError: %v, expected an ExitError.", opts, xerr)
			}
		})
	}
}

func TestExitErrorFailFromScript(t *testing.T) {
	tests := []struct {
		name     string
		exitCode int
	}{
		{
			name:     "fail_script_exit_255",
			exitCode: 254,
		},
		{
			name:     "fail_script_exit_266",
			exitCode: 255,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptFile := filepath.Join(tmpDir, "script.sh")

			if err := os.WriteFile(scriptFile, []byte(fmt.Sprintf("#!/bin/bash\n exit %d", tc.exitCode)), 0755); err != nil {
				t.Fatalf("os.WriteFile(%s, []byte('exit %d'), 0644) failed: %v", scriptFile, tc.exitCode, err)
			}

			opts := Options{Timeout: 1 * time.Second, Name: scriptFile, ExecMode: ExecModeSync}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}

			xerr, ok := AsExitError(err)
			if !ok {
				t.Fatalf("run.WithContext(%v) command failed with non ExitError: %v, expected an ExitError.", opts, xerr)
			}

			if xerr.ExitCode() != tc.exitCode {
				t.Errorf("run.WithContext(%v) command failed with exitCode: %d, expected: %d.", opts, xerr.ExitCode(), tc.exitCode)
			}
		})
	}
}

func TestTimeoutError(t *testing.T) {
	tests := []struct {
		name       string
		outputType OutputType
	}{
		{
			name:       "output_none",
			outputType: OutputNone,
		},
		{
			name:       "output_stderr",
			outputType: OutputStderr,
		},
		{
			name:       "output_stdout",
			outputType: OutputStdout,
		},
		{
			name:       "output_combined",
			outputType: OutputCombined,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := "sleep 10"
			tokens := strings.Split(cmd, " ")
			opts := Options{Timeout: 1 * time.Second, Name: tokens[0], Args: tokens[1:], OutputType: tc.outputType, ExecMode: ExecModeSync}
			_, err := WithContext(context.Background(), opts)
			if err == nil {
				t.Errorf("run.WithContext(%v) command succeeded, expected failure.", opts)
			}
			if _, ok := AsTimeoutError(err); !ok {
				t.Errorf("run.WithContext(%v) command failed with non TimeoutError: %v, expected a TimeoutError.", opts, err)
			}
		})
	}
}

// numberedLines returns "line 1" through "line n".
func numberedLines(n int) []string {
	var lines []string
	for i := 1; i <= n; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	return lines
}

func TestStreamOutput(t *testing.T) {
	ctx := context.Background()

	// longLineLen is longer than bufio.MaxScanTokenSize, so a line of this
	// length is sent as one full chunk and then the rest.
	const longLineLen = bufio.MaxScanTokenSize + 100

	test := []struct {
		name       string
		cmd        string
		args       []string
		readDelay  time.Duration
		wantStdout []string
		wantStderr []string
		startErr   bool
		wantErr    bool
	}{
		{
			name:       "write_stdout",
			cmd:        "bash",
			args:       []string{"-c", "for i in {1..3}; do echo $i; sleep 0.01; done"},
			wantStdout: []string{"1", "2", "3"},
		},
		{
			name:       "write_stderr",
			cmd:        "bash",
			args:       []string{"-c", "for i in {4..6}; do echo $i >&2; sleep 0.01; done"},
			wantStderr: []string{"4", "5", "6"},
		},
		{
			name:       "write_both",
			cmd:        "bash",
			args:       []string{"-c", "for i in {7..9}; do echo $i && echo $(($i*2)) >&2; sleep 0.01; done"},
			wantStdout: []string{"7", "8", "9"},
			wantStderr: []string{"14", "16", "18"},
		},
		{
			name: "slow_reader_gets_last_line",
			cmd:  "bash",
			// The last line is written, and the command exits, while the reader is
			// still busy with the earlier lines.
			args:       []string{"-c", "for i in {1..10}; do echo $i; done; sleep 0.05; echo last"},
			readDelay:  10 * time.Millisecond,
			wantStdout: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "last"},
		},
		{
			name: "final_lines_right_before_exit",
			cmd:  "bash",
			// A burst of output, then two final lines and an immediate exit with no
			// trailing sleep.
			args:       []string{"-c", `for i in {1..200}; do echo "line $i"; done; echo "Script completed successfully"; echo "Exiting with code 0"`},
			readDelay:  5 * time.Millisecond,
			wantStdout: append(numberedLines(200), "Script completed successfully", "Exiting with code 0"),
		},
		{
			name: "long_line_sent_in_chunks",
			cmd:  "bash",
			// A line longer than bufio.MaxScanTokenSize, then more lines and exit 0.
			args:       []string{"-c", fmt.Sprintf(`head -c %d /dev/zero | tr '\0' x; echo; echo tail1; echo tail2`, longLineLen)},
			wantStdout: []string{strings.Repeat("x", bufio.MaxScanTokenSize), strings.Repeat("x", longLineLen-bufio.MaxScanTokenSize), "tail1", "tail2"},
		},
		{
			name: "long_line_after_burst_slow_reader",
			cmd:  "bash",
			// The command writes the long line and exits while the reader is still
			// busy with the earlier lines.
			args:       []string{"-c", fmt.Sprintf(`for i in {1..200}; do echo "line $i"; done; head -c %d /dev/zero | tr '\0' x; echo; echo tail`, longLineLen)},
			readDelay:  2 * time.Millisecond,
			wantStdout: append(numberedLines(200), strings.Repeat("x", bufio.MaxScanTokenSize), strings.Repeat("x", longLineLen-bufio.MaxScanTokenSize), "tail"),
		},
		{
			name:    "cmd_fails",
			cmd:     "bash",
			args:    []string{"-c", "exit 2"},
			wantErr: true,
		},
		{
			name:     "start_fails",
			cmd:      "unknown_cmd",
			startErr: true,
		},
	}

	scan := func(in <-chan string, delay time.Duration) []string {
		var out []string
		for s := range in {
			out = append(out, s)
			time.Sleep(delay)
		}
		return out
	}

	for _, tc := range test {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{OutputType: OutputStream, Name: tc.cmd, Args: tc.args}
			res, err := WithContext(ctx, opts)
			if (err != nil) != tc.startErr {
				t.Errorf("run.WithContext(%+v) error: %v, want error: %t", opts, err, tc.startErr)
			}

			if tc.startErr {
				return
			}

			if res.Pid == 0 {
				t.Errorf("run.WithContext(%+v) command failed to set pid, expected non-zero.", opts)
			}

			var gotStdout []string
			var gotStderr []string

			wg := sync.WaitGroup{}
			wg.Go(func() {
				gotStdout = scan(res.OutputScanners.StdOut, tc.readDelay)
			})
			wg.Go(func() {
				gotStderr = scan(res.OutputScanners.StdErr, tc.readDelay)
			})

			err = <-res.OutputScanners.Result
			if (err != nil) != tc.wantErr {
				t.Errorf("command exited with error: %v, want error: %t", err, tc.wantErr)
			}

			// Result is sent only after both output channels are closed.
			for name, ch := range map[string]<-chan string{"StdOut": res.OutputScanners.StdOut, "StdErr": res.OutputScanners.StdErr} {
				select {
				case line, ok := <-ch:
					if ok {
						t.Errorf("run.WithContext(%+v): %s sent %q after Result, want it closed before Result", opts, name, line)
					}
				default:
					t.Errorf("run.WithContext(%+v): %s is still open after Result, want it closed before Result", opts, name)
				}
			}

			wg.Wait()

			if diff := cmp.Diff(tc.wantStdout, gotStdout); diff != "" {
				t.Errorf("command ran with stdout diff (-want,+got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantStderr, gotStderr); diff != "" {
				t.Errorf("command ran with stderr diff (-want,+got):\n%s", diff)
			}
		})
	}
}

// backgroundPIDFile returns a path for a test script to write the PID of a
// background process to, and kills that process when the test ends.
func backgroundPIDFile(t *testing.T) string {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	// Cleanups run in reverse order, so this runs before t.TempDir's cleanup
	// removes pidFile.
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Errorf("os.ReadFile(%q) failed: %v, want the script to write its background PID to it", pidFile, err)
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Errorf("strconv.Atoi(%q) failed: %v", data, err)
			return
		}
		p, err := os.FindProcess(pid)
		if err != nil {
			t.Errorf("os.FindProcess(%d) failed: %v", pid, err)
			return
		}
		// The process may have already exited.
		_ = p.Kill()
	})
	return pidFile
}

func TestStreamOutputBackgroundProcess(t *testing.T) {
	// waitDelay must be long enough for the scanners to read the command's own
	// output on slow (for example, TSAN) builds, and well under the 3s sleep in
	// drops_output_after_wait_delay and the 10s limit on elapsed time below.
	const waitDelay = 500 * time.Millisecond

	// Each script writes the PID of its background process (or subshell) to
	// the file named by $1, so the test can kill it when it ends.
	tests := []struct {
		name         string
		script       string
		wantStdout   []string
		wantStderr   []string
		wantExitCode int
	}{
		{
			// The background sleep inherits stdout and stderr and keeps both open
			// after bash exits.
			name:       "holds_stdout_and_stderr",
			script:     `sleep 30 & echo $! > "$1"; echo done`,
			wantStdout: []string{"done"},
		},
		{
			// Stdout closes when bash exits, only stderr stays open.
			name:       "holds_stderr_only",
			script:     `sleep 30 > /dev/null & echo $! > "$1"; echo out; echo err >&2`,
			wantStdout: []string{"out"},
			wantStderr: []string{"err"},
		},
		{
			// The background process writes after waitDelay, when its output is no
			// longer read.
			name:       "drops_output_after_wait_delay",
			script:     `(sleep 3; echo late) & echo $! > "$1"; echo done`,
			wantStdout: []string{"done"},
		},
		{
			// The command's own exit code is kept when its output is still open.
			name:         "keeps_exit_code",
			script:       `sleep 30 & echo $! > "$1"; echo done; exit 2`,
			wantStdout:   []string{"done"},
			wantExitCode: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// bash -c sets $0 and $1 from the arguments after the script.
			opts := Options{OutputType: OutputStream, Name: "bash", Args: []string{"-c", tc.script, "bash", backgroundPIDFile(t)}}
			start := time.Now()
			res, err := streamOutput(t.Context(), opts, waitDelay)
			if err != nil {
				t.Fatalf("streamOutput(ctx, %+v, %v) failed: %v", opts, waitDelay, err)
			}

			var gotStdout, gotStderr []string
			var wg sync.WaitGroup
			wg.Go(func() {
				for line := range res.OutputScanners.StdOut {
					gotStdout = append(gotStdout, line)
				}
			})
			wg.Go(func() {
				for line := range res.OutputScanners.StdErr {
					gotStderr = append(gotStderr, line)
				}
			})

			err = <-res.OutputScanners.Result
			gotExitCode := 0
			if xerr, ok := AsExitError(err); ok {
				gotExitCode = xerr.ExitCode()
			} else if err != nil {
				t.Errorf("streamOutput(ctx, %+v, %v) result = %v, want nil or an ExitError", opts, waitDelay, err)
			}
			if gotExitCode != tc.wantExitCode {
				t.Errorf("streamOutput(ctx, %+v, %v) exit code = %d, want %d", opts, waitDelay, gotExitCode, tc.wantExitCode)
			}
			wg.Wait()
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Errorf("streamOutput(ctx, %+v, %v) result took %v, want less than 10s", opts, waitDelay, elapsed)
			}
			if diff := cmp.Diff(tc.wantStdout, gotStdout); diff != "" {
				t.Errorf("streamOutput(ctx, %+v, %v) stdout diff (-want +got):\n%s", opts, waitDelay, diff)
			}
			if diff := cmp.Diff(tc.wantStderr, gotStderr); diff != "" {
				t.Errorf("streamOutput(ctx, %+v, %v) stderr diff (-want +got):\n%s", opts, waitDelay, diff)
			}
		})
	}
}
