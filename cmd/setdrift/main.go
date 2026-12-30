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
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// main hands off to run and exits with whatever status it gives back, run is defined below
func main() { os.Exit(run()) }

// run takes the command line, runs it and gives back the exit status
// its split out from main so the deferred cleanup still runs before the program exits
func run() int {
	// setting up ctrl-c so an export stops cleanly instead of in the middle of writing files
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	// putting normal signal handling back once run returns
	defer stop()
	// after the first ctrl-c we let go of the signal, so a second ctrl-c force quits anything stuck
	go func() { <-ctx.Done(); stop() }()

	// invoking newRootCmd to build the commands and execute to run the one that was typed, both defined below
	// invoking exit to print the error, if any, and pick the status, its defined below
	return exit(os.Stderr, execute(ctx, newRootCmd(), os.Args[1:]))
}

// exit takes where errors go and the command's error, prints the error and gives back the exit status
func exit(w io.Writer, err error) int {
	// checking if the command finished without an error, if so we exit with 0
	if err == nil {
		return 0
	}
	// checking if the command picked its own exit status, like diff --exit-code does
	var ee *exitError
	if errors.As(err, &ee) {
		// checking if theres also a message to print before exiting with that status
		if ee.err != nil {
			printError(w, ee.err)
		}
		return ee.code
	}
	// anything else is a terminal error, print it and exit with 1
	printError(w, err)
	return 1
}

// printError writes a terminal error to w, each error in it an API server, a webhook or the network gave in its class and structure, never its text
// invoking redact.Scrub, its defined in pkg/redact/errtext.go, SetDrift's own wording around them is kept
func printError(w io.Writer, err error) {
	fmt.Fprintln(w, "error:", redact.Scrub(err))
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
	// invoking hideError so no key that looks like a secret is printed in the error, its defined in hidekeys.go
	err = hideError(root, err)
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
	// making help with an unknown command an error, as the command itself is, cobra's own prints the root's usage and exits 0
	root.InitDefaultHelpCmd()
	h, _, _ := root.Find([]string{"help"})
	h.Args = func(c *cobra.Command, args []string) error {
		_, _, err := c.Root().Find(args)
		return err
	}
	// defining --version so setdrift --version prints the same line as setdrift version
	// no cobra template is set, for the version, usage or help: running a text/template makes the linker keep every exported method, which about doubles the binary (make size)
	// the root runs nothing, so cobra shows its help for --version, and the help hook prints the version line instead
	root.Flags().Bool("version", false, "print the version, the same as setdrift version")
	help := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		// checking if its the root with --version, if so its the version line, else the help
		if v, _ := c.Flags().GetBool("version"); c == root && v {
			fmt.Fprintf(c.OutOrStdout(), "setdrift %s (%s)\n", version.Version, version.Commit)
			return
		}
		help(c, args)
	})
	// invoking usage for every command's usage text, cobra's own without a template, with the flags through plainFlagUsages, its defined below
	root.SetUsageFunc(usage)
	return root
}

// usage takes a command and writes its usage text as cobra's default does, with each flag set through plainFlagUsages, so a bool flag shows as --force and not --force[=true|false]
// cobra 1.10's defaultUsageFunc, github.com/spf13/cobra@v1.10.2 command.go:1974-2040, written out so no template runs
func usage(c *cobra.Command) error {
	w := c.OutOrStderr()
	// pad writes a name padded to the width cobra lines names up at
	pad := func(s string, n int) string { return fmt.Sprintf("%-*s", n, s) }
	// listed tells if a subcommand is shown in the list, help too
	listed := func(sub *cobra.Command) bool { return sub.IsAvailableCommand() || sub.Name() == "help" }
	fmt.Fprint(w, "Usage:")
	if c.Runnable() {
		fmt.Fprintf(w, "\n  %s", c.UseLine())
	}
	if c.HasAvailableSubCommands() {
		fmt.Fprintf(w, "\n  %s [command]", c.CommandPath())
	}
	if len(c.Aliases) > 0 {
		fmt.Fprintf(w, "\n\nAliases:\n  %s", c.NameAndAliases())
	}
	if c.HasExample() {
		fmt.Fprintf(w, "\n\nExamples:\n%s", c.Example)
	}
	if c.HasAvailableSubCommands() {
		// going through the groups, then the commands in none, as cobra lists them
		if len(c.Groups()) == 0 {
			fmt.Fprint(w, "\n\nAvailable Commands:")
			for _, sub := range c.Commands() {
				if listed(sub) {
					fmt.Fprintf(w, "\n  %s %s", pad(sub.Name(), sub.NamePadding()), sub.Short)
				}
			}
		} else {
			for _, g := range c.Groups() {
				fmt.Fprintf(w, "\n\n%s", g.Title)
				for _, sub := range c.Commands() {
					if sub.GroupID == g.ID && listed(sub) {
						fmt.Fprintf(w, "\n  %s %s", pad(sub.Name(), sub.NamePadding()), sub.Short)
					}
				}
			}
			if !c.AllChildCommandsHaveGroup() {
				fmt.Fprint(w, "\n\nAdditional Commands:")
				for _, sub := range c.Commands() {
					if sub.GroupID == "" && listed(sub) {
						fmt.Fprintf(w, "\n  %s %s", pad(sub.Name(), sub.NamePadding()), sub.Short)
					}
				}
			}
		}
	}
	if c.HasAvailableLocalFlags() {
		fmt.Fprintf(w, "\n\nFlags:\n%s", strings.TrimRightFunc(plainFlagUsages(c.LocalFlags()), unicode.IsSpace))
	}
	if c.HasAvailableInheritedFlags() {
		fmt.Fprintf(w, "\n\nGlobal Flags:\n%s", strings.TrimRightFunc(plainFlagUsages(c.InheritedFlags()), unicode.IsSpace))
	}
	if c.HasHelpSubCommands() {
		fmt.Fprint(w, "\n\nAdditional help topics:")
		for _, sub := range c.Commands() {
			if sub.IsAdditionalHelpTopicCommand() {
				fmt.Fprintf(w, "\n  %s %s", pad(sub.CommandPath(), sub.CommandPathPadding()), sub.Short)
			}
		}
	}
	if c.HasAvailableSubCommands() {
		fmt.Fprintf(w, "\n\nUse \"%s [command] --help\" for more information about a command.", c.CommandPath())
	}
	fmt.Fprintln(w)
	return nil
}

// plainFlagUsages takes a command's flags and gives back their usage lines with no [=true|false] after a bool flag
// pflag adds it for every bool, so the bools are shown through plainValue, which hides that the flag takes no value
func plainFlagUsages(fs *pflag.FlagSet) string {
	shown := pflag.NewFlagSet(fs.Name(), pflag.ContinueOnError)
	shown.SortFlags = fs.SortFlags
	fs.VisitAll(func(f *pflag.Flag) {
		c := *f
		// checking if its a bool, if so its value is wrapped so the line shows only its name
		if f.Value.Type() == "bool" {
			c.Value = plainValue{f.Value}
		}
		shown.AddFlag(&c)
	})
	return shown.FlagUsages()
}

// plainValue holds a flag's value for its usage line only, without the IsBoolFlag that makes pflag print [=true|false]
type plainValue struct{ v pflag.Value }

func (p plainValue) String() string     { return p.v.String() }
func (p plainValue) Set(s string) error { return p.v.Set(s) }
func (p plainValue) Type() string       { return p.v.Type() }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
