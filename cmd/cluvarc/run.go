package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cluion/cluvarc/internal/devserver"
)

const defaultApp = "./cmd/app"

// forward returns a command that builds the app and runs it with the command's words and arguments.
// The app's exit code becomes the tool's; an --app flag picks another main package and is not passed on.
func forward(name string) func(context.Context, []string, io.Writer, io.Writer) error {
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		app, args, err := appFlag(args)
		if err != nil {
			return err
		}
		tmp, err := os.MkdirTemp("", "cluvarc-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		bin := filepath.Join(tmp, "app"+exe(runtime.GOOS))
		if err := goCmd(ctx, stderr, stderr, nil, "build", "-o", bin, app); err != nil {
			return err
		}
		cmd := exec.Command(bin, append(strings.Fields(name), args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
		if err := cmd.Start(); err != nil {
			return err
		}
		// A signal to the tool alone, such as SIGTERM from a supervisor, is passed on as an interrupt; the app decides how to stop.
		// Ctrl-C reaches the app directly as well, and a second interrupt during its shutdown does no harm.
		defer context.AfterFunc(ctx, func() { cmd.Process.Signal(os.Interrupt) })()
		return exitCode(cmd.Wait())
	}
}

// appFlag removes --app dir or --app=dir from args and returns the main package, ./cmd/app by default.
func appFlag(args []string) (string, []string, error) {
	app := defaultApp
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--app" || a == "-app":
			if i+1 == len(args) {
				return "", nil, fmt.Errorf("%w: --app needs a directory", errUsage)
			}
			app, i = args[i+1], i+1
		case strings.HasPrefix(a, "--app=") || strings.HasPrefix(a, "-app="):
			_, app, _ = strings.Cut(a, "=")
		default:
			rest = append(rest, a)
		}
	}
	return mainPackage(app), rest, nil
}

// mainPackage makes a relative directory a package path that go build accepts, such as cmd/app to ./cmd/app.
func mainPackage(dir string) string {
	if filepath.IsAbs(dir) || strings.HasPrefix(dir, ".") {
		return dir
	}
	return "./" + dir
}

func runDev(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var appArgs []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, appArgs = args[:i], args[i+1:]
	}
	fs := flag.NewFlagSet("dev", flag.ContinueOnError)
	app := fs.String("app", defaultApp, "main package")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("%w: put the app's arguments after --", errUsage)
	}
	if len(appArgs) == 0 {
		appArgs = []string{"serve"}
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "cluvarc dev: running %s %s; changes rebuild and restart it, Ctrl-C stops\n", *app, strings.Join(appArgs, " "))
	return devserver.Run(ctx, devserver.Options{Dir: dir, Package: mainPackage(*app), Args: appArgs, Log: stderr, Stdout: stdout, Stderr: stderr})
}

func runBuild(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	app := fs.String("app", defaultApp, "main package")
	goos := fs.String("os", runtime.GOOS, "target operating system")
	goarch := fs.String("arch", runtime.GOARCH, "target architecture")
	out := fs.String("out", "release", "output directory")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("%w: build takes only flags", errUsage)
	}
	_, err = os.Stat("public")
	hasPublic := err == nil
	if hasPublic {
		if err := checkOut(*out); err != nil {
			return err
		}
	}
	bin := filepath.Join(*out, filepath.Base(*app)+exe(*goos))
	env := []string{"GOOS=" + *goos, "GOARCH=" + *goarch}
	if err := goCmd(ctx, stdout, stderr, env, "build", "-trimpath", "-o", bin, mainPackage(*app)); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "built %s for %s/%s\n", bin, *goos, *goarch)
	if hasPublic {
		dst := filepath.Join(*out, "public")
		// public/ is copied fresh, so files deleted from it do not linger in the release.
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := os.CopyFS(dst, os.DirFS("public")); err != nil {
			return fmt.Errorf("copy public: %w", err)
		}
		fmt.Fprintf(stdout, "copied public/ to %s\n", dst)
	}
	return nil
}

// checkOut rejects an output directory whose copy of public/ would replace or sit inside public/ itself.
func checkOut(out string) error {
	public, err := filepath.Abs("public")
	if err != nil {
		return err
	}
	dst, err := filepath.Abs(filepath.Join(out, "public"))
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(public, dst); err == nil && filepath.IsLocal(rel) {
		where := "inside public/"
		if rel == "." {
			where = "in place of public/"
		}
		return fmt.Errorf("%w: --out %q would put the copy of public/ %s; use a directory outside public/ other than the project root", errUsage, out, where)
	}
	return nil
}

func runTest(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	target := "./..."
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--module" || a == "-module":
			if i+1 == len(args) {
				return fmt.Errorf("%w: --module needs a name", errUsage)
			}
			target, i = "./modules/"+args[i+1]+"/...", i+1
		case strings.HasPrefix(a, "--module=") || strings.HasPrefix(a, "-module="):
			_, m, _ := strings.Cut(a, "=")
			target = "./modules/" + m + "/..."
		default:
			// A package such as ./bootstrap replaces the default ./...
			if strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") {
				target = ""
			}
			rest = append(rest, a)
		}
	}
	if target != "" {
		rest = append(rest, target)
	}
	return goCmd(ctx, stdout, stderr, nil, append([]string{"test"}, rest...)...)
}

// goCmd runs the go command in the current directory with extra environment variables.
func goCmd(ctx context.Context, stdout, stderr io.Writer, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Env = append(os.Environ(), env...)
	return exitCode(cmd.Run())
}

// exitCode turns a program's failure into the tool's exit code; the program has already reported it.
func exitCode(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return exitError{exit.ExitCode()}
	}
	return err
}

func exe(goos string) string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}
