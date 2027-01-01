package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// noSignal stands in for the handler of signals, which a synctest bubble cannot hold.
func noSignal(ctx context.Context) (context.Context, context.CancelFunc) {
	return ctx, func() {}
}

// invoke runs the command with a stand-in for the programs of Nix.
func invoke(t *testing.T, nix standIn, stdin string, args ...string) (exitCode int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	program := cli{strings.NewReader(stdin), &out, &errOut, nix.run, nix.getenv, noSignal}
	exitCode = program.run(context.Background(), args)
	return exitCode, out.String(), errOut.String()
}

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantUsage  bool
	}{
		{name: "version", args: []string{"--version"}, wantCode: 0, wantStdout: "nix-ready dev\n"},
		{name: "help", args: []string{"--help"}, wantCode: 0, wantUsage: true},
		{name: "no arguments", wantCode: 2, wantUsage: true},
		{name: "unknown flag", args: []string{"--no-such-flag"}, wantCode: 2, wantUsage: true},
		{name: "long flag with one dash", args: []string{"-version"}, wantCode: 2, wantUsage: true},
		{name: "operand after version", args: []string{"--version", "extra"}, wantCode: 2, wantUsage: true},
		{name: "operand before version", args: []string{"extra", "--version"}, wantCode: 2, wantUsage: true},
		{name: "unknown command", args: []string{"promote"}, wantCode: 2, wantUsage: true},
		{name: "command after version", args: []string{"--version", "check"}, wantCode: 2, wantUsage: true},
		{name: "version after command", args: []string{"check", "--version"}, wantCode: 2, wantUsage: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, standIn{}, "", tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if stdout != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			if gotUsage := strings.Contains(stderr, "Usage: nix-ready"); gotUsage != tt.wantUsage {
				t.Errorf("stderr = %q, want usage: %v", stderr, tt.wantUsage)
			}
		})
	}
}

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestRunFailsWhenOutputCannotBeWritten(t *testing.T) {
	var stderr bytes.Buffer
	program := cli{strings.NewReader(""), closedWriter{}, &stderr, standIn{}.run, standIn{}.getenv, noSignal}
	if code := program.run(context.Background(), []string{"--version"}); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if got, want := stderr.String(), "nix-ready: closed\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunNixDoesNotWaitForWhatAProgramLeftRunning(t *testing.T) {
	run := runNix(50 * time.Millisecond)

	_, err := run(t.Context(), "sh", "-c", "sleep 5 & echo said")
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("runNix() fails with %v, want %v", err, exec.ErrWaitDelay)
	}
}
