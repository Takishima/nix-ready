package check

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Takishima/nix-ready/internal/trust"
	"github.com/Takishima/nix-ready/internal/trust/trusttest"
)

// later changes a cache once the clock of a synctest bubble has moved on by after.
func later(after time.Duration, change func()) {
	go func() {
		time.Sleep(after)
		change()
	}()
}

type look struct {
	missing  []string
	unknown  []string
	nextLook time.Duration
}

// wait runs Wait and lists the looks that it reported, with paths as base names.
func wait(ctx context.Context, cache fileCache, limit time.Duration, paths ...string) (Report, []look, error) {
	var looks []look
	request := Request{StoreDir: cache.storeDir, AcceptUnsigned: true, Caches: []string{cache.address()}}
	for _, baseName := range paths {
		request.Paths = append(request.Paths, cache.in(baseName))
	}
	report, err := Wait(ctx, request, limit, func(progress Progress) error {
		reported := look{nextLook: progress.NextLook}
		for _, path := range progress.Missing {
			reported.missing = append(reported.missing, filepath.Base(path))
		}
		for _, failure := range progress.Unknown {
			reported.unknown = append(reported.unknown, filepath.Base(failure.Path))
		}
		looks = append(looks, reported)
		return nil
	})
	return report, looks, err
}

func TestWaitLooksAfterLongerAndLongerPausesUntilThePathsAreReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		later(5*time.Second, func() { cache.hold(app, lib) })
		later(70*time.Second, func() { cache.hold(lib) })
		start := time.Now()

		report, looks, err := wait(t.Context(), cache, time.Hour, app)

		if err != nil || len(report.Missing)+len(report.Unknown) != 0 {
			t.Errorf("Wait() = %+v, %v, want a report that is ready", report, err)
		}
		seconds := func(number time.Duration) time.Duration { return number * time.Second }
		want := []look{
			{missing: []string{app}, nextLook: seconds(1)},
			{missing: []string{app}, nextLook: seconds(2)},
			{missing: []string{app}, nextLook: seconds(4)},
			{missing: []string{lib}, nextLook: seconds(8)},
			{missing: []string{lib}, nextLook: seconds(16)},
			{missing: []string{lib}, nextLook: seconds(30)},
			{missing: []string{lib}, nextLook: seconds(30)},
		}
		if !reflect.DeepEqual(looks, want) {
			t.Errorf("Wait reported the looks %+v, want %+v", looks, want)
		}
		if waited := time.Since(start); waited != seconds(91) {
			t.Errorf("Wait took %v, want 1m31s", waited)
		}
	})
}

func TestWaitAsksAgainForAPathThatNoTrustedKeyHasSigned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.hold(app, lib)
		later(2*time.Second, func() { cache.holdSigned(app, lib) })
		later(5*time.Second, func() { cache.holdSigned(lib) })
		request := Request{StoreDir: "/nix/store", Caches: []string{cache.address()}, Paths: []string{cache.in(app)}, Keys: trusting(trusttest.PublicKey)}
		var untrusted, missing [][]string

		report, err := Wait(t.Context(), request, time.Hour, func(progress Progress) error {
			untrusted, missing = append(untrusted, progress.Untrusted), append(missing, progress.Missing)
			return nil
		})

		if err != nil || len(report.Missing)+len(report.Untrusted)+len(report.Unknown) != 0 {
			t.Errorf("Wait() = %+v, %v, want a report that is ready", report, err)
		}
		wantUntrusted := [][]string{{cache.in(app)}, {cache.in(app)}, nil}
		wantMissing := [][]string{nil, nil, {cache.in(lib)}}
		if !reflect.DeepEqual(untrusted, wantUntrusted) || !reflect.DeepEqual(missing, wantMissing) {
			t.Errorf("the looks gave %q as untrusted and %q as missing, want %q and %q", untrusted, missing, wantUntrusted, wantMissing)
		}
	})
}

func TestWaitAsksAgainForAPathWithoutItsNARFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.hold(app, lib)
		cache.hold(lib)
		cache.holdNAR(lib)
		later(2*time.Second, func() { cache.holdNAR(app) })
		request := Request{StoreDir: "/nix/store", Caches: []string{cache.address()}, Paths: []string{cache.in(app)}, AcceptUnsigned: true, NARFiles: true}
		var noNARFile [][]string
		start := time.Now()

		report, err := Wait(t.Context(), request, time.Hour, func(progress Progress) error {
			noNARFile = append(noNARFile, progress.NoNARFile)
			return nil
		})

		if err != nil || len(report.Missing)+len(report.NoNARFile)+len(report.Unknown) != 0 {
			t.Errorf("Wait() = %+v, %v, want a report that is ready", report, err)
		}
		if want := [][]string{{cache.in(app)}, {cache.in(app)}}; !reflect.DeepEqual(noNARFile, want) {
			t.Errorf("the looks gave %q as without a NAR file, want %q", noNARFile, want)
		}
		if waited := time.Since(start); waited != 3*time.Second {
			t.Errorf("Wait took %v, want 3s", waited)
		}
	})
}

// Nix's daemon may trust the key that signed the path. Until then another signature may come.
func TestWaitAsksAgainForASignatureThatAKeyFileOutOfReachMayCover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.write(app[:32]+".narinfo", cache.unsigned(app)+"Sig: other-1:AAAA\n")
		later(2*time.Second, func() { cache.holdSigned(app) })
		refused := func(file string) ([]byte, error) {
			return nil, &fs.PathError{Op: "open", Path: file, Err: fs.ErrPermission}
		}
		keys := trust.NewKeys([]string{trusttest.PublicKey}, []string{"/etc/nix/key.sec"}, refused)
		request := Request{StoreDir: "/nix/store", Caches: []string{cache.address()}, Paths: []string{cache.in(app)}, Keys: keys}
		var unknown []string

		report, err := Wait(t.Context(), request, time.Hour, func(progress Progress) error {
			for _, failure := range progress.Unknown {
				unknown = append(unknown, failure.Err.Error())
			}
			return nil
		})

		if err != nil || len(report.Missing)+len(report.Untrusted)+len(report.Unknown) != 0 {
			t.Errorf("Wait() = %+v, %v, want a report that is ready", report, err)
		}
		want := app[:32] + ".narinfo in " + cache.address() + `: the key "other-1" signed it, and the secret key file /etc/nix/key.sec, which may hold that key, cannot be read`
		if len(unknown) == 0 || slices.ContainsFunc(unknown, func(text string) bool { return text != want }) {
			t.Errorf("the looks before the signature gave the errors %q, want %q at least once and nothing else", unknown, want)
		}
	})
}

func TestWaitEndsAtTheLookThatFindsThatAKeyIsDamaged(t *testing.T) {
	for name, test := range map[string]struct{ uploadAfter, waits time.Duration }{
		"the first look": {},
		"a later look":   {uploadAfter: 2 * time.Second, waits: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				later(test.uploadAfter, func() { cache.holdSigned(app) })
				synctest.Wait()
				request := Request{StoreDir: "/nix/store", Caches: []string{cache.address()}, Paths: []string{cache.in(app)}, Keys: trusting("damaged")}
				start := time.Now()

				report, err := Wait(t.Context(), request, time.Hour, func(Progress) error { return nil })

				if want := "public key 1 is not of the form <name>:<key in Base64>"; err == nil || err.Error() != want {
					t.Errorf("Wait() = %+v, %v, want the error %q", report, err, want)
				}
				if waited := time.Since(start); waited != test.waits {
					t.Errorf("Wait took %v, want %v: it ends at the first look after the upload", waited, test.waits)
				}
			})
		})
	}
}

func TestWaitLooksOnceMoreASecondBeforeTheTimeLimit(t *testing.T) {
	for name, uploadedInTime := range map[string]bool{"a path uploaded before the last look": true, "a path never uploaded": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				cache.hold(app, lib)
				if uploadedInTime {
					later(16*time.Second, func() { cache.hold(lib) })
				}
				start := time.Now()

				report, looks, err := wait(t.Context(), cache, 20*time.Second, app)

				var wantMissing []string
				if !uploadedInTime {
					wantMissing = []string{cache.in(lib)}
				}
				if err != nil || !slices.Equal(report.Missing, wantMissing) || len(report.Unknown) != 0 {
					t.Errorf("Wait() = %+v, %v, want a report with %v missing", report, err, wantMissing)
				}
				if len(looks) != 5 || looks[4].nextLook != 4*time.Second {
					t.Errorf("Wait reported the looks %+v, want five, the last 4s before the look at 19s", looks)
				}
				if waited := time.Since(start); waited != 19*time.Second {
					t.Errorf("Wait took %v, want 19s", waited)
				}
			})
		})
	}
}

// looksThatTake gives a look that finds lib missing, takes the next of durations each time,
// and notes when it started.
func looksThatTake(durations ...time.Duration) (look func(context.Context) (Report, error), starts *[]time.Duration) {
	began := time.Now()
	starts = new([]time.Duration)
	return func(ctx context.Context) (Report, error) {
		*starts = append(*starts, time.Since(began))
		if err := sleep(ctx, durations[len(*starts)-1]); err != nil {
			return Report{}, err
		}
		return Report{Missing: []string{lib}}, nil
	}, starts
}

func TestTheLastLookStartsEarlierWhenTheLookBeforeItWasSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seconds := func(number time.Duration) time.Duration { return number * time.Second }
		look, starts := looksThatTake(seconds(3), seconds(3), seconds(3), seconds(3), seconds(3))
		start := time.Now()

		report, err := repeat(t.Context(), look, seconds(30), func(Progress) error { return nil })

		if err != nil || !slices.Equal(report.Missing, []string{lib}) {
			t.Errorf("repeat() = %+v, %v, want a report with lib missing", report, err)
		}
		if want := []time.Duration{0, seconds(4), seconds(9), seconds(16), seconds(24)}; !slices.Equal(*starts, want) {
			t.Errorf("the looks started at %v, want %v: the last 6s before the limit", *starts, want)
		}
		if waited := time.Since(start); waited != seconds(27) {
			t.Errorf("repeat took %v, want 27s", waited)
		}
	})
}

func TestALookFollowsASlowOneAtOnceWhenTheLastLookShouldHaveStartedByThen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seconds := func(number time.Duration) time.Duration { return number * time.Second }
		look, starts := looksThatTake(seconds(4), 0, 0, 0)
		start := time.Now()

		report, err := repeat(t.Context(), look, seconds(10), func(Progress) error { return nil })

		if err != nil || !slices.Equal(report.Missing, []string{lib}) {
			t.Errorf("repeat() = %+v, %v, want a report with lib missing", report, err)
		}
		if want := []time.Duration{0, seconds(4), seconds(6), seconds(9)}; !slices.Equal(*starts, want) {
			t.Errorf("the looks started at %v, want %v", *starts, want)
		}
		if waited := time.Since(start); waited != seconds(9) {
			t.Errorf("repeat took %v, want 9s", waited)
		}
	})
}

func TestAProgressLineThatIsTakenLateDoesNotMoveTheNextLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		look, starts := looksThatTake(0, 0, 0, 0, 0)
		takenLate := func(Progress) error {
			time.Sleep(500 * time.Millisecond)
			return nil
		}

		report, err := repeat(t.Context(), look, 10*time.Second, takenLate)

		if err != nil || !slices.Equal(report.Missing, []string{lib}) {
			t.Errorf("repeat() = %+v, %v, want a report with lib missing", report, err)
		}
		seconds := func(number time.Duration) time.Duration { return number * time.Second }
		if want := []time.Duration{0, seconds(1), seconds(3), seconds(7), seconds(9)}; !slices.Equal(*starts, want) {
			t.Errorf("the looks started at %v, want %v", *starts, want)
		}
	})
}

func TestALookFollowsAProgressLineThatIsTakenLateOnlyWhileOneFits(t *testing.T) {
	seconds := func(number float64) time.Duration { return time.Duration(number * float64(time.Second)) }
	for name, test := range map[string]struct {
		taken, ends time.Duration
		starts      []time.Duration
	}{
		"while a look fits":        {taken: seconds(4), starts: []time.Duration{0, seconds(4), seconds(8)}, ends: seconds(12)},
		"when a look fits no more": {taken: seconds(9.5), starts: []time.Duration{0}, ends: seconds(9.5)},
		"after the time limit":     {taken: seconds(20), starts: []time.Duration{0}, ends: seconds(20)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				look, starts := looksThatTake(0, 0, 0, 0)
				start := time.Now()
				takenLate := func(Progress) error {
					time.Sleep(test.taken)
					return nil
				}

				report, err := repeat(t.Context(), look, 10*time.Second, takenLate)

				if err != nil || !slices.Equal(report.Missing, []string{lib}) {
					t.Errorf("repeat() = %+v, %v, want a report with lib missing", report, err)
				}
				if waited := time.Since(start); !slices.Equal(*starts, test.starts) || waited != test.ends {
					t.Errorf("the looks started at %v and repeat took %v, want %v and %v", *starts, waited, test.starts, test.ends)
				}
			})
		})
	}
}

func TestNoLookStartsWhenOneAsLongAsTheLastNoLongerFits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		look, starts := looksThatTake(4*time.Second, 4*time.Second)
		start := time.Now()

		report, err := repeat(t.Context(), look, 10*time.Second, func(Progress) error { return nil })

		if err != nil || !slices.Equal(report.Missing, []string{lib}) {
			t.Errorf("repeat() = %+v, %v, want a report with lib missing", report, err)
		}
		if len(*starts) != 2 || time.Since(start) != 8*time.Second {
			t.Errorf("repeat looked %d times and took %v, want 2 looks and 8s", len(*starts), time.Since(start))
		}
	})
}

func TestALookThatTheTimeLimitCutsOffLeavesTheLookBeforeItToDecide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		look, starts := looksThatTake(0, time.Hour)
		start := time.Now()

		report, err := repeat(t.Context(), look, 10*time.Second, func(Progress) error { return nil })

		if err != nil || !slices.Equal(report.Missing, []string{lib}) {
			t.Errorf("repeat() = %+v, %v, want the report of the first look, with lib missing", report, err)
		}
		if len(*starts) != 2 || time.Since(start) != 10*time.Second {
			t.Errorf("repeat looked %d times and took %v, want 2 looks and 10s", len(*starts), time.Since(start))
		}
	})
}

func TestWaitEndsAtOnceOnALookupErrorThatWillNotPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		cache.write(app[:32]+".narinfo", "StorePath: /nix/store/other\n")
		start := time.Now()

		report, looks, err := wait(t.Context(), cache, time.Hour, app)

		if err != nil || len(report.Unknown) != 1 || report.Unknown[0].Path != cache.in(app) {
			t.Errorf("Wait() = %+v, %v, want a report with app unknown", report, err)
		}
		if len(looks) != 0 || time.Since(start) != 0 {
			t.Errorf("Wait reported the looks %+v and took %v, want no second look", looks, time.Since(start))
		}
	})
}

func TestACacheThatWillNotOpenEndsTheWaitForAPathThatNoCacheHolds(t *testing.T) {
	for name, held := range map[string]bool{"a path that the other cache holds": true, "a path in no cache": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cache := newCache(t, "/nix/store")
				if held {
					cache.hold(app)
				}
				forAnotherStore := newCache(t, "/gnu/store")
				request := Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{forAnotherStore.address(), cache.address()}, Paths: []string{cache.in(app)}}
				start := time.Now()

				report, err := Wait(t.Context(), request, time.Hour, func(Progress) error { return nil })

				switch {
				case err != nil:
					t.Fatal(err)
				case held && len(report.Missing)+len(report.Unknown) != 0:
					t.Errorf("Wait() = %+v, want a report that is ready", report)
				case !held && len(report.Unknown) != 1:
					t.Errorf("Wait() = %+v, want a report with app unknown", report)
				}
				if waited := time.Since(start); waited != 0 {
					t.Errorf("Wait took %v, want no second look", waited)
				}
			})
		})
	}
}

func TestWaitAsksAgainForAPathWhoseLookupFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		unreadable := filepath.Join(cache.folder, app[:32]+".narinfo")
		if err := os.Mkdir(unreadable, 0o700); err != nil {
			t.Fatal(err)
		}
		later(2*time.Second, func() {
			if err := os.Remove(unreadable); err != nil {
				t.Error(err)
			}
			cache.hold(app)
		})

		report, looks, err := wait(t.Context(), cache, time.Hour, app)

		if err != nil || len(report.Missing)+len(report.Unknown) != 0 {
			t.Errorf("Wait() = %+v, %v, want a report that is ready", report, err)
		}
		want := []look{{unknown: []string{app}, nextLook: time.Second}, {unknown: []string{app}, nextLook: 2 * time.Second}}
		if !reflect.DeepEqual(looks, want) {
			t.Errorf("Wait reported the looks %+v, want %+v", looks, want)
		}
	})
}

func TestWaitReturnsALookupThatStillFailsAtTheTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		if err := os.Mkdir(filepath.Join(cache.folder, app[:32]+".narinfo"), 0o700); err != nil {
			t.Fatal(err)
		}

		report, _, err := wait(t.Context(), cache, 10*time.Second, app)

		if err != nil || len(report.Unknown) != 1 || report.Unknown[0].Path != cache.in(app) {
			t.Errorf("Wait() = %+v, %v, want a report with app unknown", report, err)
		}
	})
}

func TestWaitStopsWithItsContextDuringAPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newCache(t, "/nix/store")
		ctx, cancel := context.WithCancel(t.Context())
		later(10*time.Second, cancel)
		start := time.Now()

		_, _, err := wait(ctx, cache, time.Hour, app)

		if !errors.Is(err, context.Canceled) {
			t.Errorf("Wait gave the error %v", err)
		}
		if waited := time.Since(start); waited != 10*time.Second {
			t.Errorf("Wait took %v, want 10s", waited)
		}
	})
}

// silentCache serves the files of held over HTTP, and never answers for a file that held lacks.
func silentCache(t *testing.T, held fileCache, asked func()) string {
	t.Helper()
	files := http.FileServer(http.Dir(held.folder))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(filepath.Join(held.folder, r.URL.Path)); err == nil {
			files.ServeHTTP(w, r)
			return
		}
		asked()
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestWaitStopsWithItsContextWhileItsProgressLineIsTaken(t *testing.T) {
	for name, taken := range map[string]time.Duration{"while a look fits": 500 * time.Millisecond, "when a look fits no more": 9500 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				look, starts := looksThatTake(0, 0)
				stoppedMeanwhile := func(Progress) error {
					stop()
					time.Sleep(taken)
					return nil
				}

				report, err := repeat(ctx, look, 10*time.Second, stoppedMeanwhile)

				if err != context.Canceled || len(report.Missing) != 0 || len(*starts) != 1 {
					t.Errorf("repeat() = %+v, %v after %d looks, want the error of the context alone after 1 look", report, err, len(*starts))
				}
			})
		})
	}
}

func TestALookThatIsCutOffSaysWhetherItHadFoundAPath(t *testing.T) {
	for name, found := range map[string]bool{"after it found a path": true, "before it found a path": false} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			held := newCache(t, "/nix/store")
			if found {
				held.hold(app, lib)
			}
			looker, err := newLooker(Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{silentCache(t, held, cancel)}, Paths: []string{held.in(app)}})
			if err != nil {
				t.Fatal(err)
			}

			_, err = looker.look(ctx)

			var afterFinding cutOffAfterFinding
			if !errors.Is(err, context.Canceled) || errors.As(err, &afterFinding) != found {
				t.Errorf("look gave the error %#v, want the error of the context, as one after a find: %v", err, found)
			}
		})
	}
}

// looksThatFind gives the looks of looksThatTake, each of which has found a path when it is cut off.
func looksThatFind(durations ...time.Duration) func(context.Context) (Report, error) {
	look, _ := looksThatTake(durations...)
	return func(ctx context.Context) (Report, error) {
		report, err := look(ctx)
		if err != nil {
			err = cutOffAfterFinding{err}
		}
		return report, err
	}
}

func TestALookCutOffAfterItFoundAPathIsAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()

		report, err := repeat(t.Context(), looksThatFind(0, time.Hour), 10*time.Second, func(Progress) error { return nil })

		if err == nil || !strings.Contains(err.Error(), "the time limit of 10s passed during a look that had found a path") {
			t.Errorf("repeat() = %+v, %v, want an error about the look that was cut off", report, err)
		}
		if waited := time.Since(start); waited != 10*time.Second {
			t.Errorf("repeat took %v, want 10s", waited)
		}
	})
}

func TestAFirstLookCutOffAfterItFoundAPathIsStillTheFirstLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		report, err := repeat(t.Context(), looksThatFind(time.Hour), 10*time.Second, func(Progress) error { return nil })

		if err == nil || !strings.Contains(err.Error(), "the time limit of 10s passed during the first look") {
			t.Errorf("repeat() = %+v, %v, want the error of a first look that was cut off", report, err)
		}
	})
}

func TestALookThatFoundAPathAndIsStoppedGivesTheErrorOfItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		later(5*time.Second, cancel)

		report, err := repeat(ctx, looksThatFind(0, time.Hour), 10*time.Second, func(Progress) error { return nil })

		if err != context.Canceled {
			t.Errorf("repeat() = %+v, %v, want the error of the context alone", report, err)
		}
	})
}

func TestWaitFailsWhenTheTimeLimitPassesDuringTheFirstLook(t *testing.T) {
	request := Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{silentCache(t, newCache(t, "/nix/store"), func() {})}, Paths: []string{"/nix/store/" + app}}

	report, err := Wait(t.Context(), request, 50*time.Millisecond, func(Progress) error { return nil })

	if err == nil || !strings.Contains(err.Error(), "the time limit of 50ms passed during the first look") {
		t.Errorf("Wait() = %+v, %v, want an error about the time limit", report, err)
	}
}

func TestWaitStopsWithItsContextDuringALook(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	request := Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{silentCache(t, newCache(t, "/nix/store"), cancel)}, Paths: []string{"/nix/store/" + app}}

	report, err := Wait(ctx, request, time.Hour, func(Progress) error { return nil })

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait() = %+v, %v, want the error of the context", report, err)
	}
}

func TestWaitStopsWhenItsProgressCannotBeReported(t *testing.T) {
	cache := newCache(t, "/nix/store")
	request := Request{StoreDir: "/nix/store", AcceptUnsigned: true, Caches: []string{cache.address()}, Paths: []string{cache.in(app)}}
	closed := errors.New("closed")

	report, err := Wait(t.Context(), request, time.Hour, func(Progress) error { return closed })

	if !errors.Is(err, closed) {
		t.Errorf("Wait() = %+v, %v, want the error of the report", report, err)
	}
}

func TestWaitFailsBeforeItLooksWhenThereIsNothingToAsk(t *testing.T) {
	report, err := Wait(t.Context(), Request{StoreDir: "/nix/store", Paths: []string{"/nix/store/" + app}}, time.Hour, nil)

	if err == nil || err.Error() != "no cache to ask" {
		t.Errorf("Wait() = %+v, %v, want the error that there is no cache to ask", report, err)
	}
}
