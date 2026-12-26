// tests how the version and commit get settled from -ldflags and Go's build information

package version

import (
	"runtime/debug"
	"testing"
)

// check that -ldflags values win, Go's build information fills in otherwise, and "dev" and "none" come back when neither knows
func TestResolve(t *testing.T) {
	// builds the two vcs settings Go records for a build in a git checkout
	vcs := func(rev, modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}
	}
	// each case is the build information and -ldflags values given, and the version and commit they should settle on
	for _, c := range []struct {
		name                    string
		info                    *debug.BuildInfo
		version, commit         string
		wantVersion, wantCommit string
	}{
		{"ldflags set both", &debug.BuildInfo{Main: debug.Module{Version: "v9.9.9"}, Settings: vcs("0123456789abcdef", "false")},
			"v0.1.0", "abc1234", "v0.1.0", "abc1234"},
		{"go install @v0.1.0", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}},
			"", "", "v0.1.0", "none"},
		{"build in a checkout", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261111120000-0123456789ab+dirty"}, Settings: vcs("0123456789abcdef", "true")},
			"", "", "v0.0.0-20261111120000-0123456789ab+dirty", "0123456-dirty"},
		{"ldflags commit, no tag", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("0123456789abcdef", "false")},
			"", "abc1234", "dev", "abc1234"},
		{"nothing known", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "", "", "dev", "none"},
		{"no build info", nil, "", "", "dev", "none"},
	} {
		v, cm := resolve(c.info, c.version, c.commit)
		// checking if either value differs from the one expected
		if v != c.wantVersion || cm != c.wantCommit {
			t.Errorf("%s: %q %q, want %q %q", c.name, v, cm, c.wantVersion, c.wantCommit)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
