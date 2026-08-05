package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExecRunnerBoundsOutput(t *testing.T) {
	result, err := (ExecRunner{}).Run(context.Background(), os.Args[0], []string{"-test.run=TestCommandHelper", "--", "spam"}, Options{
		Env: append(os.Environ(), "MUX_AGENT_COMMAND_HELPER=spam"), MaxOutputBytes: 1024,
	})
	var commandError *Error
	if !errors.As(err, &commandError) || commandError.Code != "OUTPUT_LIMIT" {
		t.Fatalf("error = %#v, want OUTPUT_LIMIT", err)
	}
	if len(result.Stdout) > 1024 {
		t.Fatalf("stdout retained %d bytes, want <= 1024", len(result.Stdout))
	}
}

func TestExecRunnerTimesOutAndReapsProcess(t *testing.T) {
	started := time.Now()
	_, err := (ExecRunner{}).Run(context.Background(), os.Args[0], []string{"-test.run=TestCommandHelper", "--", "sleep"}, Options{
		Env: append(os.Environ(), "MUX_AGENT_COMMAND_HELPER=sleep"), Timeout: 25 * time.Millisecond,
	})
	var commandError *Error
	if !errors.As(err, &commandError) || commandError.Code != "COMMAND_TIMEOUT" {
		t.Fatalf("error = %#v, want COMMAND_TIMEOUT", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestExecRunnerIdentifiesMissingExecutable(t *testing.T) {
	_, err := (ExecRunner{}).Run(context.Background(), "mux-agent-command-that-does-not-exist", nil, Options{})
	var commandError *Error
	if !errors.As(err, &commandError) || commandError.Code != "COMMAND_NOT_FOUND" {
		t.Fatalf("error = %#v, want COMMAND_NOT_FOUND", err)
	}
}

func TestCommandHelper(t *testing.T) {
	switch os.Getenv("MUX_AGENT_COMMAND_HELPER") {
	case "spam":
		_, _ = fmt.Fprint(os.Stdout, strings.Repeat("x", 2*1024*1024))
		os.Exit(0)
	case "sleep":
		time.Sleep(5 * time.Second)
		os.Exit(0)
	}
}
