// Command cc2butane converts a subset of cloud-config into a Butane config.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"cc2butane"
)

func main() {
	failure := flag.String("failure", "continue", "failure semantics for synthesized command scripts: continue|abort|continue-report")
	guard := flag.String("guard", "sentinel", "once-only mechanism for runcmd: sentinel|remain-after-exit")
	flag.Parse()

	opts := cc2butane.DefaultOptions()
	switch *failure {
	case "continue":
		opts.Failure = cc2butane.FailureContinue
	case "abort":
		opts.Failure = cc2butane.FailureAbort
	case "continue-report":
		opts.Failure = cc2butane.FailureContinueReport
	default:
		fatalf("unknown -failure %q", *failure)
	}
	switch *guard {
	case "sentinel":
		opts.Guard = cc2butane.GuardSentinel
	case "remain-after-exit":
		opts.Guard = cc2butane.GuardRemainAfterExit
	default:
		fatalf("unknown -guard %q", *guard)
	}

	var src []byte
	var err error
	if args := flag.Args(); len(args) > 0 {
		src, err = os.ReadFile(args[0])
	} else {
		src, err = io.ReadAll(os.Stdin)
	}
	if err != nil {
		fatalf("reading input: %v", err)
	}

	res, err := cc2butane.Convert(src, opts)
	if err != nil {
		fatalf("%v", err)
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
	os.Stdout.Write(res.Butane)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "cc2butane: "+format+"\n", args...)
	os.Exit(1)
}
