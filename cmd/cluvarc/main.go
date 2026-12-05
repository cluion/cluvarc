// Command cluvarc is the Cluvarc development tool; it currently provides only the module check prototype.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"go.cluion.com/cluvarc/internal/modcheck"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the exit code: 0 on success, 1 on violations, and 2 on usage or execution errors.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "module" || args[1] != "check" {
		fmt.Fprintln(stderr, "usage: cluvarc module check [packages]")
		return 2
	}
	patterns := args[2:]
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	pkgs, err := modcheck.List(ctx, patterns...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	vs := modcheck.Check(pkgs)
	for _, v := range vs {
		fmt.Fprintln(stdout, v)
	}
	if len(vs) > 0 {
		fmt.Fprintf(stderr, "module check: %d violation(s)\n", len(vs))
		return 1
	}
	fmt.Fprintf(stdout, "module check: ok (%d packages)\n", len(pkgs))
	return 0
}
