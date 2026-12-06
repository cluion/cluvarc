// Package devserver rebuilds and restarts an application while its files change.
//
// It polls file modification times and sizes, so it behaves the same on every platform.
// The running app keeps serving while a new build compiles; it is replaced only when the build succeeds and the binary differs.
package devserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// Defaults for Options.
const (
	DefaultInterval = 500 * time.Millisecond
	// settle is how long files must stay unchanged before a build starts, so a burst of saves builds once.
	settle = 200 * time.Millisecond
	// stopTimeout is how long the app may take to shut down after an interrupt before it is killed.
	stopTimeout = 10 * time.Second
)

// Options configures Run.
type Options struct {
	// Dir is the project root to watch and build in.
	Dir string
	// Package is the main package to build, such as ./cmd/app.
	Package string
	// Args are the app's arguments, such as serve.
	Args []string
	// Interval is how often files are checked, DefaultInterval when zero.
	Interval time.Duration
	// Log receives the tool's messages and must be safe for concurrent use; Stdout and Stderr receive the app's output.
	Log, Stdout, Stderr io.Writer
}

// Run builds and starts the app, then rebuilds and restarts it when a watched file changes, until ctx is canceled.
// A failed build leaves the running app alone.
// Changing .env restarts the app even when the binary is unchanged, since configuration is read at startup.
func Run(ctx context.Context, o Options) error {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	tmp, err := os.MkdirTemp("", "cluvarc-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	d := &dev{o: o, bin: filepath.Join(tmp, "app"+exe())}
	defer d.stop()

	files, err := snapshot(o.Dir)
	if err != nil {
		return err
	}
	// restart stays set until a build succeeds, so a .env change is not lost to a failed build.
	restart := !d.rebuild(ctx, files, true)
	tick := time.NewTicker(o.Interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		next, err := snapshot(o.Dir)
		if err != nil {
			return err
		}
		if maps.Equal(next, files) {
			continue
		}
		// Wait until the files stop changing.
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(settle):
			}
			again, err := snapshot(o.Dir)
			if err != nil {
				return err
			}
			if maps.Equal(again, next) {
				break
			}
			next = again
		}
		restart = restart || next[".env"] != files[".env"]
		files = next
		if d.rebuild(ctx, files, restart) {
			restart = false
		}
	}
}

type dev struct {
	o        Options
	bin      string
	sum      [sha256.Size]byte
	failure  []byte // output of the last build if it failed
	proc     *exec.Cmd
	done     chan struct{} // closed when proc exits
	stopping *atomic.Bool  // set when the tool stops proc, so its exit is not reported
}

// rebuild builds the app and restarts it if the binary changed, force is set, or the app is not running.
// It discards a build that started from files which changed meanwhile, since the next poll rebuilds anyway.
// It reports whether the build was used, so the app now runs it; otherwise the caller should force the next one again.
func (d *dev) rebuild(ctx context.Context, files map[string]stamp, force bool) bool {
	started := time.Now()
	next := d.bin + ".next"
	cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", next, d.o.Package)
	cmd.Dir = d.o.Dir
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		// The same failure again is not printed, so output written into the project cannot keep triggering builds.
		if !bytes.Equal(out, d.failure) {
			fmt.Fprintf(d.o.Log, "cluvarc dev: build failed; the running app was not changed\n%s", out)
		}
		d.failure = out
		return false
	}
	if now, err := snapshot(d.o.Dir); err != nil || !maps.Equal(now, files) {
		os.Remove(next)
		return false
	}
	b, err := os.ReadFile(next)
	if err != nil {
		fmt.Fprintf(d.o.Log, "cluvarc dev: %v\n", err)
		return false
	}
	sum := sha256.Sum256(b)
	fixed := d.failure != nil
	d.failure = nil
	if sum == d.sum && d.running() && !force {
		os.Remove(next)
		if fixed {
			fmt.Fprintln(d.o.Log, "cluvarc dev: build fixed; the running app is unchanged")
		}
		return true
	}
	d.stop()
	if err := os.Rename(next, d.bin); err != nil {
		fmt.Fprintf(d.o.Log, "cluvarc dev: %v\n", err)
		return false
	}
	d.sum = sum
	d.start()
	fmt.Fprintf(d.o.Log, "cluvarc dev: started in %s\n", time.Since(started).Round(10*time.Millisecond))
	return true
}

func (d *dev) start() {
	cmd := exec.Command(d.bin, d.o.Args...)
	cmd.Dir = d.o.Dir
	cmd.Stdout, cmd.Stderr = d.o.Stdout, d.o.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(d.o.Log, "cluvarc dev: start: %v\n", err)
		return
	}
	done := make(chan struct{})
	stopping := new(atomic.Bool)
	go func() {
		err := cmd.Wait()
		if !stopping.Load() {
			fmt.Fprintf(d.o.Log, "cluvarc dev: app exited (%v); waiting for changes\n", exitText(err))
		}
		close(done)
	}()
	d.proc, d.done, d.stopping = cmd, done, stopping
}

func (d *dev) running() bool {
	if d.proc == nil {
		return false
	}
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

// stop interrupts the app so it can shut down cleanly, and kills it if it has not exited within stopTimeout.
func (d *dev) stop() {
	if !d.running() {
		return
	}
	d.stopping.Store(true)
	// Windows has no interrupt signal for other processes, so the app is killed there.
	if err := d.proc.Process.Signal(os.Interrupt); err != nil {
		d.proc.Process.Kill()
	}
	select {
	case <-d.done:
	case <-time.After(stopTimeout):
		fmt.Fprintf(d.o.Log, "cluvarc dev: app did not stop within %s; killing it\n", stopTimeout)
		d.proc.Process.Kill()
		<-d.done
	}
}

// stamp identifies a version of a file.
type stamp struct {
	mod  int64 // modification time in nanoseconds
	size int64
}

// skipDirs are not watched at any depth, and rootSkipDirs only in the project root:
// dependencies, test data, runtime data and build output. A module may still be called storage.
var (
	skipDirs     = map[string]bool{"node_modules": true, "vendor": true, "testdata": true}
	rootSkipDirs = map[string]bool{"storage": true, "release": true}
)

// snapshot returns the watched files under dir, by slash-separated relative path.
// Tests, logs and directories whose names start with a dot are skipped, but files such as .env are watched.
func snapshot(dir string) (map[string]stamp, error) {
	files := map[string]stamp{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		// A file deleted while walking is simply gone from this snapshot.
		if errors.Is(err, fs.ErrNotExist) && path != dir {
			return nil
		}
		// A directory the user cannot read holds nothing go build could compile either, such as a database volume.
		if errors.Is(err, fs.ErrPermission) && e != nil && e.IsDir() {
			return filepath.SkipDir
		}
		if err != nil {
			return err
		}
		name := e.Name()
		if e.IsDir() {
			if path != dir && (strings.HasPrefix(name, ".") || skipDirs[name] || rootSkipDirs[name] && filepath.Dir(path) == filepath.Clean(dir)) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".log") {
			return nil
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = stamp{info.ModTime().UnixNano(), info.Size()}
		return nil
	})
	return files, err
}

// exitText describes how the app exited.
func exitText(err error) string {
	if err == nil {
		return "status 0"
	}
	return err.Error()
}

func exe() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
