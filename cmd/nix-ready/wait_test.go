package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// stopsWithin is how long a test gives a stopped wait to end, before it calls it stuck.
const stopsWithin = 30 * time.Second

// later changes a cache once the clock of a synctest bubble has moved on by after.
func later(after time.Duration, change func()) {
	go func() {
		time.Sleep(after)
		change()
	}()
}

// unreadable puts a folder where the cache would hold the narinfo of the path, and returns
// the error of a lookup there.
func unreadable(t *testing.T, cache fileCache, baseName string) string {
	t.Helper()
	file := filepath.Join(cache.folder, baseName[:32]+".narinfo")
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	return file + ": read " + file + ": is a directory"
}

func TestWaitPrintsEachLookAndThenTheResult(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStdout string
	}{
		{
			name: "as text",
			wantStdout: "waiting: 1 path is in no cache; next look in 1s\n" +
				"waiting: 1 path is in no cache; next look in 2s\n" +
				"waiting: 1 path is in no cache; next look in 4s\n" +
				"ready\n",
		},
		{
			name: "as JSON",
			args: []string{"--json"},
			wantStdout: `{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":1}` + "\n" +
				`{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":2}` + "\n" +
				`{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":4}` + "\n" +
				`{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				later(2*time.Second, func() { cache.hold(app, lib) })
				later(5*time.Second, func() { cache.hold(lib) })
				start := time.Now()

				code, stdout, stderr := invoke(t, machine(cache), "", append([]string{"wait", cache.in(app)}, tt.args...)...)

				wantOutcome(t, code, stdout, stderr, 0, tt.wantStdout, "")
				if waited := time.Since(start); waited != 7*time.Second {
					t.Errorf("wait took %v, want 7s", waited)
				}
			})
		})
	}
}

func TestWaitWaitsForASignatureByATrustedKey(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStdout string
	}{
		{
			name: "as text",
			wantStdout: "waiting: 1 path has no trusted signature; next look in 1s\n" +
				"waiting: 1 path is in no cache, 1 path has no trusted signature; next look in 2s\n" +
				"ready\n",
		},
		{
			name: "as JSON",
			args: []string{"--json"},
			wantStdout: `{"type":"progress","missingCount":0,"untrustedCount":1,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":1}` + "\n" +
				`{"type":"progress","missingCount":1,"untrustedCount":1,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":2}` + "\n" +
				`{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				cache.holdUnsigned(app)
				later(500*time.Millisecond, func() {
					cache.hold(app, lib, doc)
					cache.holdUnsigned(lib)
				})
				later(2*time.Second, func() {
					cache.hold(lib)
					cache.hold(doc)
				})
				start := time.Now()

				code, stdout, stderr := invoke(t, machine(cache), "", append([]string{"wait", cache.in(app)}, tt.args...)...)

				wantOutcome(t, code, stdout, stderr, 0, tt.wantStdout, "")
				if waited := time.Since(start); waited != 3*time.Second {
					t.Errorf("wait took %v, want 3s", waited)
				}
			})
		})
	}
}

func TestWaitWaitsForANARFile(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStdout string
	}{
		{
			name: "as text",
			wantStdout: "waiting: 1 path has no NAR file; next look in 1s\n" +
				"waiting: 1 path is in no cache, 1 path has no NAR file; next look in 2s\n" +
				"ready\n",
		},
		{
			name: "as JSON",
			args: []string{"--json"},
			wantStdout: `{"type":"progress","missingCount":0,"untrustedCount":0,"noNarFileCount":1,"unknownCount":0,"nextLookSeconds":1}` + "\n" +
				`{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":1,"unknownCount":0,"nextLookSeconds":2}` + "\n" +
				`{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				cache.hold(app, lib, doc)
				cache.hold(lib)
				later(500*time.Millisecond, func() { cache.holdNAR(app) })
				later(2*time.Second, func() {
					cache.hold(doc)
					cache.holdNAR(lib, doc)
				})
				start := time.Now()

				code, stdout, stderr := invoke(t, machine(cache), "", append([]string{"wait", "--nar-files", cache.in(app)}, tt.args...)...)

				wantOutcome(t, code, stdout, stderr, 0, tt.wantStdout, "")
				if waited := time.Since(start); waited != 3*time.Second {
					t.Errorf("wait took %v, want 3s", waited)
				}
			})
		})
	}
}

func TestWaitExitsWithOneWhenAPathStillHasNoNARFileAtTheLastLookBeforeTheTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.hold(app)

		code, stdout, stderr := invoke(t, machine(cache), "", "wait", "--nar-files", "--timeout", "2s", cache.in(app))

		wantOutcome(t, code, stdout, stderr, 1,
			"waiting: 1 path has no NAR file; next look in 1s\n"+
				"no NAR file "+cache.in(app)+"\nnot ready: 1 path has no NAR file\n", "")
	})
}

func TestWaitExitsWithOneWhenAPathIsStillUntrustedAtTheLastLookBeforeTheTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.holdUnsigned(app)

		code, stdout, stderr := invoke(t, machine(cache), "", "wait", "--timeout", "2s", cache.in(app))

		wantOutcome(t, code, stdout, stderr, 1,
			"waiting: 1 path has no trusted signature; next look in 1s\n"+
				"untrusted "+cache.in(app)+"\nnot ready: 1 path has no trusted signature\n", "")
	})
}

func TestWaitExitsWithOneWhenAPathIsStillMissingAtTheLastLookBeforeTheTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		start := time.Now()

		code, stdout, stderr := invoke(t, machine(cache), "", "wait", "--timeout", "4s", cache.in(app))

		wantOutcome(t, code, stdout, stderr, 1,
			"waiting: 1 path is in no cache; next look in 1s\n"+
				"waiting: 1 path is in no cache; next look in 2s\n"+
				"missing "+cache.in(app)+"\nnot ready: 1 path is in no cache\n", "")
		if waited := time.Since(start); waited != 3*time.Second {
			t.Errorf("wait took %v, want 3s: the last look starts a second before the limit", waited)
		}
	})
}

func TestWaitPrintsAPauseThatTheTimeLimitShortenedInWholeSeconds(t *testing.T) {
	tests := map[string]struct {
		args []string
		want string
	}{
		"as text": {nil, "waiting: 1 path is in no cache; next look in 1s\n"},
		"as JSON": {[]string{"--json"}, `{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":1}` + "\n"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				start := time.Now()

				_, stdout, _ := invoke(t, machine(cache), "", append([]string{"wait", "--timeout", "2500ms", cache.in(app)}, test.args...)...)

				if !strings.HasPrefix(stdout, test.want+test.want) || strings.Count(stdout, "\n") != 4-len(test.args) {
					t.Errorf("stdout = %q, want two looks that say %q and then the result", stdout, test.want)
				}
				if waited := time.Since(start); waited != 1500*time.Millisecond {
					t.Errorf("wait took %v, want 1.5s: the third look comes half a second after the second", waited)
				}
			})
		})
	}
}

func TestWaitEndsAtOnceOnALookupErrorThatWillNotPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.write(app[:32]+".narinfo", "StorePath: /nix/store/other\n")
		start := time.Now()

		code, stdout, stderr := invoke(t, machine(cache), "", "wait", cache.in(app))

		if code != 2 || !strings.HasPrefix(stdout, "unknown "+cache.in(app)+": ") || strings.Count(stdout, "\n") != 1 {
			t.Errorf("exit code = %d, stdout = %q, want 2 and one line for the path that is unknown", code, stdout)
		}
		if stderr != "nix-ready: 1 path could not be looked up\n" || time.Since(start) != 0 {
			t.Errorf("stderr = %q after %v, want the count of unknown paths at once", stderr, time.Since(start))
		}
	})
}

func TestWaitExitsWithTwoWhenALookupStillFailsAtTheTimeLimit(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantStdout func(unknown, missing, failure string) string
	}{
		{
			name: "as text",
			wantStdout: func(unknown, missing, failure string) string {
				return "waiting: 1 path is in no cache, 1 path could not be looked up; next look in 1s\n" +
					"unknown " + unknown + ": " + failure + "\n" +
					"unknown " + unknown + ": " + failure + "\n" +
					"missing " + missing + "\n"
			},
		},
		{
			name: "as JSON",
			args: []string{"--json"},
			wantStdout: func(unknown, missing, failure string) string {
				first := fmt.Sprintf(`{"path":%q,"error":%q}`, unknown, failure)
				return `{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":1,"firstUnknown":` + first + `,"nextLookSeconds":1}` + "\n" +
					fmt.Sprintf(`{"type":"result","status":"unknown","missing":[%q],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[`, missing) + first + "]}\n"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				failure := unreadable(t, cache, app)
				args := append([]string{"wait", "--timeout", "2s", cache.in(app), cache.in(lib)}, tt.args...)

				code, stdout, stderr := invoke(t, machine(cache), "", args...)

				wantOutcome(t, code, stdout, stderr, 2, tt.wantStdout(cache.in(app), cache.in(lib), failure),
					"nix-ready: 1 path could not be looked up\n")
			})
		})
	}
}

func TestWaitCountsTheUnknownPathsAndNamesTheFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		failure := unreadable(t, cache, app)
		unreadable(t, cache, lib)

		_, stdout, _ := invoke(t, machine(cache), "", "wait", "--timeout", "2s", cache.in(lib), cache.in(app))

		want := "waiting: 2 paths could not be looked up; next look in 1s\nunknown " + cache.in(app) + ": " + failure + "\n"
		if !strings.HasPrefix(stdout, want) {
			t.Errorf("stdout = %q, want it to start with %q", stdout, want)
		}
	})
}

// slowInput gives its text once the clock of a synctest bubble has moved on by after.
type slowInput struct {
	after time.Duration
	text  io.Reader
}

func (s *slowInput) Read(into []byte) (int, error) {
	time.Sleep(s.after)
	s.after = 0
	return s.text.Read(into)
}

func TestTheTimeLimitOfWaitStartsOnceStandardInputIsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		stdin := &slowInput{after: 5 * time.Second, text: strings.NewReader(cache.in(app) + "\n")}
		var stdout, stderr bytes.Buffer
		program := cli{stdin, &stdout, &stderr, machine(cache).run, machine(cache).getenv, noSignal}
		start := time.Now()

		code := program.run(context.Background(), []string{"wait", "--timeout", "4s", "--stdin"})

		wantOutcome(t, code, stdout.String(), stderr.String(), 1,
			"waiting: 1 path is in no cache; next look in 1s\n"+
				"waiting: 1 path is in no cache; next look in 2s\n"+
				"missing "+cache.in(app)+"\nnot ready: 1 path is in no cache\n", "")
		if waited := time.Since(start); waited != 8*time.Second {
			t.Errorf("wait took %v, want 8s: 5s for standard input and 3s to the last look", waited)
		}
	})
}

func TestWaitTakesThePathsAndCachesOfCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.hold(app, lib, doc)
		empty := newCache(t, "/nix/store")
		args := []string{
			"wait", "--timeout", "2s", "--stdin", "--cache", empty.address(), "--cache", cache.address(),
			"--allow-missing", cache.in(lib), "--json",
		}

		code, stdout, stderr := invoke(t, machine(empty), cache.in(app), args...)
		wantOutcome(t, code, stdout, stderr, 1, ""+
			`{"type":"progress","missingCount":1,"untrustedCount":0,"noNarFileCount":0,"unknownCount":0,"nextLookSeconds":1}`+"\n"+
			fmt.Sprintf(`{"type":"result","status":"notReady","missing":[%q],"untrusted":[],"noNarFile":[],"allowedMissing":[%q],"unknown":[]}`+"\n", cache.in(doc), cache.in(lib)), "")

		code, stdout, stderr = invoke(t, machine(empty), cache.in(app), append(args, "--outputs-only")...)
		wantOutcome(t, code, stdout, stderr, 0, `{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}`+"\n", "")
	})
}

func TestWaitFails(t *testing.T) {
	cache := newCache(t, "/nix/store")
	tests := []struct {
		name       string
		nix        standIn
		args       []string
		wantStderr string
	}{
		{"no path", machine(cache), nil, "nix-ready: no path to check\n"},
		{"no cache", standIn{storeDir: "/nix/store"}, []string{cache.in(app)}, "nix-ready: no cache to ask\n"},
		{
			"Nix does not answer", standIn{fails: true}, []string{cache.in(app)},
			"nix-ready: nix-instantiate: exit status 1: error: cannot read the settings\n",
		},
		{"a time limit of zero", machine(cache), []string{"--timeout", "0s", cache.in(app)}, "nix-ready: the --timeout of 0s is not more than zero\n"},
		{"a time limit below zero", machine(cache), []string{"--timeout=-1m", cache.in(app)}, "nix-ready: the --timeout of -1m0s is not more than zero\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, test.nix, "", append([]string{"wait"}, test.args...)...)
			wantOutcome(t, code, stdout, stderr, 2, "", test.wantStderr)
		})
	}
}

func TestWaitExplainsItsFlags(t *testing.T) {
	code, stdout, stderr := invoke(t, standIn{}, "", "wait", "--help")
	if code != 0 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q, want 0 and the help on standard error", code, stdout)
	}
	// Where a description wraps depends on the longest flag.
	unwrapped := strings.Join(strings.Fields(stderr), " ")
	for _, text := range []string{
		"--cache url", "--stdin", "--from-result file", "--allow-missing path", "--outputs-only", "--json",
		"--trusted-public-key key", "--no-check-sigs", "--nar-files",
		"in none with a trusted signature, or with --nar-files in none with its NAR file",
		"--timeout duration", "(default 10m0s)", "http_proxy, https_proxy, all_proxy, no_proxy", "1 at the last look before the time limit",
		"starts before the time limit by 1 second", "while one as long as it still fits", "the look before it decides",
		"for it that asking again does not change", "that was cut off had found a path: then the result is an error",
		"during the first look or during a look that", "The time limit starts with the first look", "read to its end before that, however long it takes",
	} {
		if !strings.Contains(unwrapped, text) {
			t.Errorf("the help does not say %q:\n%s", text, stderr)
		}
	}

	code, _, stderr = invoke(t, standIn{}, "", "wait", "--timeout", "10")
	if code != 2 || !strings.Contains(stderr, `invalid argument "10" for "--timeout" flag`) || !strings.Contains(stderr, "Usage: nix-ready wait") {
		t.Errorf("exit code = %d, stderr = %q, want 2, the flag's error and the usage of wait", code, stderr)
	}

	if _, _, stderr = invoke(t, standIn{}, "", "--help"); !strings.Contains(stderr, `"nix-ready wait --help" says more`) {
		t.Errorf("the help of nix-ready does not name wait:\n%s", stderr)
	}
}

// firstWrite tells when something was written to it for the first time.
type firstWrite struct {
	mu      sync.Mutex
	text    bytes.Buffer
	written chan struct{}
}

func (w *firstWrite) Write(text []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.text.Len() == 0 {
		close(w.written)
	}
	return w.text.Write(text)
}

func (w *firstWrite) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

func TestWaitStopsOnASignal(t *testing.T) {
	for name, signal := range map[string]syscall.Signal{"SIGINT": syscall.SIGINT, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			cache := newCache(t, "/nix/store")
			stdout := &firstWrite{written: make(chan struct{})}
			var stderr bytes.Buffer
			program := cli{strings.NewReader(""), stdout, &stderr, machine(cache).run, machine(cache).getenv, untilSignal}
			exitCode := make(chan int, 1)
			go func() { exitCode <- program.run(context.Background(), []string{"wait", cache.in(app)}) }()

			// The first look is printed once wait listens for signals.
			select {
			case <-stdout.written:
			case code := <-exitCode:
				t.Fatalf("wait ended with exit code %d before it printed a look: %s", code, stderr.String())
			}
			if err := syscall.Kill(syscall.Getpid(), signal); err != nil {
				t.Fatal(err)
			}

			if code := <-exitCode; code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if got, want := stderr.String(), "nix-ready: stopped by "+name+"\n"; got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
			if got := stdout.String(); !strings.HasPrefix(got, "waiting: ") || strings.Contains(got, "ready") {
				t.Errorf("stdout = %q, want looks and no result", got)
			}
		})
	}
}

func TestWaitStopsOnASignalWhileItReadsStandardInput(t *testing.T) {
	cache := newCache(t, "/nix/store")
	stdin, neverWritten := io.Pipe()
	defer neverWritten.Close()
	var stdout, stderr bytes.Buffer
	listening := make(chan struct{})
	program := cli{stdin, &stdout, &stderr, machine(cache).run, machine(cache).getenv, func(ctx context.Context) (context.Context, context.CancelFunc) {
		defer close(listening)
		return untilSignal(ctx)
	}}
	exitCode := make(chan int, 1)
	go func() { exitCode <- program.run(context.Background(), []string{"wait", "--stdin"}) }()

	<-listening
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	select {
	case code := <-exitCode:
		wantOutcome(t, code, stdout.String(), stderr.String(), 2, "", "nix-ready: stopped by SIGTERM\n")
	case <-time.After(stopsWithin):
		t.Errorf("wait still reads standard input %v after SIGTERM", stopsWithin)
	}
}

func TestWaitFailsWhenOutputCannotBeWritten(t *testing.T) {
	cache := newCache(t, "/nix/store")
	for _, format := range []string{"--stdin", "--json"} {
		var stderr bytes.Buffer
		program := cli{strings.NewReader(""), closedWriter{}, &stderr, machine(cache).run, machine(cache).getenv, noSignal}
		if code := program.run(context.Background(), []string{"wait", cache.in(app), format}); code != 2 {
			t.Errorf("exit code with %s = %d, want 2", format, code)
		}
		if got, want := stderr.String(), "nix-ready: closed\n"; got != want {
			t.Errorf("stderr with %s = %q, want %q", format, got, want)
		}
	}
}
