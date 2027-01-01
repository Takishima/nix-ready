package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust/trusttest"
)

const (
	app = "00000000000000000000000000000001-app"
	lib = "00000000000000000000000000000002-lib"
	doc = "00000000000000000000000000000003-doc"
)

// standIn answers as nix-instantiate, nix and the environment would on a machine with
// these settings. The machine trusts the key that a fileCache signs with, unless it names keys.
type standIn struct {
	storeDir       string
	substituters   []string
	netrcFile      string
	trustedKeys    []string
	secretKeyFiles []string
	signaturesOff  bool
	fails          bool
	environment    map[string]string
}

func (s standIn) getenv(name string) string {
	return s.environment[name]
}

func (s standIn) run(_ context.Context, program string, _ ...string) ([]byte, error) {
	switch {
	case s.fails:
		return nil, errors.New("exit status 1: error: cannot read the settings")
	case program == "nix-instantiate":
		return json.Marshal(s.storeDir)
	}
	type setting struct {
		Value any `json:"value"`
	}
	trustedKeys := s.trustedKeys
	if trustedKeys == nil {
		trustedKeys = []string{trusttest.PublicKey}
	}
	return json.Marshal(map[string]setting{
		"substituters":        {s.substituters},
		"netrc-file":          {s.netrcFile},
		"require-sigs":        {!s.signaturesOff},
		"trusted-public-keys": {trustedKeys},
		"secret-key-files":    {append([]string{}, s.secretKeyFiles...)},
	})
}

type fileCache struct {
	t        *testing.T
	folder   string
	storeDir string
}

func newCache(t *testing.T, storeDir string) fileCache {
	t.Helper()
	cache := fileCache{t, t.TempDir(), storeDir}
	cache.write("nix-cache-info", "StoreDir: "+storeDir+"\n")
	return cache
}

func (c fileCache) address() string {
	return "file://" + c.folder
}

func (c fileCache) write(file, content string) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.folder, file), []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// hold writes a narinfo with a signature by the key of trusttest.
func (c fileCache) hold(baseName string, references ...string) {
	c.t.Helper()
	c.write(baseName[:32]+".narinfo", trusttest.Sign(c.t, storepath.Dir(c.storeDir), c.unsigned(baseName, references...)))
}

func (c fileCache) holdUnsigned(baseName string, references ...string) {
	c.t.Helper()
	c.write(baseName[:32]+".narinfo", c.unsigned(baseName, references...))
}

// holdNAR writes the file that the narinfo of hold names.
func (c fileCache) holdNAR(baseNames ...string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Join(c.folder, "nar"), 0o700); err != nil {
		c.t.Fatal(err)
	}
	for _, baseName := range baseNames {
		c.write("nar/"+baseName[:32]+".nar", "a NAR file")
	}
}

func (c fileCache) unsigned(baseName string, references ...string) string {
	return "StorePath: " + c.in(baseName) + "\n" +
		"URL: nar/" + baseName[:32] + ".nar\n" +
		"NarHash: sha256:0hk5p0nnk6ma30l7d8c91gj2az9db0nw5yxzj4g7y8bi4ar916b6\n" +
		"NarSize: 1\n" +
		"References: " + strings.Join(references, " ") + "\n"
}

func (c fileCache) in(baseName string) string {
	return c.storeDir + "/" + baseName
}

// machine is a stand-in whose only substituter is the cache.
func machine(cache fileCache) standIn {
	return standIn{storeDir: cache.storeDir, substituters: []string{cache.address()}, netrcFile: "/etc/nix/netrc"}
}

func wantOutcome(t *testing.T, gotCode int, gotStdout, gotStderr string, wantCode int, wantStdout, wantStderr string) {
	t.Helper()
	if gotCode != wantCode {
		t.Errorf("exit code = %d, want %d", gotCode, wantCode)
	}
	if gotStdout != wantStdout {
		t.Errorf("stdout = %q, want %q", gotStdout, wantStdout)
	}
	if gotStderr != wantStderr {
		t.Errorf("stderr = %q, want %q", gotStderr, wantStderr)
	}
}

func TestCheckSaysReady(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib)
	cache.hold(lib)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--json", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 0, `{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}`+"\n", "")
}

func TestCheckSaysNotReadyAndNamesWhatIsMissing(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, doc)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1,
		"missing "+cache.in(lib)+"\nmissing "+cache.in(doc)+"\nnot ready: 2 paths are in no cache\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", cache.in(app), "--json")
	wantOutcome(t, code, stdout, stderr, 1, fmt.Sprintf(
		`{"type":"result","status":"notReady","missing":[%q,%q],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[]}`+"\n", cache.in(lib), cache.in(doc)), "")
}

func TestCheckListsAPathThatMayBeMissingApart(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, doc)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", cache.in(app), "--allow-missing", cache.in(lib)+"/lib")
	wantOutcome(t, code, stdout, stderr, 1,
		"missing on purpose "+cache.in(lib)+"\nmissing "+cache.in(doc)+"\nnot ready: 1 path is in no cache\n", "")

	allowBoth := []string{"check", cache.in(app), "--allow-missing", cache.in(lib), "--allow-missing=" + cache.in(doc)}
	code, stdout, stderr = invoke(t, machine(cache), "", allowBoth...)
	wantOutcome(t, code, stdout, stderr, 0,
		"missing on purpose "+cache.in(lib)+"\nmissing on purpose "+cache.in(doc)+"\nready\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", append(allowBoth, "--json")...)
	wantOutcome(t, code, stdout, stderr, 0, fmt.Sprintf(
		`{"type":"result","status":"ready","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[%q,%q],"unknown":[]}`+"\n", cache.in(lib), cache.in(doc)), "")
}

func TestCheckSaysNotReadyAndNamesWhatNoTrustedKeySigned(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, doc)
	cache.holdUnsigned(lib)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, "untrusted "+cache.in(lib)+"\nmissing "+cache.in(doc)+
		"\nnot ready: 1 path is in no cache, 1 path has no trusted signature\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--json", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, fmt.Sprintf(
		`{"type":"result","status":"notReady","missing":[%q],"untrusted":[%q],"noNarFile":[],"allowedMissing":[],"unknown":[]}`+"\n", cache.in(doc), cache.in(lib)), "")

	cache.holdUnsigned(doc)
	code, stdout, stderr = invoke(t, machine(cache), "", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1,
		"untrusted "+cache.in(lib)+"\nuntrusted "+cache.in(doc)+"\nnot ready: 2 paths have no trusted signature\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", cache.in(app), "--allow-missing", cache.in(lib), "--allow-missing", cache.in(doc))
	wantOutcome(t, code, stdout, stderr, 0, "missing on purpose "+cache.in(lib)+"\nmissing on purpose "+cache.in(doc)+"\nready\n", "")
}

func TestCheckLooksForNARFilesOnRequest(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib, doc)
	cache.hold(lib)
	cache.holdNAR(app)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, "missing "+cache.in(doc)+"\nnot ready: 1 path is in no cache\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--nar-files", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, "no NAR file "+cache.in(lib)+"\nmissing "+cache.in(doc)+
		"\nnot ready: 1 path is in no cache, 1 path has no NAR file\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--nar-files", "--json", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, fmt.Sprintf(
		`{"type":"result","status":"notReady","missing":[%q],"untrusted":[],"noNarFile":[%q],"allowedMissing":[],"unknown":[]}`+"\n", cache.in(doc), cache.in(lib)), "")

	cache.hold(doc)
	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--nar-files", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1,
		"no NAR file "+cache.in(lib)+"\nno NAR file "+cache.in(doc)+"\nnot ready: 2 paths have no NAR file\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--nar-files", cache.in(app), "--allow-missing", cache.in(lib), "--allow-missing", cache.in(doc))
	wantOutcome(t, code, stdout, stderr, 0, "missing on purpose "+cache.in(lib)+"\nmissing on purpose "+cache.in(doc)+"\nready\n", "")

	cache.holdNAR(lib, doc)
	code, stdout, stderr = invoke(t, machine(cache), "", "check", "--nar-files", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")
}

func TestCheckTakesAPathWithoutASignatureWhereNixWould(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.holdUnsigned(app)
	damagedKey := standIn{storeDir: "/nix/store", trustedKeys: []string{"damaged"}}
	tests := []struct {
		name string
		nix  standIn
		args []string
	}{
		{"with --no-check-sigs", machine(cache), []string{"--no-check-sigs"}},
		{"with --no-check-sigs, which reads no key", damagedKey, []string{"--no-check-sigs", "--cache", cache.address()}},
		{"with require-sigs off", standIn{storeDir: "/nix/store", signaturesOff: true}, []string{"--cache", cache.address()}},
		{"with require-sigs off, which reads no key", standIn{storeDir: "/nix/store", signaturesOff: true, trustedKeys: []string{"damaged"}}, []string{"--cache", cache.address()}},
		{"from a cache that --cache marks as trusted", machine(cache), []string{"--cache", cache.address() + "?trusted=true"}},
		{"from a substituter marked as trusted", standIn{storeDir: "/nix/store", substituters: []string{cache.address() + "?trusted=1"}}, nil},
		{
			"from a substituter marked as trusted, which reads no key",
			standIn{storeDir: "/nix/store", substituters: []string{cache.address() + "?trusted=1"}, trustedKeys: []string{"damaged"}}, nil,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, test.nix, "", append([]string{"check", cache.in(app)}, test.args...)...)
			wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")
		})
	}
}

func TestCheckTakesTheKeysOfTheFlagInPlaceOfThoseOfNix(t *testing.T) {
	const otherKey = "other-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY="
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	untrusted := "untrusted " + cache.in(app) + "\nnot ready: 1 path has no trusted signature\n"
	trustsNoKey := standIn{storeDir: "/nix/store", substituters: []string{cache.address()}, trustedKeys: []string{}}
	tests := []struct {
		name       string
		nix        standIn
		args       []string
		wantCode   int
		wantStdout string
	}{
		{"Nix trusts no key", trustsNoKey, nil, 1, untrusted},
		{"the flag names the key", trustsNoKey, []string{"--trusted-public-key", trusttest.PublicKey}, 0, "ready\n"},
		{"the flag names two keys", trustsNoKey, []string{"--trusted-public-key", otherKey, "--trusted-public-key=" + trusttest.PublicKey}, 0, "ready\n"},
		{"one value of the flag names two keys, as a line of nix.conf does", trustsNoKey, []string{"--trusted-public-key", otherKey + "  " + trusttest.PublicKey + "\n"}, 0, "ready\n"},
		{"the flag names another key than Nix trusts", machine(cache), []string{"--trusted-public-key", otherKey}, 1, untrusted},
		{
			"the flag names another key, with require-sigs off",
			standIn{storeDir: "/nix/store", substituters: []string{cache.address()}, signaturesOff: true},
			[]string{"--trusted-public-key", otherKey}, 1, untrusted,
		},
		{
			"the flag names another key, and --cache marks the cache as trusted", trustsNoKey,
			[]string{"--trusted-public-key", otherKey, "--cache", cache.address() + "?trusted=true"}, 0, "ready\n",
		},
		{
			"the flag names the key, and Nix has a key and a secret key file that are damaged",
			standIn{storeDir: "/nix/store", substituters: []string{cache.address()}, trustedKeys: []string{"damaged"}, secretKeyFiles: []string{cache.folder + "/nix-cache-info"}},
			[]string{"--trusted-public-key", trusttest.PublicKey}, 0, "ready\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, test.nix, "", append([]string{"check", cache.in(app)}, test.args...)...)
			wantOutcome(t, code, stdout, stderr, test.wantCode, test.wantStdout, "")
		})
	}
}

func TestCheckExitsWithTwoWhenACacheGivesNoAnswer(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib)
	ofAnotherStore := newCache(t, "/gnu/store")
	failure := fmt.Sprintf(`%s: it is for the store directory "/gnu/store", not "/nix/store"`, ofAnotherStore.address())
	args := []string{"check", "--cache", ofAnotherStore.address(), "--cache", cache.address(), cache.in(app), "--allow-missing", cache.in(lib)}

	code, stdout, stderr := invoke(t, machine(cache), "", args...)
	wantOutcome(t, code, stdout, stderr, 2,
		"unknown "+cache.in(lib)+": "+failure+"\n", "nix-ready: 1 path could not be looked up\n")

	code, stdout, stderr = invoke(t, machine(cache), "", append(args, "--json")...)
	wantOutcome(t, code, stdout, stderr, 2, fmt.Sprintf(
		`{"type":"result","status":"unknown","missing":[],"untrusted":[],"noNarFile":[],"allowedMissing":[],"unknown":[{"path":%q,"error":%q}]}`+"\n", cache.in(lib), failure),
		"nix-ready: 1 path could not be looked up\n")
}

// The cache has no address of its own: only the proxy answers for it.
func TestCheckAsksACacheThroughTheProxyOfTheEnvironment(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	proxy := httptest.NewServer(http.FileServer(http.Dir(cache.folder)))
	t.Cleanup(proxy.Close)
	nix := standIn{storeDir: "/nix/store", environment: map[string]string{"http_proxy": proxy.URL}}

	code, stdout, stderr := invoke(t, nix, "", "check", "--cache", "http://cache.example.org", cache.in(app))

	wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")
}

func TestCheckLogsNothingThatACacheSendsUnasked(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	hungUp := make(chan struct{})
	cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nix-cache-info" {
			io.WriteString(w, "StoreDir: /nix/store\n")
			return
		}
		connection, _, _ := w.(http.Hijacker).Hijack()
		defer connection.Close()
		io.WriteString(connection, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\ns3cret")
		io.Copy(io.Discard, connection)
		close(hungUp)
	}))
	t.Cleanup(cache.Close)

	code, _, _ := invoke(t, standIn{storeDir: "/nix/store"}, "", "check", "--cache", cache.URL, "/nix/store/"+app)
	// Go logs before it hangs up.
	<-hungUp

	if code != 1 || logged.Len() != 0 {
		t.Errorf("exit code = %d, and Go's logger wrote %q, want 1 and nothing", code, logged.String())
	}
}

func TestCheckExitsWithTwoWhenTheProxyCannotBeUsed(t *testing.T) {
	nix := standIn{storeDir: "/nix/store", environment: map[string]string{"HTTPS_PROXY": "ftp://user:secret@proxy.example.org"}}

	code, stdout, stderr := invoke(t, nix, "", "check", "--cache", "https://cache.example.org", "/nix/store/"+app)

	wantOutcome(t, code, stdout, stderr, 2,
		"unknown /nix/store/"+app+`: Get "https://cache.example.org/nix-cache-info": the proxy in HTTPS_PROXY has a scheme that is `+
			"none of http, https, socks, socks4, socks4a, socks5 and socks5h\n",
		"nix-ready: 1 path could not be looked up\n")
}

func TestCheckPrintsAnErrorOfSeveralLinesOnOne(t *testing.T) {
	first, second := newCache(t, "/gnu/store"), newCache(t, "/gnu/store")
	nix := standIn{storeDir: "/nix/store", substituters: []string{first.address(), second.address()}}

	code, stdout, stderr := invoke(t, nix, "", "check", "/nix/store/"+app, "/nix/store/"+lib)
	if code != 2 || strings.Count(stdout, "\n") != 2 || !strings.Contains(stdout, `"/nix/store"; `+second.address()) {
		t.Errorf("exit code = %d, stdout = %q, want 2 and one line for each path", code, stdout)
	}
	if want := "nix-ready: 2 paths could not be looked up\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestCheckTakesFlagsBeforeAndAfterPaths(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	cache.hold(lib)
	noCache := standIn{storeDir: "/nix/store"}

	for _, args := range [][]string{
		{"--cache", cache.address(), cache.in(app), cache.in(lib)},
		{cache.in(app), "--cache", cache.address(), cache.in(lib)},
		{cache.in(app), cache.in(lib), "--cache=" + cache.address()},
		{"--cache", cache.address(), "--", cache.in(app), cache.in(lib)},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := invoke(t, noCache, "", append([]string{"check"}, args...)...)
			wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")
		})
	}

	workingDir := t.TempDir()
	t.Chdir(workingDir)
	code, stdout, stderr := invoke(t, noCache, "", "check", "--cache", cache.address(), "--", cache.in(app), "--json")
	wantOutcome(t, code, stdout, stderr, 2, "", `nix-ready: "--json" is not a store path: it is not in /nix/store, `+
		"and it could not be followed there: readlink "+filepath.Join(physical(t, workingDir), "--json")+": no such file or directory\n")
}

// physical names a folder as the kernel does: a temporary folder may stand behind a link.
func physical(t *testing.T, folder string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestCheckAsksTheGivenCachesInPlaceOfTheSubstituters(t *testing.T) {
	substituter, given := newCache(t, "/nix/store"), newCache(t, "/nix/store")
	substituter.hold(app)

	code, stdout, stderr := invoke(t, machine(substituter), "", "check", "--cache", given.address(), substituter.in(app))
	wantOutcome(t, code, stdout, stderr, 1, "missing "+substituter.in(app)+"\nnot ready: 1 path is in no cache\n", "")
}

func TestCheckTakesTheStoreDirectoryFromNix(t *testing.T) {
	cache := newCache(t, "/gnu/store")
	cache.hold(app, lib)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", "/gnu/store/"+app+"/bin/app")
	wantOutcome(t, code, stdout, stderr, 1, "missing /gnu/store/"+lib+"\nnot ready: 1 path is in no cache\n", "")

	code, stdout, stderr = invoke(t, machine(cache), "", "check", "/nix/store/"+app)
	wantOutcome(t, code, stdout, stderr, 2, "", `nix-ready: "/nix/store/`+app+`" is not a store path: it is not in /gnu/store, `+
		"and it could not be followed there: readlink /nix/store/"+app+": no such file or directory\n")
}

func TestCheckNamesTheNetrcFileOfNixForALoginInAnAddress(t *testing.T) {
	nix := standIn{storeDir: "/nix/store", netrcFile: "/home/user/netrc"}

	code, stdout, stderr := invoke(t, nix, "", "check", "--cache", "https://name:secret@cache.example", "/nix/store/"+app)
	if code != 2 || !strings.Contains(stdout, "it belongs in the netrc file /home/user/netrc") || strings.Contains(stdout+stderr, "secret") {
		t.Errorf("exit code = %d, stdout = %q, stderr = %q, want 2 and the netrc file named", code, stdout, stderr)
	}
}

func TestCheckTakesPathsFromThreeSources(t *testing.T) {
	cache := newCache(t, "/nix/store")
	resultFile := filepath.Join(t.TempDir(), "result.json")
	results := fmt.Sprintf(`{"results": [{"type": "BUILD", "attr": "doc", "success": true, "outputs": {"out": %q}}]}`, cache.in(doc))
	if err := os.WriteFile(resultFile, []byte(results), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := invoke(t, machine(cache), cache.in(lib)+"\n", "check", cache.in(app), "--stdin", "--from-result", resultFile)
	wantOutcome(t, code, stdout, stderr, 1,
		"missing "+cache.in(app)+"\nmissing "+cache.in(lib)+"\nmissing "+cache.in(doc)+"\nnot ready: 3 paths are in no cache\n", "")

	code, stdout, stderr = invoke(t, machine(cache), cache.in(lib)+"\n", "check", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 1, "missing "+cache.in(app)+"\nnot ready: 1 path is in no cache\n", "")
}

func TestCheckFollowsALinkInTheWorkingDirectory(t *testing.T) {
	cache := newCache(t, "/nix/store")
	workingDir := t.TempDir()
	if err := os.Symlink(cache.in(app), filepath.Join(workingDir, "result")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(workingDir)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", "./result")
	wantOutcome(t, code, stdout, stderr, 1, "missing "+cache.in(app)+"\nnot ready: 1 path is in no cache\n", "")
}

func TestCheckStartsARelativePathWhereTheKernelDoes(t *testing.T) {
	cache := newCache(t, "/nix/store")
	root := t.TempDir()
	for _, folder := range []string{"real/sub", "named"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"named/link":   filepath.Join(root, "real/sub"),
		"real/result":  cache.in(app),
		"named/result": cache.in(lib),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(filepath.Join(root, "named/link"))

	code, stdout, stderr := invoke(t, machine(cache), "", "check", "../result")
	wantOutcome(t, code, stdout, stderr, 1, "missing "+cache.in(app)+"\nnot ready: 1 path is in no cache\n", "")
}

func TestCheckWithOutputsOnlyFollowsNoReference(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app, lib)

	code, stdout, stderr := invoke(t, machine(cache), "", "check", "--outputs-only", cache.in(app))
	wantOutcome(t, code, stdout, stderr, 0, "ready\n", "")
}

func TestCheckFails(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	inStore := cache.in(app)
	folder := t.TempDir()
	noResults := filepath.Join(folder, "no-results.json")
	if err := os.WriteFile(noResults, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	noFile := filepath.Join(folder, "no-such-file.json")
	outside := filepath.Join(folder, "app")
	notInStore := `nix-ready: "` + outside + `" is not a store path: it is not in /nix/store, ` +
		"and it could not be followed there: readlink " + outside + ": no such file or directory\n"

	tests := []struct {
		name       string
		nix        standIn
		args       []string
		wantStderr string
	}{
		{"no path", machine(cache), nil, "nix-ready: no path to check\n"},
		{"no path on standard input", machine(cache), []string{"--stdin"}, "nix-ready: no path to check\n"},
		{"no cache", standIn{storeDir: "/nix/store"}, []string{inStore}, "nix-ready: no cache to ask\n"},
		{"an empty path", machine(cache), []string{inStore, ""}, `nix-ready: "" is not a store path: it is empty` + "\n"},
		{"a path outside the store", machine(cache), []string{inStore, outside}, notInStore},
		{
			"a path that may be missing outside the store", machine(cache),
			[]string{inStore, "--allow-missing", outside}, notInStore,
		},
		{
			"no result file", machine(cache), []string{"--from-result", noFile},
			"nix-ready: open " + noFile + ": no such file or directory\n",
		},
		{
			"a file without results", machine(cache), []string{"--from-result", noResults},
			"nix-ready: " + noResults + `: it has no "results", as a result file of nix-fast-build has` + "\n",
		},
		{
			"Nix does not answer", standIn{fails: true}, []string{inStore},
			"nix-ready: nix-instantiate: exit status 1: error: cannot read the settings\n",
		},
		{
			"both flags about signatures", machine(cache), []string{inStore, "--no-check-sigs", "--trusted-public-key", trusttest.PublicKey},
			"nix-ready: --no-check-sigs and --trusted-public-key cannot be used together\n",
		},
		{
			"a damaged key in the flag", machine(cache), []string{inStore, "--trusted-public-key", "damaged"},
			"nix-ready: public key 1 is not of the form <name>:<key in Base64>\n",
		},
		{
			"a damaged key in the flag, where no path needs a signature",
			machine(cache), []string{inStore, "--cache", cache.address() + "?trusted=1", "--trusted-public-key", "damaged"},
			"nix-ready: public key 1 is not of the form <name>:<key in Base64>\n",
		},
		{
			"a damaged second key in one value of the flag", machine(cache), []string{inStore, "--trusted-public-key", trusttest.PublicKey + " damaged"},
			"nix-ready: public key 2 is not of the form <name>:<key in Base64>\n",
		},
		{
			"no key in the flag", machine(cache), []string{inStore, "--trusted-public-key", " "},
			"nix-ready: public key 1 is not of the form <name>:<key in Base64>\n",
		},
		{
			"a damaged key that Nix trusts", standIn{storeDir: "/nix/store", substituters: []string{cache.address()}, trustedKeys: []string{"damaged"}},
			[]string{inStore}, "nix-ready: public key 1 is not of the form <name>:<key in Base64>\n",
		},
		{
			"a damaged secret key file of Nix",
			standIn{storeDir: "/nix/store", substituters: []string{cache.address()}, secretKeyFiles: []string{noResults}},
			[]string{inStore}, "nix-ready: the secret key file " + noResults + " does not hold <name>:<64 bytes in Base64>\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, test.nix, "", append([]string{"check"}, test.args...)...)
			wantOutcome(t, code, stdout, stderr, 2, "", test.wantStderr)
		})
	}
}

func TestCheckExplainsItsFlags(t *testing.T) {
	code, stdout, stderr := invoke(t, standIn{}, "", "check", "--help")
	if code != 0 || stdout != "" {
		t.Errorf("exit code = %d, stdout = %q, want 0 and the help on standard error", code, stdout)
	}
	for _, text := range []string{
		"--cache url", "--stdin", "--from-result file", "--allow-missing path", "--outputs-only", "--json",
		"--trusted-public-key key", "--no-check-sigs", "Nix takes a path from a cache when a trusted key has signed it",
		"Nix's daemon may trust other keys", "Name its keys with --trusted-public-key then",
		"--nar-files", "it learns that the file is there and not empty, not that it is whole",
		"1  not ready: a path is in no cache, in none with a trusted signature, or\n     with --nar-files in none with its NAR file",
		"do not fail when no cache holds this", "none with a trusted signature,", "or none with its NAR file", "still need no signature",
	} {
		if !strings.Contains(stderr, text) {
			t.Errorf("the help does not say %q:\n%s", text, stderr)
		}
	}

	if variables := "http_proxy, https_proxy, all_proxy, no_proxy"; !strings.Contains(stderr, variables) {
		t.Errorf("the help does not name %s:\n%s", variables, stderr)
	}

	code, _, stderr = invoke(t, standIn{}, "", "check", "--no-such-flag")
	if code != 2 || !strings.HasPrefix(stderr, "nix-ready: unknown flag: --no-such-flag\nUsage: nix-ready check") {
		t.Errorf("exit code = %d, stderr = %q, want 2 and the usage of check", code, stderr)
	}
}

// A build may write the paths for hours. A key of the flag is wrong before that.
func TestCheckRefusesADamagedKeyOfTheFlagBeforeItReadsStandardInput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	program := cli{iotest.ErrReader(errors.New("read too early")), &stdout, &stderr, standIn{fails: true}.run, standIn{}.getenv, noSignal}
	code := program.run(context.Background(), []string{"check", "--stdin", "--trusted-public-key", "damaged"})
	wantOutcome(t, code, stdout.String(), stderr.String(), 2, "", "nix-ready: public key 1 is not of the form <name>:<key in Base64>\n")
}

func TestCheckFailsWhenStandardInputCannotBeRead(t *testing.T) {
	var stdout, stderr bytes.Buffer
	program := cli{iotest.ErrReader(errors.New("closed")), &stdout, &stderr, standIn{}.run, standIn{}.getenv, noSignal}
	code := program.run(context.Background(), []string{"check", "--stdin"})
	wantOutcome(t, code, stdout.String(), stderr.String(), 2, "", "nix-ready: standard input: closed\n")
}

func TestCheckFailsWhenOutputCannotBeWritten(t *testing.T) {
	cache := newCache(t, "/nix/store")
	cache.hold(app)
	for _, format := range []string{"--stdin", "--json"} {
		var stderr bytes.Buffer
		program := cli{strings.NewReader(""), closedWriter{}, &stderr, machine(cache).run, machine(cache).getenv, noSignal}
		if code := program.run(context.Background(), []string{"check", cache.in(app), format}); code != 2 {
			t.Errorf("exit code with %s = %d, want 2", format, code)
		}
		if got, want := stderr.String(), "nix-ready: closed\n"; got != want {
			t.Errorf("stderr with %s = %q, want %q", format, got, want)
		}
	}
}
