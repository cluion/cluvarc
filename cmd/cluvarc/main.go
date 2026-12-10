// Command cluvarc is the Cluvarc development tool.
//
// It creates projects and module files, checks module boundaries, rebuilds the app while you work, builds releases, and forwards the app's commands, such as migrate and its own, to the app's binary, which offers them in production too.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"
)

func main() {
	// The tool waits for the app it runs; an interrupt reaches both, and the app decides how to stop.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// errUsage marks a command line the tool cannot run; the exit code is then 2.
var errUsage = errors.New("usage")

// exitError carries the exit code of a program the tool ran, which has already reported its own failure.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

type command struct {
	name  string // the words that select the command
	args  string // the arguments after the name, for help
	text  string
	run   func(ctx context.Context, args []string, stdout, stderr io.Writer) error
	group string // a blank line separates groups in help
}

var commands []command

func init() {
	commands = []command{
		{"new", "<dir> [--module path] [--db sqlite|postgres|mysql] [--framework dir]", "create a project", runNew, "project"},
		{"make", "<kind> <name> [--module name]", "create a module, migration, controller, service, model or middleware", runMake, "project"},
		{"dev", "[--app ./cmd/app] [-- app arguments]", "run the app, rebuilding and restarting it when files change", runDev, "run"},
		{"test", "[--module name] [go test flags] [packages]", "run the tests of the project, one module or some packages", runTest, "run"},
		{"build", "[--app ./cmd/app] [--os os] [--arch arch] [--out release]", "build the app for release", runBuild, "run"},
		{"module list", "[packages]", "list the modules", runModuleList, "modules"},
		{"module check", "[packages]", "check that modules import each other only through contracts", runModuleCheck, "modules"},
		{"module graph", "[packages]", "show which modules use which", runModuleGraph, "modules"},
		{"migrate", "up [module] | status | rollback <module> [n]", "manage the database schema, through the app", forward("migrate"), "app"},
		{"route list", "", "list the app's routes", forward("route list"), "app"},
		{"queue work", "", "run queued jobs only, if the app offers it", forward("queue work"), "app"},
		{"queue list", "[n]", "list pending and running jobs, if the app offers it", forward("queue list"), "app"},
		{"queue stats", "", "count jobs by name and status, if the app offers it", forward("queue stats"), "app"},
		{"queue failed", "[n]", "list failed jobs, if the app offers it", forward("queue failed"), "app"},
		{"queue show", "<id>", "show a job with its payload and error, if the app offers it", forward("queue show"), "app"},
		{"queue retry", "<id>", "run a failed job again, if the app offers it", forward("queue retry"), "app"},
		{"queue forget", "<id>", "delete a failed or pending job, if the app offers it", forward("queue forget"), "app"},
		{"queue flush", "", "delete every failed job, if the app offers it", forward("queue flush"), "app"},
		{"schedule run", "", "run scheduled tasks only, if the app offers it", forward("schedule run"), "app"},
		{"schedule list", "", "list scheduled tasks and their next run, if the app offers it", forward("schedule list"), "app"},
		{"schedule now", "<task>", "run a scheduled task once now, if the app offers it", forward("schedule now"), "app"},
		{"version", "", "print the cluvarc version", runVersion, "help"},
		{"help", "", "list the commands", runHelp, "help"},
	}
}

// run runs the command that args select and returns the exit code: 0 on success, 1 on failure and 2 on a usage error.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		args = []string{"help"}
	}
	var found *command
	var n int
	for i, c := range commands {
		words := strings.Fields(c.name)
		if len(words) > n && len(words) <= len(args) && strings.Join(args[:len(words)], " ") == c.name {
			found, n = &commands[i], len(words)
		}
	}
	if found == nil {
		// Other commands, such as the app's own, go to the app when there is one.
		app, _, err := appFlag(args)
		if err == nil {
			_, err = os.Stat(app)
		}
		if err != nil {
			fmt.Fprintf(stderr, "cluvarc: unknown command %q; run \"cluvarc help\" for the list\n", strings.Join(args, " "))
			return 2
		}
		found = &command{name: args[0], run: forward("")}
	}
	err := found.run(ctx, args[n:], stdout, stderr)
	var exit exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.code
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintf(stdout, "usage: cluvarc %s %s\n", found.name, found.args)
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintf(stderr, "cluvarc %s: %v\nusage: cluvarc %s %s\n", found.name, err, found.name, found.args)
		return 2
	}
	fmt.Fprintf(stderr, "cluvarc %s: %v\n", found.name, err)
	return 1
}

func runHelp(_ context.Context, args []string, stdout, _ io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: help takes no arguments", errUsage)
	}
	fmt.Fprintln(stdout, "usage: cluvarc <command> [arguments]")
	tw := tabwriter.NewWriter(stdout, 0, 0, 3, ' ', 0)
	group := ""
	for _, c := range commands {
		if c.group != group {
			fmt.Fprintln(tw)
			group = c.group
		}
		fmt.Fprintf(tw, "  %s\t%s\n", strings.TrimSpace(c.name+" "+c.args), c.text)
	}
	tw.Flush()
	fmt.Fprintln(stdout, "\nThe app commands, and any other command, build and run the app (./cmd/app, or --app dir) with the same arguments.")
	fmt.Fprintln(stdout, "The app's help lists its own: go run ./cmd/app help")
	return nil
}

func runVersion(_ context.Context, args []string, stdout, _ io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("%w: version takes no arguments", errUsage)
	}
	fmt.Fprintln(stdout, "cluvarc", version())
	return nil
}

// version returns the module version this tool was built from, or "(devel)" for a build from a source checkout.
func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

// parse parses flags that may appear anywhere among args and returns the other arguments in order.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, fmt.Errorf("%w: %w", errUsage, err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return rest, nil
		}
		rest, args = append(rest, args[0]), args[1:]
	}
}
