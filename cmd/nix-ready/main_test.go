package main

import (
	"bytes"
	"errors"
	"testing"
)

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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if got := stdout.String(); got != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", got, tt.wantStdout)
			}
			if gotUsage := stderr.Len() > 0; gotUsage != tt.wantUsage {
				t.Errorf("stderr = %q, want usage: %v", stderr.String(), tt.wantUsage)
			}
		})
	}
}

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestRunFailsWhenOutputCannotBeWritten(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"--version"}, closedWriter{}, &stderr); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if got, want := stderr.String(), "nix-ready: closed\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}
