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

// Package run is a package with utilities for running command and handling
// results.
package run

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/GoogleCloudPlatform/galog"
)

var (
	// Client is the Runner running commands.
	Client RunnerInterface
)

// streamWaitDelay is the longest a streamed command's output is read after the
// command exits. It bounds both draining output the command wrote right before
// exiting and waiting on a background process that keeps the output pipes open.
const streamWaitDelay = 10 * time.Second

// RunnerInterface defines the runner running commands.
type RunnerInterface interface {
	WithContext(ctx context.Context, opts Options) (*Result, error)
}

// StreamOutput represents the output channels streaming command result.
// Executor takes care of closing all channels after all writes are completed.
// Caller must not try to close channel and should only read from these receive
// only channels.
type StreamOutput struct {
	// StdOut is the channel for stdout of a command.
	StdOut <-chan string
	// StdErr is the channel for stderr of a command.
	StdErr <-chan string
	// Result is the error returned by cmd.Wait(). It is sent after StdOut and
	// StdErr are closed. Output not read within streamWaitDelay after the
	// command exits is dropped. If that happens and the command succeeded,
	// Result is nil and a warning is logged. If the command failed, Result is
	// its *exec.ExitError and no warning is logged.
	//
	// Callers must read StdOut and StdErr concurrently until both are closed.
	// If either is left unread, the next line sent on it blocks and Result is
	// never sent, even after streamWaitDelay. With enough unread output, the
	// command also blocks writing.
	Result <-chan error
}

// Result represents the result of running commands.
type Result struct {
	// OutputType is the output type requested/configured with [Options].
	OutputType OutputType
	// Output is the output of the command, depending on the OutputType it could
	// be either, stdout, stderr, combined or none.
	Output string
	// OutputScanners is the scanner for the output of the command. This is set
	// only if the [Options] OutputType is OutputStream.
	OutputScanners *StreamOutput
	// Pid is the PID of the process that started the command. It's only set if
	// the [Options]` ExecMode is either ExecModeAsync or ExecModeDetack.
	Pid int
}

// Options represents the command options.
type Options struct {
	// OutputType is the output type requested/configured, it could be either:
	// stdout, stderr, combined or none.
	OutputType OutputType
	// Name is the command name.
	Name string
	// Args is the command arguments.
	Args []string
	// Input is written to the process stdin.
	Input string
	// Timeout is the timeout of the command. If it's not set (or set to 0) no
	// timeout will be set/assumed.
	Timeout time.Duration
	// ExecMode defines the process/command execution mode, i.e. blocking,
	// non-blocking, detaching etc.
	ExecMode ExecMode
	// Dir specifies the working directory of the command/process. If not
	// specified the exec.Command's Dir behavior is honored.
	Dir string
	// InheritEnv specifies whether to inherit the environment of the parent
	// process. If not specified the exec.Command's default behavior is honored.
	InheritEnv bool
}

// ExecMode represents the command execution mode: i.e. blocking, non-blocking,
// detaching etc.
type ExecMode int

// OutputType represents the output type of the command.
type OutputType int

// Runner implements the RunnerInterface and represents the runner running
// commands.
type Runner struct{}

const (
	// OutputStdout is the output enum for stdout output. The process' stderr is
	// still piped and buffered and is used in case of error (reported in the
	// returned error).
	OutputStdout OutputType = iota
	// OutputStderr is the output enum for stderr output. The process' stdout is
	// never piped and buffered.
	OutputStderr
	// OutputCombined is the output enum for stdout+stderr combined output.
	OutputCombined
	// OutputNone is the output enum for no output/quiet. The process' stderr is
	// still piped and buffered and is used in case of error (reported in the
	// returned error).
	OutputNone
	// OutputStream is the output enum for streaming output.
	OutputStream

	// ExecModeSync is the execution mode enum for sync processes(blocking).
	ExecModeSync ExecMode = iota
	// ExecModeAsync is the execution mode enum for async processes(non blocking).
	ExecModeAsync
	// ExecModeDetach is the execution mode enum for detached processes. The
	// operation is async as [ExecModeAsync] but it has the process group re-set
	// - the process will survive the callers process exit.
	ExecModeDetach
)

// init initializes the RunClient.
func init() {
	Client = Runner{}
}

// WithContext runs the command with the given [Options].
func WithContext(ctx context.Context, opts Options) (*Result, error) {
	return Client.WithContext(ctx, opts)
}

// WithContext runs the command with the given [Options].
func (rr Runner) WithContext(ctx context.Context, opts Options) (*Result, error) {
	var cancel context.CancelFunc

	mainContext := ctx
	if opts.Timeout != 0 {
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	timeoutResult := func(res *Result, err error) (*Result, error) {
		if err != nil && mainContext.Err() == nil && ctx.Err() != nil {
			return res, &TimeoutError{err: err}
		}
		return res, err
	}

	if opts.OutputType == OutputStream {
		return timeoutResult(streamOutput(ctx, opts, streamWaitDelay))
	}

	if opts.ExecMode == ExecModeAsync || opts.ExecMode == ExecModeDetach {
		return timeoutResult(start(ctx, opts))
	}

	if opts.OutputType == OutputCombined {
		return timeoutResult(combinedOutput(ctx, opts))
	}

	return timeoutResult(splitOutput(ctx, opts))
}

// streamOutput starts the command and streams the output and any errors on the
// channel. It reads the output for at most waitDelay after the command exits.
func streamOutput(ctx context.Context, opts Options, waitDelay time.Duration) (*Result, error) {
	galog.Debugf("Running command: %+v", opts)
	cmd := exec.CommandContext(ctx, opts.Name, opts.Args...)

	// Wait closes pipes from StdoutPipe and StderrPipe as soon as the command
	// exits, dropping output that was not read yet. With writers instead, Wait
	// returns only after all output is copied to them, or after WaitDelay
	// unless a write to them is blocked.
	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader, stderrWriter := io.Pipe()
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter
	cmd.WaitDelay = waitDelay

	outChan := make(chan string)
	errChan := make(chan string)
	doneChan := make(chan error, 1)

	if opts.InheritEnv {
		cmd.Env = os.Environ()
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("unable to start command: %w", err)
	}

	var scanners sync.WaitGroup
	scanners.Go(func() { scanPipe(stdoutReader, outChan) })
	scanners.Go(func() { scanPipe(stderrReader, errChan) })

	go func() {
		defer close(doneChan)
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) {
			galog.Warnf("Stopped reading output of %q %v after it exited; output may still have been draining, or a background process it started may still hold its stdout or stderr", opts.Name, waitDelay)
			err = nil
		}
		// Let the scanners read to EOF and send the remaining lines.
		stdoutWriter.Close()
		stderrWriter.Close()
		scanners.Wait()
		doneChan <- err
	}()

	output := &StreamOutput{StdOut: outChan, StdErr: errChan, Result: doneChan}
	res := &Result{OutputType: OutputStream, OutputScanners: output, Pid: cmd.Process.Pid}

	return res, nil
}

// scanPipe reads lines from the pipe and sends them on the channel until the
// pipe is closed. A line longer than bufio.MaxScanTokenSize is sent in chunks
// of at most that size, so the pipe is always read to EOF.
func scanPipe(pipe *io.PipeReader, streamOut chan<- string) {
	defer func() {
		// Closing unblocks the writer if reading stopped early. Close always
		// returns nil for an *io.PipeReader.
		pipe.Close()
		close(streamOut)
	}()

	reader := bufio.NewReaderSize(pipe, bufio.MaxScanTokenSize)
	// afterChunk is true if the last string sent was a chunk of a longer line.
	afterChunk := false
	for {
		line, isPrefix, err := reader.ReadLine()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				galog.Errorf("Failed to read command output: %v", err)
			}
			return
		}
		if !isPrefix {
			// ReadLine drops "\n" and "\r\n" but keeps a '\r' at EOF, which
			// bufio.ScanLines drops. Drop one trailing '\r' from every complete
			// line, so a line ending in "\r\r\n" loses both.
			line = bytes.TrimSuffix(line, []byte{'\r'})
			// After a chunk, an empty line is only the line ending of the chunked
			// line, not a line of output.
			if afterChunk && len(line) == 0 {
				afterChunk = false
				continue
			}
		}
		afterChunk = isPrefix
		streamOut <- string(line)
	}
}

// splitOutput runs the requested command but only reads either stdout or stderr
// output. In case of error the output is merged with the error, in case of
// success the output is set to [Result]'s Output field. The requested
// OutputType is set to [Result]'s OutputType field.
func splitOutput(ctx context.Context, opts Options) (*Result, error) {
	galog.Debugf("Running command: %+v", opts)

	cmd := exec.CommandContext(ctx, opts.Name, opts.Args...)

	var stdout, stderr bytes.Buffer
	var resOutput *bytes.Buffer

	cmd.Stderr = &stderr
	cmd.Dir = opts.Dir

	if err := writeToStdin(cmd, opts.Input); err != nil {
		return nil, fmt.Errorf("failed to write input in splitOutput: %v", err)
	}

	// stderr is always piped and buffered as we always want to report it in case
	// of error - it's added to the returned error.
	if opts.OutputType == OutputStderr {
		resOutput = &stderr
	} else if opts.OutputType == OutputStdout {
		cmd.Stdout = &stdout
		resOutput = &stdout
	}

	// Inherit the environment of the parent process.
	if opts.InheritEnv {
		cmd.Env = os.Environ()
	}

	if err := cmd.Run(); err != nil {
		return nil, errorWithOutput(err, stderr.String())
	}

	return &Result{OutputType: opts.OutputType, Output: resOutput.String()}, nil
}

// combinedOutput runs the requested command and reads the combined output (both
// stdout and stderr). In case of error the combined output is merged with the
// error, in case of success the output is set to [Result]'s Output field. The
// requested OutputType is set to [Result]'s OutputType field.
func combinedOutput(ctx context.Context, opts Options) (*Result, error) {
	galog.Debugf("Running command: %+v", opts)

	cmd := exec.CommandContext(ctx, opts.Name, opts.Args...)
	cmd.Dir = opts.Dir
	if err := writeToStdin(cmd, opts.Input); err != nil {
		return nil, fmt.Errorf("failed to write input in combinedOutput: %v", err)
	}
	if opts.InheritEnv {
		cmd.Env = os.Environ()
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, errorWithOutput(err, string(output))
	}
	return &Result{OutputType: opts.OutputType, Output: string(output)}, nil
}

func writeToStdin(cmd *exec.Cmd, input string) error {
	if input == "" { // NOMUTANTS -- Writing "" is a noop, checking for it saves us a syscall in some cases.
		return nil
	}
	stdinpipe, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("failed to obtain pipe to stdin: %v", err)
	}
	defer stdinpipe.Close()
	if b, err := fmt.Fprint(stdinpipe, input); err != nil {
		return fmt.Errorf("failed to write to stdin pipe: %v", err)
	} else if b != len(input) {
		return fmt.Errorf("attempted to write %d bytes but wrote %d", len(input), b)
	}
	return nil
}

// TimeoutError is the error type returned when a command execution times out.
type TimeoutError struct {
	err error
}

// Error returns the error message.
func (e *TimeoutError) Error() string {
	return e.err.Error()
}

// AsTimeoutError returns a TimeoutError if the error is a TimeoutError.
func AsTimeoutError(err error) (*TimeoutError, bool) {
	var ee *TimeoutError

	if err == nil {
		return nil, false
	}

	if errors.As(err, &ee) {
		return ee, true
	}

	return nil, false
}

// errorWithOutput merges an error with a command's output.
func errorWithOutput(err error, output string) error {
	if output == "" {
		return err
	}
	return fmt.Errorf("%w; %s", err, output)
}

// AsExitError returns an ExitError if the error is an ExitError.
func AsExitError(err error) (*exec.ExitError, bool) {
	var ee *exec.ExitError

	if err == nil {
		return nil, false
	}

	if errors.As(err, &ee) {
		return ee, true
	}

	return nil, false
}
