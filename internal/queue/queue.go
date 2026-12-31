// Package queue keeps the store paths that wait for an upload, one record file each, in three
// folders: inbox/ for a record that waits, inflight/ for one being uploaded, failed/ for one given up.
package queue

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Takishima/nix-ready/internal/storepath"
)

const (
	// A change of the record format raises the version.
	version = 1

	inbox    = "inbox"
	inflight = "inflight"
	failed   = "failed"

	recordSuffix  = ".json"
	tempPrefix    = ".tmp-"
	recordMode    = 0o644
	maxRecordSize = 1 << 16
	// A writer takes seconds, so an older temporary file was left by one that died.
	tempMaxAge = time.Hour
)

type record struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
}

// Queue takes records from any number of writers and hands them to one claimer: Add is safe in
// every process at any time, and the other methods are for one goroutine of the node's publisher.
type Queue struct {
	folder   string
	storeDir storepath.Dir
	disk     disk
	// The records of the last listing of inbox/ that Claim has not tried yet, oldest first.
	waiting []string
	// The records of that listing that Claim did not claim, and why the first.
	left      int
	leftFirst error
}

// disk has every call that changes a file or a folder, so that a test can stop between two of
// them, and the two that read a record or its entry, so that a test can make them fail.
type disk interface {
	create(name string) (file, error)
	open(name string) (*os.File, error)
	lstat(name string) (fs.FileInfo, error)
	rename(from, to string) error
	remove(name string) error
	syncFolder(folder string) error
}

type file interface {
	io.WriteCloser
	Sync() error
}

// notARecord is the error for a file that no nix-ready reads as a record. After any other
// error of a read, the file stays where it is.
type notARecord struct{ error }

// otherVersion is the error for a record that another nix-ready may read.
type otherVersion int

func (v otherVersion) Error() string {
	return fmt.Sprintf("it has version %d, and this nix-ready reads version %d alone", int(v), version)
}

type osDisk struct{}

func (osDisk) create(name string) (file, error) {
	return os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, recordMode)
}

// open follows no link, and does not wait for the writer of a named pipe.
func (osDisk) open(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func (osDisk) lstat(name string) (fs.FileInfo, error) {
	return os.Lstat(name)
}

func (osDisk) rename(from, to string) error {
	return os.Rename(from, to)
}

func (osDisk) remove(name string) error {
	return os.Remove(name)
}

func (osDisk) syncFolder(folder string) error {
	opened, err := os.Open(folder)
	if err != nil {
		return err
	}
	return errors.Join(opened.Sync(), opened.Close())
}

// New makes no folder: inbox/, inflight/ and failed/ exist in folder already.
func New(folder string, storeDir storepath.Dir) *Queue {
	return &Queue{folder: folder, storeDir: storeDir, disk: osDisk{}}
}

// Add returns once the record and its place in inbox/ are synced to disk. A record for the
// path that waits there already keeps its turn, unless it is not what Add would write.
func (q *Queue) Add(path storepath.Path) error {
	storePath := q.storeDir.Join(path)
	if !utf8.ValidString(storePath) {
		return fmt.Errorf("%q is not UTF-8, so no record can hold it", storePath)
	}
	content, err := json.Marshal(record{Version: version, Path: storePath})
	if err != nil {
		return err
	}
	content = append(content, '\n')
	place := q.in(inbox, recordName(path))
	if waiting, err := q.readStart(place); err == nil && bytes.Equal(waiting, content) {
		return q.disk.syncFolder(q.in(inbox, ""))
	}

	temp := q.in(inbox, tempPrefix+rand.Text())
	written, err := q.disk.create(temp)
	if err != nil {
		return err
	}
	_, err = written.Write(content)
	if err == nil {
		err = written.Sync()
	}
	err = errors.Join(err, written.Close())
	if err == nil {
		err = q.disk.rename(temp, place)
	}
	if err != nil {
		return errors.Join(err, q.disk.remove(temp))
	}
	return q.disk.syncFolder(q.in(inbox, ""))
}

// Claim moves the oldest record of inbox/ that it can read to inflight/. With false none is left
// to try, and the error is about those it did not claim: the caller waits before it asks again.
func (q *Queue) Claim() (storepath.Path, bool, error) {
	for listed := false; ; listed = true {
		for len(q.waiting) > 0 {
			name := q.waiting[0]
			q.waiting = q.waiting[1:]
			inFlight, err := q.isInFlight(name)
			if inFlight {
				continue
			}
			var path storepath.Path
			if err == nil {
				path, err = q.move(name)
			}
			if err == nil {
				return path, true, nil
			}
			if q.left++; q.left == 1 {
				q.leftFirst = err
			}
		}
		if q.left > 0 {
			err := fmt.Errorf("records not claimed in %s: %d; the first: %w", q.folder, q.left, q.leftFirst)
			q.left, q.leftFirst = 0, nil
			return storepath.Path{}, false, err
		}
		if listed {
			return storepath.Path{}, false, nil
		}
		var err error
		if q.waiting, err = q.oldestFirst(q.in(inbox, "")); err != nil {
			return storepath.Path{}, false, err
		}
	}
}

// Remove is for a path that Claim returned, once it is uploaded.
func (q *Queue) Remove(path storepath.Path) error {
	return q.disk.remove(q.in(inflight, recordName(path)))
}

// Fail is for a path that Claim returned, once no further upload is tried.
func (q *Queue) Fail(path storepath.Path) error {
	name := recordName(path)
	return q.disk.rename(q.in(inflight, name), q.in(failed, name))
}

// Replay is for a publisher that starts. It returns to inbox/ what the last one left in inflight/,
// gives up what is no record, and removes dead writers' temporary files. It goes on after an error.
func (q *Queue) Replay() error {
	names, err := recordNames(q.in(inflight, ""))
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		_, err := q.read(inflight, name)
		switch {
		case err == nil:
			// What waits for the same path is the same record, or one that this version cannot read.
			errs = append(errs, q.disk.rename(q.in(inflight, name), q.in(inbox, name)))
		case errors.As(err, new(notARecord)):
			errs = append(errs, q.giveUp(name, err))
		default:
			// The record stays for the next Replay, which may be another version's.
			errs = append(errs, err)
		}
	}

	entries, err := os.ReadDir(q.in(inbox, ""))
	errs = append(errs, err)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), tempPrefix) {
			continue
		}
		info, err := entry.Info()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Its writer has given it its name since the folder was read.
		case err != nil:
			errs = append(errs, err)
		case time.Since(info.ModTime()) > tempMaxAge:
			errs = append(errs, q.disk.remove(q.in(inbox, entry.Name())))
		}
	}
	return errors.Join(errs...)
}

// A second record for a path waits in inbox/ until the first is done, so that Claim
// returns no path twice at a time.
func (q *Queue) isInFlight(name string) (bool, error) {
	_, err := q.disk.lstat(q.in(inflight, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// move reads a record where it waits, so that one it cannot read stays there, for a
// publisher that can or for a writer that replaces it.
func (q *Queue) move(name string) (storepath.Path, error) {
	if _, err := q.read(inbox, name); err != nil {
		return storepath.Path{}, err
	}
	if err := q.disk.rename(q.in(inbox, name), q.in(inflight, name)); err != nil {
		return storepath.Path{}, err
	}
	// A writer may have replaced the record since it was read. None reaches it in inflight/.
	path, err := q.read(inflight, name)
	if errors.As(err, new(notARecord)) {
		return storepath.Path{}, q.giveUp(name, err)
	}
	// After any other error the record stays in inflight/ for the next Replay.
	return path, err
}

// giveUp is for a file in inflight/ that is no record. No caller holds it, and in
// inbox/ it could replace a record that a writer has added since.
func (q *Queue) giveUp(name string, unread error) error {
	if err := q.disk.rename(q.in(inflight, name), q.in(failed, name)); err != nil {
		return errors.Join(unread, err)
	}
	return fmt.Errorf("%w, so it is in %s now", unread, q.in(failed, ""))
}

func (q *Queue) read(subfolder, name string) (storepath.Path, error) {
	content, err := q.readStart(q.in(subfolder, name))
	if err != nil {
		return storepath.Path{}, err
	}
	path, err := q.parse(name, content)
	if err == nil {
		return path, nil
	}
	err = fmt.Errorf("%s: %w", name, err)
	if errors.As(err, new(otherVersion)) {
		return storepath.Path{}, err
	}
	return storepath.Path{}, notARecord{err}
}

func (q *Queue) parse(name string, content []byte) (storepath.Path, error) {
	if len(content) > maxRecordSize {
		return storepath.Path{}, fmt.Errorf("it is larger than %d bytes", maxRecordSize)
	}
	var versioned struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(content, &versioned); err != nil {
		return storepath.Path{}, err
	}
	if versioned.Version != version {
		return storepath.Path{}, otherVersion(versioned.Version)
	}
	var fields record
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil {
		return storepath.Path{}, err
	}
	path, err := q.storeDir.Parse(fields.Path)
	if err != nil {
		return storepath.Path{}, err
	}
	if want := recordName(path); name != want {
		return storepath.Path{}, fmt.Errorf("it is for %s, whose record is named %s", fields.Path, want)
	}
	return path, nil
}

func (q *Queue) in(subfolder, name string) string {
	return filepath.Join(q.folder, subfolder, name)
}

func recordName(path storepath.Path) string {
	return path.BaseName() + recordSuffix
}

func recordNames(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), recordSuffix) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// oldestFirst orders by the time a record was written, which a rename keeps.
func (q *Queue) oldestFirst(folder string) ([]string, error) {
	names, err := recordNames(folder)
	if err != nil {
		return nil, err
	}
	written := make(map[string]time.Time, len(names))
	for _, name := range names {
		// A record whose time cannot be read goes first, and move finds out what else fails.
		if info, err := q.disk.lstat(filepath.Join(folder, name)); err == nil {
			written[name] = info.ModTime()
		}
	}
	slices.SortStableFunc(names, func(a, b string) int { return written[a].Compare(written[b]) })
	return names, nil
}

// readStart reads one byte more than a record may have, so that parse can tell a larger file.
func (q *Queue) readStart(name string) ([]byte, error) {
	opened, err := q.disk.open(name)
	if err != nil {
		// What cannot be opened may be a link or a socket, which is no record.
		if info, statErr := q.disk.lstat(name); statErr == nil && !info.Mode().IsRegular() {
			return nil, notARecord{err}
		}
		return nil, err
	}
	defer opened.Close()
	info, err := opened.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, notARecord{fmt.Errorf("%s is not a regular file", name)}
	}
	return io.ReadAll(io.LimitReader(opened, maxRecordSize+1))
}
