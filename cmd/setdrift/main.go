// entry point for the setdrift cli, builds the command tree and runs whatever command was typed
// the commands themselves live in the other files in this folder, export.go, verify.go, diff.go and so on
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/klog/v2"

	"setdrift.io/setdrift-engine/internal/version"
)

// main hands off to run and exits with whatever status it gives back, run is defined below
func main() { os.Exit(run()) }

// run takes the command line, runs it and gives back the exit status
// its split out from main so the deferred cleanup still runs before the program exits
func run() int {
	// invoking quietClientLogs so client-go's own log lines never reach the terminal, its defined below
	quietClientLogs()
	// setting up ctrl-c so an export stops cleanly instead of in the middle of writing files
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	// putting normal signal handling back once run returns
	defer stop()
	// after the first ctrl-c we let go of the signal, so a second ctrl-c force quits anything stuck
	go func() { <-ctx.Done(); stop() }()

	// invoking newRootCmd to build the commands and execute to run the one that was typed, both defined below
	err := execute(ctx, newRootCmd(), os.Args[1:])
	// checking if the command finished without an error, if so we exit with 0
	if err == nil {
		return 0
	}
	// checking if the command picked its own exit status, like diff --exit-code does
	var ee *exitError
	if errors.As(err, &ee) {
		// checking if theres also a message to print before exiting with that status
		if ee.err != nil {
			printError(os.Stderr, ee.err)
		}
		return ee.code
	}
	// anything else is a terminal error, print it and exit with 1
	printError(os.Stderr, err)
	return 1
}

// quietClientLogs drops client-go's klog lines, like its throttling one, which names the request's URL with the server's path, a token in it included
// what setdrift has to say about a request comes back as an error instead
func quietClientLogs() {
	klog.SetLogger(logr.Discard())
}

// printError takes the writer and a terminal error and prints it
// invoking hideRequestURL so a request's URL, which can hold a token in its path or query, never reaches the terminal, its defined in kubeconfig.go
func printError(w io.Writer, err error) {
	fmt.Fprintln(w, "error:", hideRequestURL(err))
}

// execute takes a context, the command tree and the command line, runs the command and gives back its error
// with --exit-code on, an error the command didnt pick a status for exits 2, a flag or argument error included, since 1 means "they differ"
func execute(ctx context.Context, root *cobra.Command, args []string) error {
	root.SetArgs(args)
	// noting when the flags fail to parse, as then cobra may have stopped before a later --exit-code
	flagErr := false
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		flagErr = true
		return err
	})
	cmd, err := root.ExecuteContextC(ctx)
	// checking if the command failed without picking its own status, with --exit-code on, if so the error exits with 2
	if err != nil && !errors.As(err, new(*exitError)) && exitCodeOn(cmd, args, flagErr) {
		return &exitError{code: 2, err: err}
	}
	return err
}

// exitCodeOn takes the command that ran, the command line and whether its flags failed to parse, and tells if --exit-code was turned on
// when they parsed, the flag's value says, when they didnt, the command line is read, as a flag error stops cobra before it parses a later --exit-code
func exitCodeOn(cmd *cobra.Command, args []string, flagErr bool) bool {
	// checking if no command was found or it has no --exit-code, if so its off
	if cmd == nil {
		return false
	}
	flags := cmd.Flags()
	f := flags.Lookup("exit-code")
	if f == nil {
		return false
	}
	// checking if the flags parsed, if so cobra's value is right, a flag's value that reads --exit-code included
	if !flagErr {
		return f.Value.String() == "true"
	}
	on := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		// checking if the flags have ended, if so the rest are arguments
		if a == "--" {
			break
		}
		// checking if this is --exit-code, alone or with a value, the last one given wins as it does in pflag
		// a value thats not true or false is on, as asking for it with a typo is still asking
		if a == "--exit-code" {
			on = true
			continue
		}
		if v, ok := strings.CutPrefix(a, "--exit-code="); ok {
			b, err := strconv.ParseBool(v)
			on = b || err != nil
			continue
		}
		// invoking takesValue to see if the next argument is this flag's value, its defined below, if so its skipped
		if takesValue(flags, a) {
			i++
		}
	}
	return on
}

// takesValue takes the flags and an argument and tells if its a flag whose value is the next argument, like --format or -n given alone
func takesValue(flags *pflag.FlagSet, a string) bool {
	// checking if its a long flag, a value after = is its own
	if name, ok := strings.CutPrefix(a, "--"); ok {
		f := flags.Lookup(name)
		return f != nil && f.NoOptDefVal == ""
	}
	// checking if its shorthand, a group like -vn reads its letters in turn, the first that takes a value takes the rest or the next argument
	short, ok := strings.CutPrefix(a, "-")
	if !ok || short == "" {
		return false
	}
	for j := 0; j < len(short); j++ {
		f := flags.ShorthandLookup(short[j : j+1])
		// checking if the letter is unknown, if so cobra stopped on it
		if f == nil {
			return false
		}
		// checking if it takes a value, if so its the rest of the group, or the next argument when the group ends
		if f.NoOptDefVal == "" {
			return j == len(short)-1
		}
	}
	return false
}

// newRootCmd builds the command tree fresh each time, so tests can run commands one after another without state carrying over
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "setdrift",
		Short: "Export Kubernetes cluster configuration as a Git-ready repository",
		// telling cobra not to print usage and errors itself, run already prints the error once
		SilenceUsage:  true,
		SilenceErrors: true,
		// invoking checkFlags before any command runs, so a flag given without the flag it needs, or with one it cant be used with, is refused, its defined in flagrules.go
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error { return checkFlags(cmd) },
	}
	// checking if kubectl started us as kubectl setdrift, if so the help text shows that name instead
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "kubectl-setdrift" {
		root.Annotations = map[string]string{cobra.CommandDisplayNameAnnotation: "kubectl setdrift"}
	}

	// invoking each newXCmd function to add the subcommands, theyre defined in export.go, verify.go, diff.go, snapshot.go and helm.go
	// version is small enough to define right here
	root.AddCommand(newExportCmd(), newVerifyCmd(), newDiffCmd(), newTranslateCmd(), newTargetProfileCmd(), newSnapshotCmd(), newHelmPostRenderCmd(), &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "setdrift %s (%s)\n", version.Version, version.Commit)
		},
	})
	return root
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
