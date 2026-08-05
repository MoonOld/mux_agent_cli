package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
)

const (
	DefaultTimeout   = 10 * time.Second
	DefaultMaxOutput = 16 * 1024 * 1024
)

var ErrOutputLimit = errors.New("command output limit exceeded")

type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Signal   string
}

type Error struct {
	Command  string
	Args     []string
	ExitCode int
	Signal   string
	Stderr   string
	Stdout   string
	Code     string
	Cause    error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("unable to run %s: %v", e.Command, e.Cause)
	}
	if e.Code == "COMMAND_TIMEOUT" {
		return e.Command + " timed out"
	}
	if e.Code == "OUTPUT_LIMIT" {
		return e.Command + " produced too much output"
	}
	return fmt.Sprintf("%s exited with code %d", e.Command, e.ExitCode)
}

func (e *Error) Unwrap() error { return e.Cause }

type Options struct {
	Input          []byte
	Timeout        time.Duration
	MaxOutputBytes int
	Dir            string
	Env            []string
}

type Runner interface {
	Run(context.Context, string, []string, Options) (Result, error)
}

type ExecRunner struct{}

type cappedBuffer struct {
	buffer bytes.Buffer
	limit  int
	hit    bool
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if w.limit <= 0 {
		w.hit = true
		return len(p), ErrOutputLimit
	}
	remaining := w.limit - w.buffer.Len()
	if remaining <= 0 {
		w.hit = true
		return len(p), ErrOutputLimit
	}
	if len(p) > remaining {
		_, _ = w.buffer.Write(p[:remaining])
		w.hit = true
		return len(p), ErrOutputLimit
	}
	return w.buffer.Write(p)
}

func (ExecRunner) Run(parent context.Context, name string, args []string, options Options) (Result, error) {
	timeout := options.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx := parent
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	}
	defer cancel()

	limit := options.MaxOutputBytes
	if limit == 0 {
		limit = DefaultMaxOutput
	}
	stdout := &cappedBuffer{limit: limit}
	stderr := &cappedBuffer{limit: limit}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = bytes.NewReader(options.Input)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Dir = options.Dir
	if options.Env != nil {
		cmd.Env = options.Env
	}

	err := cmd.Run()
	result := Result{Stdout: stdout.buffer.String(), Stderr: stderr.buffer.String()}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
		if status := cmd.ProcessState.Sys(); status != nil {
			result.Signal = fmt.Sprint(status)
		}
	}
	if err == nil && !stdout.hit && !stderr.hit {
		return result, nil
	}

	commandError := &Error{
		Command: name, Args: append([]string(nil), args...), ExitCode: result.ExitCode,
		Signal: result.Signal, Stderr: result.Stderr, Stdout: result.Stdout,
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		commandError.Code = "COMMAND_TIMEOUT"
		commandError.Cause = context.DeadlineExceeded
	case stdout.hit || stderr.hit || errors.Is(err, io.ErrShortWrite):
		commandError.Code = "OUTPUT_LIMIT"
		commandError.Cause = ErrOutputLimit
	default:
		commandError.Cause = err
		var executableError *exec.Error
		if errors.As(err, &executableError) && errors.Is(executableError.Err, exec.ErrNotFound) {
			commandError.Code = "COMMAND_NOT_FOUND"
		}
	}
	return result, commandError
}
