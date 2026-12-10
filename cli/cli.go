// Package cli runs an application binary's subcommands, such as serve, migrate and route list.
//
// The application's main builds its modules and passes the commands it offers to Run.
// The same commands serve production, where the compiled binary runs them, and development, where the cluvarc tool forwards to them.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/cluion/cluvarc"
)

// ErrUsage reports a command line that selects no command or gives a command the wrong arguments.
var ErrUsage = errors.New("usage")

// Command is a subcommand of an application binary.
type Command struct {
	// Name is the words that select the command, such as "serve" or "route list".
	Name string
	// Usage lists the ways to call the command, for help.
	Usage []Usage
	// Run receives the arguments after Name and writes its results to out; it returns an error wrapping ErrUsage for wrong arguments.
	Run func(ctx context.Context, args []string, out io.Writer) error
}

// Usage is one way to call a command.
type Usage struct {
	// Args is the arguments after the command name, such as "[module]".
	Args string
	// Text says what the command does when called this way.
	Text string
}

// Run runs the command that args select, writing its results to out.
// With no arguments it runs "serve", or lists the commands as "help" does when there is no "serve", such as in a command line tool.
// The longest matching command name wins, so "queue work" is chosen over "queue".
func Run(ctx context.Context, args []string, out io.Writer, cmds ...Command) error {
	if len(args) == 0 {
		args = []string{"help"}
		if slices.ContainsFunc(cmds, func(c Command) bool { return c.Name == "serve" }) {
			args = []string{"serve"}
		}
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return help(out, cmds)
	}
	var found *Command
	var n int
	for i, c := range cmds {
		words := strings.Fields(c.Name)
		if len(words) > n && len(words) <= len(args) && slices.Equal(words, args[:len(words)]) {
			found, n = &cmds[i], len(words)
		}
	}
	if found == nil {
		return fmt.Errorf("%w: unknown command %q; run %q for the list", ErrUsage, strings.Join(args, " "), program()+" help")
	}
	err := found.Run(ctx, args[n:], out)
	if errors.Is(err, ErrUsage) {
		var b strings.Builder
		help(&b, []Command{*found})
		return fmt.Errorf("%w\n%s", err, strings.TrimSuffix(b.String(), "\n"))
	}
	return err
}

// Exit reports err and returns the exit code for os.Exit: 0 without an error, 2 for usage errors, which are printed as they are, and 1 for others.
// An error with an ExitCode method that returns 1 to 255, such as one of the app's own or an *exec.ExitError, gives that code instead of 1.
// An error from the App that Serve or App ran is logged, next to the App's own records.
// Any other error, such as from migrate, a queue command or a command of the app's own, is printed as "program: error", as a command line tool does.
func Exit(log *slog.Logger, err error) int {
	var re runError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrUsage):
		fmt.Fprintln(os.Stderr, err)
		return 2
	case errors.As(err, &re):
		log.Error(program()+" failed", "error", err)
	default:
		fmt.Fprintf(os.Stderr, "%s: %v\n", program(), err)
	}
	// A code outside 1 to 255, such as the -1 of a process killed by a signal, would not reach the shell as it is.
	if c, ok := errors.AsType[exitCoder](err); ok && c.ExitCode() >= 1 && c.ExitCode() <= 255 {
		return c.ExitCode()
	}
	return 1
}

// exitCoder is an error that chooses the exit code.
type exitCoder interface {
	error
	ExitCode() int
}

// runError marks an error from the App that Serve or App ran, which Exit logs.
type runError struct{ error }

func (e runError) Unwrap() error { return e.error }

func run(ctx context.Context, app cluvarc.Runner) error {
	if err := app.Run(ctx); err != nil {
		return runError{err}
	}
	return nil
}

func help(out io.Writer, cmds []Command) error {
	fmt.Fprintf(out, "usage: %s <command> [arguments]\n\ncommands:\n", program())
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, c := range cmds {
		for _, u := range c.Usage {
			fmt.Fprintf(tw, "  %s\t%s\n", strings.TrimSpace(c.Name+" "+u.Args), u.Text)
		}
	}
	return tw.Flush()
}

func program() string { return filepath.Base(os.Args[0]) }
