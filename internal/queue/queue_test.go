package queue

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Takishima/nix-ready/internal/storepath"
)

const (
	nixStore storepath.Dir = "/nix/store"

	app  = "00000000000000000000000000000001-app"
	lib  = "00000000000000000000000000000002-lib"
	zlib = "00000000000000000000000000000003-zlib"

	// What a nix-ready with another record format writes for app, and what no nix-ready writes.
	later = `{"version":2,"path":"/nix/store/` + app + `"}`
	half  = `{"vers`
)

var errFault = errors.New("the disk fails")

// never is a count of good steps that a faultyDisk does not reach.
const never = -1

// faultyDisk is a disk for goodSteps steps. Then one step fails, as on a full disk, or with dies
// every later step too, as for a killed process. A write that fails leaves half its bytes.
type faultyDisk struct {
	osDisk
	goodSteps int
	dies      bool
	hit       bool
	steps     []string
}

func (d *faultyDisk) fails(step string) bool {
	switch {
	case d.hit && d.dies:
		return true
	case !d.hit && len(d.steps) == d.goodSteps:
		d.hit = true
		return true
	}
	d.steps = append(d.steps, step)
	return false
}

func (d *faultyDisk) create(name string) (file, error) {
	if d.fails("create") {
		return nil, errFault
	}
	created, err := d.osDisk.create(name)
	return faultyFile{created, d}, err
}

func (d *faultyDisk) rename(from, to string) error {
	if d.fails("rename") {
		return errFault
	}
	return d.osDisk.rename(from, to)
}

func (d *faultyDisk) remove(name string) error {
	if d.fails("remove") {
		return errFault
	}
	return d.osDisk.remove(name)
}

func (d *faultyDisk) syncFolder(folder string) error {
	if d.fails("sync folder") {
		return errFault
	}
	return d.osDisk.syncFolder(folder)
}

type faultyFile struct {
	file
	disk *faultyDisk
}

func (f faultyFile) Write(content []byte) (int, error) {
	wasHit := f.disk.hit
	if f.disk.fails("write") {
		if !wasHit {
			f.file.Write(content[:len(content)/2])
		}
		return 0, errFault
	}
	return f.file.Write(content)
}

func (f faultyFile) Sync() error {
	if f.disk.fails("sync") {
		return errFault
	}
	return f.file.Sync()
}

// writingDisk lets a writer act before each of its first renames, one of writes for each.
type writingDisk struct {
	osDisk
	writes []func()
}

func (d *writingDisk) rename(from, to string) error {
	if len(d.writes) > 0 {
		write := d.writes[0]
		d.writes = d.writes[1:]
		write()
	}
	return d.osDisk.rename(from, to)
}

// unreadableDisk fails to open one file and to read the entry of another, as a disk does
// that cannot read a block.
type unreadableDisk struct {
	osDisk
	noOpen, noEntry string
}

func (d unreadableDisk) open(name string) (*os.File, error) {
	if name == d.noOpen {
		return nil, errFault
	}
	return d.osDisk.open(name)
}

func (d unreadableDisk) lstat(name string) (fs.FileInfo, error) {
	if name == d.noEntry {
		return nil, errFault
	}
	return d.osDisk.lstat(name)
}

func newFolders(t *testing.T) string {
	t.Helper()
	folder := t.TempDir()
	for _, subfolder := range []string{inbox, inflight, failed} {
		if err := os.Mkdir(filepath.Join(folder, subfolder), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return folder
}

func storePath(t *testing.T, baseName string) storepath.Path {
	t.Helper()
	path, err := storepath.ParseBaseName(baseName)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func recordOf(baseName string) string {
	return `{"version":1,"path":"/nix/store/` + baseName + `"}` + "\n"
}

// records takes pairs of a subfolder and a base name, and gives the record files they stand for.
func records(pairs ...string) map[string]string {
	files := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		files[pairs[i]+"/"+pairs[i+1]+recordSuffix] = recordOf(pairs[i+1])
	}
	return files
}

func put(t *testing.T, folder, file, content string, age time.Duration) {
	t.Helper()
	name := filepath.Join(folder, file)
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-age)
	if err := os.Chtimes(name, written, written); err != nil {
		t.Fatal(err)
	}
}

// onDisk reads every file of the queue but the temporary ones, by "<subfolder>/<name>".
func onDisk(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, subfolder := range []string{inbox, inflight, failed} {
		entries, err := os.ReadDir(filepath.Join(folder, subfolder))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), tempPrefix) {
				continue
			}
			content, err := os.ReadFile(filepath.Join(folder, subfolder, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[subfolder+"/"+entry.Name()] = string(content)
		}
	}
	return files
}

func add(t *testing.T, q *Queue, baseNames ...string) {
	t.Helper()
	for _, baseName := range baseNames {
		if err := q.Add(storePath(t, baseName)); err != nil {
			t.Fatalf("Add(%s): %v", baseName, err)
		}
	}
}

// claim takes one base name for each record it expects Claim to return, and "" where it expects none.
func claim(t *testing.T, q *Queue, want ...string) {
	t.Helper()
	for _, wantBaseName := range want {
		path, found, err := q.Claim()
		switch {
		case err != nil:
			t.Fatalf("Claim: %v, want %q", err, wantBaseName)
		case found != (wantBaseName != "") || path.BaseName() != wantBaseName:
			t.Fatalf("Claim = %q, want %q", path.BaseName(), wantBaseName)
		}
	}
}

// claimNone is one Claim that returns no record and reports those it did not claim.
func claimNone(t *testing.T, q *Queue, notClaimed int, first, reason string) {
	t.Helper()
	path, found, err := q.Claim()
	wantStart := fmt.Sprintf("records not claimed in %s: %d; the first: %s", q.folder, notClaimed, first)
	if found || err == nil || !strings.HasPrefix(err.Error(), wantStart) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("Claim = %q, %v, %v, want an error that starts with %q and contains %q", path.BaseName(), found, err, wantStart, reason)
	}
}

// faultAtEachStep runs act once to its end, and once for each step that can fail, each time
// on new folders that arrange has filled. check then sees what act left, and its error.
func faultAtEachStep(t *testing.T, dies bool, arrange func(*testing.T, *Queue), act func(*Queue) error, check func(t *testing.T, folder string, err error)) {
	t.Helper()
	run := func(t *testing.T, goodSteps int) *faultyDisk {
		folder := newFolders(t)
		arrange(t, New(folder, nixStore))
		disk := &faultyDisk{goodSteps: goodSteps, dies: dies}
		faulty := New(folder, nixStore)
		faulty.disk = disk
		err := act(faulty)
		if disk.hit && !errors.Is(err, errFault) {
			t.Fatalf("the disk failed after the steps %q, and the error is %v", disk.steps, err)
		}
		check(t, folder, err)
		return disk
	}
	for goodSteps := range len(run(t, never).steps) {
		t.Run(fmt.Sprintf("after %d steps", goodSteps), func(t *testing.T) {
			if disk := run(t, goodSteps); !disk.hit {
				t.Fatalf("the disk did not fail, after the steps %q", disk.steps)
			}
		})
	}
}

// claimAll stops with an error at one claim more than atMost: a queue that hands a record
// out again and again would never be empty.
func claimAll(t *testing.T, q *Queue, atMost int) []string {
	t.Helper()
	var claimed []string
	for {
		path, found, err := q.Claim()
		switch {
		case err != nil:
			t.Fatal(err)
		case !found:
			slices.Sort(claimed)
			return claimed
		case len(claimed) == atMost:
			t.Fatalf("%q were claimed, and then %s: more than the %d records", claimed, path.BaseName(), atMost)
		}
		claimed = append(claimed, path.BaseName())
	}
}

func TestAProcessThatDiesLeavesEachRecordWholeInOneFolder(t *testing.T) {
	appPath := storePath(t, app)
	tests := []struct {
		name    string
		arrange func(*testing.T, *Queue)
		act     func(*Queue) error
		// What the folders may hold after a death, in the order of the steps. The last is for no death.
		mayHold []map[string]string
	}{
		{
			name:    "a write",
			arrange: func(t *testing.T, q *Queue) { add(t, q, lib) },
			act:     func(q *Queue) error { return q.Add(appPath) },
			mayHold: []map[string]string{
				records(inbox, lib),
				records(inbox, lib, inbox, app),
			},
		},
		{
			name:    "a claim",
			arrange: func(t *testing.T, q *Queue) { add(t, q, app, lib) },
			act: func(q *Queue) error {
				_, _, err := q.Claim()
				return err
			},
			mayHold: []map[string]string{
				records(inbox, app, inbox, lib),
				records(inflight, app, inbox, lib),
			},
		},
		{
			name: "a move to failed",
			arrange: func(t *testing.T, q *Queue) {
				add(t, q, app)
				claim(t, q, app)
			},
			act: func(q *Queue) error { return q.Fail(appPath) },
			mayHold: []map[string]string{
				records(inflight, app),
				records(failed, app),
			},
		},
		{
			name: "a removal",
			arrange: func(t *testing.T, q *Queue) {
				add(t, q, app)
				claim(t, q, app)
			},
			act: func(q *Queue) error { return q.Remove(appPath) },
			mayHold: []map[string]string{
				records(inflight, app),
				records(),
			},
		},
		{
			name: "a restart",
			arrange: func(t *testing.T, q *Queue) {
				add(t, q, app, lib, zlib)
				claim(t, q, app, lib, zlib)
				put(t, q.folder, inbox+"/"+tempPrefix+"dead", half, 2*tempMaxAge)
			},
			act: func(q *Queue) error { return q.Replay() },
			mayHold: []map[string]string{
				records(inflight, app, inflight, lib, inflight, zlib),
				records(inbox, app, inflight, lib, inflight, zlib),
				records(inbox, app, inbox, lib, inflight, zlib),
				records(inbox, app, inbox, lib, inbox, zlib),
			},
		},
		{
			name: "a restart with a file in flight that is no record",
			arrange: func(t *testing.T, q *Queue) {
				put(t, q.folder, inflight+"/"+app+recordSuffix, half, time.Hour)
				add(t, q, app)
			},
			act: func(q *Queue) error {
				if err := q.Replay(); errors.Is(err, errFault) {
					return err
				}
				return nil
			},
			mayHold: []map[string]string{
				{inflight + "/" + app + recordSuffix: half, inbox + "/" + app + recordSuffix: recordOf(app)},
				{failed + "/" + app + recordSuffix: half, inbox + "/" + app + recordSuffix: recordOf(app)},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			faultAtEachStep(t, true, tt.arrange, tt.act, func(t *testing.T, folder string, err error) {
				held := onDisk(t, folder)
				mayHold := tt.mayHold
				switch {
				case err == nil:
					mayHold = mayHold[len(mayHold)-1:]
				case !errors.Is(err, errFault):
					t.Fatal(err)
				}
				if !slices.ContainsFunc(mayHold, func(want map[string]string) bool { return maps.Equal(held, want) }) {
					t.Fatalf("the folders hold %q, want one of %q", held, mayHold)
				}

				var toUpload []string
				for file := range held {
					if subfolder, name, _ := strings.Cut(file, "/"); subfolder != failed {
						toUpload = append(toUpload, strings.TrimSuffix(name, recordSuffix))
					}
				}
				slices.Sort(toUpload)
				toUpload = slices.Compact(toUpload)
				restarted := New(folder, nixStore)
				// Replay reports a file that it gives up.
				if err := restarted.Replay(); err != nil && held[inflight+"/"+app+recordSuffix] != half {
					t.Fatal(err)
				}
				if claimed := claimAll(t, restarted, len(toUpload)); !slices.Equal(claimed, toUpload) {
					t.Errorf("after a restart %q were claimed, want %q", claimed, toUpload)
				}
			})
		})
	}
}

func TestAddWritesARecordThatAnotherVersionCanRead(t *testing.T) {
	folder := newFolders(t)
	add(t, New(folder, "/gnu/store"), app)

	if held, want := onDisk(t, folder), map[string]string{
		inbox + "/" + app + recordSuffix: `{"version":1,"path":"/gnu/store/` + app + `"}` + "\n",
	}; !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}

	umask := syscall.Umask(0)
	syscall.Umask(umask)
	info, err := os.Stat(filepath.Join(folder, inbox, app+recordSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if mode, want := info.Mode(), os.FileMode(0o644&^umask); mode != want {
		t.Errorf("the record has mode %v, want %v", mode, want)
	}
}

func TestAddRefusesAStoreDirectoryThatJSONCannotHold(t *testing.T) {
	folder := newFolders(t)

	err := New(folder, "/nix/\xff/store").Add(storePath(t, app))

	if want := `"/nix/\xff/store/` + app + `" is not UTF-8, so no record can hold it`; err == nil || err.Error() != want {
		t.Errorf("Add = %v, want %s", err, want)
	}
	if held := onDisk(t, folder); len(held) != 0 {
		t.Errorf("the folders hold %q, want nothing", held)
	}
}

func TestAddSyncsARecordBeforeItNamesIt(t *testing.T) {
	q := New(newFolders(t), nixStore)
	disk := &faultyDisk{goodSteps: never}
	q.disk = disk
	add(t, q, app)
	if want := []string{"create", "write", "sync", "rename", "sync folder"}; !slices.Equal(disk.steps, want) {
		t.Errorf("a new record took the steps %q, want %q", disk.steps, want)
	}

	disk.steps = nil
	add(t, q, app)
	if want := []string{"sync folder"}; !slices.Equal(disk.steps, want) {
		t.Errorf("a record that waits already took the steps %q, want %q", disk.steps, want)
	}
}

func TestAddThatFailsSaysSoAndLeavesNoTemporaryFile(t *testing.T) {
	appPath := storePath(t, app)
	arrange := func(t *testing.T, q *Queue) { add(t, q, lib) }
	act := func(q *Queue) error { return q.Add(appPath) }
	faultAtEachStep(t, false, arrange, act, func(t *testing.T, folder string, err error) {
		entries, readErr := os.ReadDir(filepath.Join(folder, inbox))
		if readErr != nil {
			t.Fatal(readErr)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		wants := [][]string{{lib + recordSuffix}, {app + recordSuffix, lib + recordSuffix}}
		if err == nil {
			wants = wants[1:]
		}
		if !slices.ContainsFunc(wants, func(want []string) bool { return slices.Equal(names, want) }) {
			t.Errorf("Add = %v, and inbox/ holds %q, want one of %q", err, names, wants)
		}
	})
}

func TestClaimThatFailsSaysSoAndLeavesTheRecordInInbox(t *testing.T) {
	arrange := func(t *testing.T, q *Queue) { add(t, q, app) }
	act := func(q *Queue) error {
		_, _, err := q.Claim()
		return err
	}
	faultAtEachStep(t, false, arrange, act, func(t *testing.T, folder string, err error) {
		want := records(inflight, app)
		if err != nil {
			want = records(inbox, app)
		}
		if held := onDisk(t, folder); !maps.Equal(held, want) {
			t.Errorf("Claim = %v, and the folders hold %q, want %q", err, held, want)
		}
	})
}

func TestClaimLeavesWhatIsNotARecordOfItsVersion(t *testing.T) {
	const path = `"path":"/nix/store/` + app + `"`
	tests := []struct {
		name    string
		file    string
		content string
		wantErr string
	}{
		{name: "a later version", content: `{"version":2,` + path + `,"drv":"x"}`, wantErr: "it has version 2, and this nix-ready reads version 1 alone"},
		{name: "no version", content: `{` + path + `}`, wantErr: "it has version 0, and this nix-ready reads version 1 alone"},
		{name: "a version in quotes", content: `{"version":"1",` + path + `}`, wantErr: "cannot unmarshal string"},
		{name: "a field it does not know", content: `{"version":1,` + path + `,"attempts":3}`, wantErr: `unknown field "attempts"`},
		{name: "half a record", content: `{"version":1,"pa`, wantErr: "unexpected end of JSON input"},
		{name: "an empty file", content: "", wantErr: "unexpected end of JSON input"},
		{name: "text after the record", content: `{"version":1,` + path + `} x`, wantErr: "invalid character 'x' after top-level value"},
		{name: "no path", content: `{"version":1}`, wantErr: `"" is not a store path: it is not in /nix/store`},
		{name: "another store directory", content: `{"version":1,"path":"/gnu/store/` + app + `"}`, wantErr: "it is not in /nix/store"},
		{name: "a file below a store path", content: `{"version":1,"path":"/nix/store/` + app + `/bin/app"}`, wantErr: `"/bin/app" follows the name`},
		{name: "a file that is no store path", content: `{"version":1,"path":"/etc/shadow"}`, wantErr: "it is not in /nix/store"},
		{name: "the name of another path", file: lib + recordSuffix, content: `{"version":1,` + path + `}`, wantErr: "it is for /nix/store/" + app + ", whose record is named " + app + recordSuffix},
		{name: "one byte more than a record may have", content: fmt.Sprintf("%-*s", maxRecordSize+1, `{"version":1,`+path+`}`), wantErr: "it is larger than 65536 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := newFolders(t)
			file := tt.file
			if file == "" {
				file = app + recordSuffix
			}
			put(t, folder, inbox+"/"+file, tt.content, time.Minute)
			q := New(folder, nixStore)
			add(t, q, zlib)
			disk := &faultyDisk{goodSteps: never}
			q.disk = disk

			claim(t, q, zlib)
			for range 2 {
				claimNone(t, q, 1, file+": ", tt.wantErr)
			}

			want := records(inflight, zlib)
			want[inbox+"/"+file] = tt.content
			if held := onDisk(t, folder); !maps.Equal(held, want) {
				t.Errorf("the folders hold %q, want %q", held, want)
			}
			if want := []string{"rename"}; !slices.Equal(disk.steps, want) {
				t.Errorf("the claims took the steps %q, want %q: a record that is refused is not moved", disk.steps, want)
			}
		})
	}
}

func TestClaimLeavesWhatIsNotARegularFile(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "record")
	if err := os.WriteFile(elsewhere, []byte(recordOf(app)), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		make    func(name string) error
		wantErr string
	}{
		{name: "a folder", make: func(name string) error { return os.Mkdir(name, 0o755) }, wantErr: "is not a regular file"},
		{name: "a link to a record", make: func(name string) error { return os.Symlink(elsewhere, name) }, wantErr: "too many levels of symbolic links"},
		{name: "a named pipe", make: func(name string) error { return syscall.Mkfifo(name, 0o644) }, wantErr: "is not a regular file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := newFolders(t)
			name := filepath.Join(folder, inbox, app+recordSuffix)
			if err := tt.make(name); err != nil {
				t.Fatal(err)
			}
			made, err := os.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			q := New(folder, nixStore)
			add(t, q, zlib)

			claim(t, q, zlib)
			claimNone(t, q, 1, "", tt.wantErr)

			left, err := os.Lstat(name)
			if err != nil || left.Mode() != made.Mode() {
				t.Errorf("inbox/ holds %v, %v, want what was made: %v", left, err, made.Mode())
			}
			if entries, err := os.ReadDir(filepath.Join(folder, inflight)); err != nil || len(entries) != 1 {
				t.Errorf("inflight/ holds %v, %v, want %s alone", entries, err, zlib)
			}
		})
	}
}

func TestClaimReadsAgainARecordThatAWriterMayHaveReplaced(t *testing.T) {
	file := app + recordSuffix
	replacedBy := func(t *testing.T, content string, addAgain bool) (*Queue, string) {
		folder := newFolders(t)
		q := New(folder, nixStore)
		add(t, q, app)
		writes := []func(){func() {
			put(t, folder, inbox+"/"+tempPrefix+"new", content, 0)
			if err := os.Rename(filepath.Join(folder, inbox, tempPrefix+"new"), filepath.Join(folder, inbox, file)); err != nil {
				t.Fatal(err)
			}
		}}
		if addAgain {
			writes = append(writes, func() { add(t, New(folder, nixStore), app) })
		}
		q.disk = &writingDisk{writes: writes}
		return q, folder
	}
	givenUp := "unexpected end of JSON input, so it is in "

	t.Run("by what is no record", func(t *testing.T) {
		q, folder := replacedBy(t, half, false)
		claimNone(t, q, 1, file+": ", givenUp+filepath.Join(folder, failed)+" now")
		if held, want := onDisk(t, folder), map[string]string{failed + "/" + file: half}; !maps.Equal(held, want) {
			t.Errorf("the folders hold %q, want %q", held, want)
		}
		claim(t, q, "")
	})
	t.Run("by what is no record, and then the path is asked for again", func(t *testing.T) {
		q, folder := replacedBy(t, half, true)
		claimNone(t, q, 1, file+": ", givenUp)
		want := records(inbox, app)
		want[failed+"/"+file] = half
		if held := onDisk(t, folder); !maps.Equal(held, want) {
			t.Errorf("the folders hold %q, want %q", held, want)
		}
		claim(t, q, app, "")
	})
	t.Run("by a record of another version, which waits in inflight for a nix-ready that reads it", func(t *testing.T) {
		q, folder := replacedBy(t, later, false)
		claimNone(t, q, 1, file+": it has version 2, and this nix-ready reads version 1 alone", "")
		add(t, New(folder, nixStore), app)
		want := records(inbox, app)
		want[inflight+"/"+file] = later
		if held := onDisk(t, folder); !maps.Equal(held, want) {
			t.Errorf("the folders hold %q, want %q", held, want)
		}
		claim(t, q, "")
	})
	t.Run("by the same record", func(t *testing.T) {
		q, _ := replacedBy(t, recordOf(app), false)
		claim(t, q, app, "")
	})
}

func TestClaimLeavesInFlightARecordThatItCouldNotReadAgain(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app)
	q.disk = unreadableDisk{noOpen: filepath.Join(folder, inflight, app+recordSuffix)}

	claimNone(t, q, 1, errFault.Error(), "")
	if held, want := onDisk(t, folder), records(inflight, app); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
	restarted := New(folder, nixStore)
	if err := restarted.Replay(); err != nil {
		t.Fatal(err)
	}
	claim(t, restarted, app, "")
}

func TestClaimLeavesAPathWhenItCannotTellWhetherItIsInFlight(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app)
	claim(t, q, app)
	add(t, q, app)
	q.disk = unreadableDisk{noEntry: filepath.Join(folder, inflight, app+recordSuffix)}

	claimNone(t, q, 1, errFault.Error(), "")
	if held, want := onDisk(t, folder), records(inflight, app, inbox, app); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
}

func TestClaimGoesOnPastARecordWhoseTimeItCannotRead(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app, lib)
	q.disk = unreadableDisk{noEntry: filepath.Join(folder, inbox, lib+recordSuffix)}

	claim(t, q, lib, app, "")
}

func TestClaimCountsTheRecordsItLeaves(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inbox+"/"+app+recordSuffix, "", 2*time.Hour)
	put(t, folder, inbox+"/"+lib+recordSuffix, `{"version":2}`, 3*time.Hour)
	q := New(folder, nixStore)
	add(t, q, zlib)

	claim(t, q, zlib)
	claimNone(t, q, 2, lib+recordSuffix+": ", "it has version 2")
}

func TestClaimReadsARecordOfTheLargestSize(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inbox+"/"+app+recordSuffix, fmt.Sprintf("%-*s", maxRecordSize, recordOf(app)), 0)

	claim(t, New(folder, nixStore), app, "")
}

func TestClaimTakesTheOldestRecordFirst(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inbox+"/"+zlib+recordSuffix, recordOf(zlib), 3*time.Hour)
	put(t, folder, inbox+"/"+app+recordSuffix, recordOf(app), 2*time.Hour)
	put(t, folder, inbox+"/"+lib+recordSuffix, recordOf(lib), time.Hour)

	claim(t, New(folder, nixStore), zlib, app, lib, "")
}

func TestClaimListsInboxOnlyWhenItsListIsUsedUp(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	put(t, folder, inbox+"/"+app+recordSuffix, recordOf(app), 2*time.Hour)
	put(t, folder, inbox+"/"+lib+recordSuffix, recordOf(lib), time.Hour)
	claim(t, q, app)

	put(t, folder, inbox+"/"+zlib+recordSuffix, recordOf(zlib), 3*time.Hour)
	claim(t, q, lib, zlib, "")
}

func TestAPathThatWaitsKeepsItsRecordAndItsTurn(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	put(t, folder, inbox+"/"+app+recordSuffix, recordOf(app), 2*time.Hour)
	put(t, folder, inbox+"/"+lib+recordSuffix, recordOf(lib), time.Hour)

	add(t, q, app)

	if held, want := onDisk(t, folder), records(inbox, app, inbox, lib); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
	claim(t, q, app, lib, "")
}

func TestAddReplacesWhatItWouldNotWrite(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "record")
	if err := os.WriteFile(elsewhere, []byte(recordOf(app)), 0o644); err != nil {
		t.Fatal(err)
	}
	name := inbox + "/" + app + recordSuffix
	tests := []struct {
		name string
		make func(t *testing.T, folder string)
	}{
		{name: "a record of a later version", make: func(t *testing.T, folder string) {
			put(t, folder, name, later, time.Hour)
		}},
		{name: "a record of another store directory", make: func(t *testing.T, folder string) {
			put(t, folder, name, `{"version":1,"path":"/gnu/store/`+app+`"}`+"\n", time.Hour)
		}},
		{name: "a link to a record", make: func(t *testing.T, folder string) {
			if err := os.Symlink(elsewhere, filepath.Join(folder, name)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := newFolders(t)
			tt.make(t, folder)
			q := New(folder, nixStore)

			add(t, q, app)

			if info, err := os.Lstat(filepath.Join(folder, name)); err != nil || !info.Mode().IsRegular() {
				t.Errorf("inbox/ holds %v, %v, want a regular file", info, err)
			}
			if held, want := onDisk(t, folder), records(inbox, app); !maps.Equal(held, want) {
				t.Errorf("the folders hold %q, want %q", held, want)
			}
			claim(t, q, app, "")
		})
	}
}

func TestAPathInFlightIsNotClaimedAgainUntilItIsDone(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app)
	claim(t, q, app)

	add(t, q, app, lib)
	claim(t, q, lib, "")
	if held, want := onDisk(t, folder), records(inbox, app, inflight, app, inflight, lib); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}

	if err := q.Remove(storePath(t, app)); err != nil {
		t.Fatal(err)
	}
	claim(t, q, app, "")
}

func TestAFailedPathCanBeAskedForAgain(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	for range 2 {
		add(t, q, app)
		claim(t, q, app, "")
		if err := q.Fail(storePath(t, app)); err != nil {
			t.Fatal(err)
		}
	}
	if held, want := onDisk(t, folder), records(failed, app); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
}

func TestReplayJoinsARecordInFlightWithOneThatWaitsForTheSamePath(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app)
	claim(t, q, app)
	add(t, q, app)

	restarted := New(folder, nixStore)
	if err := restarted.Replay(); err != nil {
		t.Fatal(err)
	}
	if held, want := onDisk(t, folder), records(inbox, app); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
	claim(t, restarted, app, "")
}

func TestReplayPutsARecordThatItReadsOverOneThatItDoesNot(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app)
	claim(t, q, app)
	put(t, folder, inbox+"/"+app+recordSuffix, later, 0)

	restarted := New(folder, nixStore)
	if err := restarted.Replay(); err != nil {
		t.Fatal(err)
	}
	if held, want := onDisk(t, folder), records(inbox, app); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
}

func TestReplayGivesUpAFileInFlightThatIsNoRecord(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inflight+"/"+app+recordSuffix, half, time.Hour)
	q := New(folder, nixStore)
	add(t, q, app)

	err := q.Replay()
	if want := app + recordSuffix + ": unexpected end of JSON input, so it is in " + filepath.Join(folder, failed) + " now"; err == nil || err.Error() != want {
		t.Errorf("Replay = %v, want %s", err, want)
	}
	want := records(inbox, app)
	want[failed+"/"+app+recordSuffix] = half
	if held := onDisk(t, folder); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
}

func TestReplayLeavesInFlightARecordOfAnotherVersion(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inflight+"/"+app+recordSuffix, later, time.Hour)
	put(t, folder, inflight+"/"+lib+recordSuffix, recordOf(lib), time.Hour)

	err := New(folder, nixStore).Replay()
	if want := app + recordSuffix + ": it has version 2, and this nix-ready reads version 1 alone"; err == nil || err.Error() != want {
		t.Errorf("Replay = %v, want %s", err, want)
	}
	want := records(inbox, lib)
	want[inflight+"/"+app+recordSuffix] = later
	if held := onDisk(t, folder); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
}

func TestReplayGivesUpWhatIsNotARegularFile(t *testing.T) {
	elsewhere := filepath.Join(t.TempDir(), "record")
	if err := os.WriteFile(elsewhere, []byte(recordOf(app)), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		make func(name string) error
	}{
		{name: "a link to a record", make: func(name string) error { return os.Symlink(elsewhere, name) }},
		{name: "a named pipe", make: func(name string) error { return syscall.Mkfifo(name, 0o644) }},
		{name: "a socket", make: func(name string) error { return syscall.Mknod(name, syscall.S_IFSOCK|0o644, 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := newFolders(t)
			name := filepath.Join(folder, inflight, app+recordSuffix)
			if err := tt.make(name); err != nil {
				t.Fatal(err)
			}
			made, err := os.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}

			err = New(folder, nixStore).Replay()
			if want := ", so it is in " + filepath.Join(folder, failed) + " now"; err == nil || !strings.HasSuffix(err.Error(), want) {
				t.Errorf("Replay = %v, want an error that ends with %q", err, want)
			}
			moved, err := os.Lstat(filepath.Join(folder, failed, app+recordSuffix))
			if err != nil || moved.Mode() != made.Mode() {
				t.Errorf("failed/ holds %v, %v, want what was made: %v", moved, err, made.Mode())
			}
		})
	}
}

func TestReplayLeavesInFlightARecordThatItCouldNotRead(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app, lib)
	claim(t, q, app, lib)
	file := filepath.Join(folder, inflight, app+recordSuffix)
	q.disk = unreadableDisk{noOpen: file, noEntry: file}

	if err := q.Replay(); !errors.Is(err, errFault) {
		t.Errorf("Replay = %v, want %v", err, errFault)
	}
	if held, want := onDisk(t, folder), records(inflight, app, inbox, lib); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
	q.disk = osDisk{}
	if err := q.Replay(); err != nil {
		t.Fatal(err)
	}
	claim(t, q, app, lib, "")
}

func TestReplayGoesOnPastARecordThatItCannotMove(t *testing.T) {
	folder := newFolders(t)
	q := New(folder, nixStore)
	add(t, q, app, lib)
	claim(t, q, app, lib)
	inTheWay := filepath.Join(folder, inbox, app+recordSuffix)
	if err := os.Mkdir(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, folder, inbox+"/"+tempPrefix+"dead", half, 2*tempMaxAge)

	err := New(folder, nixStore).Replay()
	if err == nil || !strings.Contains(err.Error(), inTheWay) {
		t.Errorf("Replay = %v, want an error that names %s", err, inTheWay)
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if held, want := onDisk(t, folder), records(inflight, app, inbox, lib); !maps.Equal(held, want) {
		t.Errorf("the folders hold %q, want %q", held, want)
	}
	if _, err := os.Stat(filepath.Join(folder, inbox, tempPrefix+"dead")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary file of a dead writer is still there: %v", err)
	}
}

func TestReplayRemovesTheTemporaryFilesOfDeadWritersOnly(t *testing.T) {
	folder := newFolders(t)
	put(t, folder, inbox+"/"+tempPrefix+"dead", half, 2*tempMaxAge)
	put(t, folder, inbox+"/"+tempPrefix+"alive", `{"vers`, tempMaxAge/2)
	q := New(folder, nixStore)

	claim(t, q, "")
	if err := q.Replay(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(folder, inbox))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != tempPrefix+"alive" {
		t.Errorf("inbox/ holds %v, want %s alone", entries, tempPrefix+"alive")
	}
}

func TestWritersAndAClaimerWorkAtTheSameTime(t *testing.T) {
	const (
		writers       = 8
		pathsOfWriter = 150
	)
	folder := newFolders(t)
	// Two writers share each path, as two builds of one derivation would.
	pathOf := func(writer, i int) storepath.Path {
		return storePath(t, fmt.Sprintf("%032d-x", (writer/2)*pathsOfWriter+i))
	}

	var writing sync.WaitGroup
	for writer := range writers {
		writing.Go(func() {
			q := New(folder, nixStore)
			for i := range pathsOfWriter {
				if err := q.Add(pathOf(writer, i)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	written := make(chan struct{})
	go func() {
		writing.Wait()
		close(written)
	}()

	claimer := New(folder, nixStore)
	claims := map[string]int{}
	for lastRound := false; ; {
		path, found, err := claimer.Claim()
		if err != nil {
			t.Fatal(err)
		}
		if found {
			if claims[path.BaseName()]++; claims[path.BaseName()] > 2 {
				t.Fatalf("%s was claimed three times for two records", path.BaseName())
			}
			if err := claimer.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if lastRound {
			break
		}
		select {
		case <-written:
			lastRound = true
		default:
		}
	}

	if want := writers / 2 * pathsOfWriter; len(claims) != want {
		t.Errorf("%d paths were claimed, want %d", len(claims), want)
	}
	if held := onDisk(t, folder); len(held) != 0 {
		t.Errorf("the folders still hold %q", held)
	}
}
