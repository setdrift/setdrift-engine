// writes a target profile from an export, for setdrift target-profile: the file that says what the export's cluster is, so translating back to it restores what the profile records
// the profile itself is worked out in pkg/translate/generate.go, this file reads the export and writes the file

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
	"setdrift.io/setdrift-engine/pkg/translate"
	"setdrift.io/setdrift-engine/pkg/verify"
)

// targetProfileOptions holds the flags of setdrift target-profile
type targetProfileOptions struct {
	// platform is the platform the profile is for, the export's own when empty
	platform string
	// name is the profile's metadata.name, from the export's directory when empty
	name string
	// output is the file to write, standard output when empty
	output string
}

func newTargetProfileCmd() *cobra.Command {
	o := &targetProfileOptions{}
	cmd := &cobra.Command{
		Use:   "target-profile <path-to-export>",
		Short: "Write a target profile of an export's cluster",
		Long: "Writes a target profile, the file setdrift translate --target-profile reads, that says what the export's cluster is: its platform, variant and region, " +
			"and, for each object, what a trip to another platform changes, like a class's driver and parameters or a load balancer's certificate. " +
			"Translating back to the cluster with it restores what it records. What it doesn't record takes the target's shape, as in any translation. With --platform another platform, the profile names only that platform: " +
			"the export's objects say nothing of a cluster there, and the setdrift.io/source-class records an earlier version of SetDrift kept on translated classes are ignored, since each translation is source to destination.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// invoking run with the export directory, its defined below
			return o.run(cmd, args[0])
		},
	}
	pl := "the platform the profile is for, the export's own when not given"
	// invoking capability.Load and checking if it loads, if so the help lists its platforms, its defined in pkg/capability/capability.go
	if m, err := capability.Load(); err == nil {
		pl += ": " + m.Names("or")
	}
	cmd.Flags().StringVar(&o.platform, "platform", "", pl)
	cmd.Flags().StringVar(&o.name, "name", "", "the profile's name, its metadata.name; the export's directory name when not given")
	cmd.Flags().StringVarP(&o.output, "output", "o", "", "the file to write the profile to; standard output when not given")
	return cmd
}

// run takes the export directory, works out the profile of its cluster and writes it
func (o *targetProfileOptions) run(cmd *cobra.Command, dir string) error {
	// invoking capability.Load to read the capability map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		return err
	}
	// invoking checkExportPath to say plainly when dir isnt an export, its defined in translate.go
	if err := checkExportPath(dir); err != nil {
		return err
	}
	// invoking verify.ClusterRoot to find the cluster's directory in the export, its defined in pkg/verify/dryrun.go
	root, err := verify.ClusterRoot(dir)
	if err != nil {
		return err
	}
	// invoking kustomize.ReadExportInfo to learn the export's platform and region, its defined in pkg/emit/kustomize/exportinfo.go
	info, err := kustomize.ReadExportInfo(root)
	if err != nil {
		return err
	}
	from, region := platform.Unknown, ""
	if info != nil {
		region = info.Region
		for _, p := range m.Platforms {
			// checking if its directory is the export's platform set, if so its the export's platform
			if info.PlatformDir != "" && p.Translate.Dir == info.PlatformDir {
				from = p.Distribution
			}
		}
	}
	to := from
	// checking if --platform names another platform, if so the profile is for it
	if strings.TrimSpace(o.platform) != "" {
		// invoking targetPlatform to read it, a platform or its cloud's name, its defined in translate.go
		if to, err = targetPlatform(m, o.platform); err != nil {
			return fmt.Errorf("--platform: %w", err)
		}
	}
	// checking if theres a platform to write the profile for
	if to == platform.Unknown {
		return fmt.Errorf("%s doesn't say which platform its cluster runs on: give --platform, %s", dir, m.Names("or"))
	}
	// the region is the export's own, a profile for another platform has none from it
	if to != from {
		region = ""
	}
	name := o.name
	if name == "" {
		// invoking profileName for a name from the export's directory, its defined below
		name = profileName(root)
	}
	// invoking verify.Build to build the generic set the same way verify and translate do, its defined in pkg/verify/dryrun.go
	objs, err := verify.Build(root, root)
	if err != nil {
		return err
	}
	// invoking translate.ProfileFor to work out the profile, its defined in pkg/translate/generate.go
	p, err := translate.ProfileFor(objs, from, to, name, region, m)
	if err != nil {
		return err
	}
	b, err := p.Marshal()
	if err != nil {
		return err
	}
	// invoking targetprofile.Parse as --target-profile reads it, so a profile that wouldn't load is never written, and nothing secret-looking is
	if _, err := targetprofile.Parse(b, m); err != nil {
		return fmt.Errorf("the profile written from %s doesn't load, so it isn't written: %w", dir, err)
	}
	head := fmt.Sprintf("# the target profile of %s, written by setdrift target-profile: translating back to the cluster with it restores what it records\n", filepath.Base(root))
	// invoking translate.RecordedClasses for the classes with an earlier version's records, its defined in pkg/translate/generate.go
	// checking if any has one, if so the profile says they were ignored and why, in one line
	if rec := translate.RecordedClasses(objs); len(rec) > 0 {
		head += fmt.Sprintf("# the setdrift.io/source-class records on %s were ignored: theyre an earlier translation's, and each translation is source to destination, so say the classes you want in target.storage or objects\n", strings.Join(rec, ", "))
	}
	b = append([]byte(head), b...)
	// checking if --output names a file, if not the profile goes to standard output
	if o.output == "" {
		_, err = cmd.OutOrStdout().Write(b)
		return err
	}
	if err := os.WriteFile(o.output, b, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s, the target profile of %s for %s, with %d objects: translate with --target-profile %s\n", o.output, dir, m.For(to).Name, len(p.Objects), o.output)
	return nil
}

// notName matches what a Kubernetes name can't hold
var notName = regexp.MustCompile(`[^a-z0-9-]+`)

// profileName takes the export's directory and gives back a name a profile can have, like acme-shop
func profileName(root string) string {
	n := strings.Trim(notName.ReplaceAllString(strings.ToLower(filepath.Base(root)), "-"), "-")
	if len(n) > 63 {
		n = strings.Trim(n[:63], "-")
	}
	if n == "" {
		return "target"
	}
	return n
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
