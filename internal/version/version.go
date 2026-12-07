// Package version reports what this binary was built from, as the Go
// toolchain stamped it: the module version (the tag, for a release build) and
// the VCS revision and dirty flag.
package version

import "runtime/debug"

type Info struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
	Modified bool   `json:"modified"`
	Go       string `json:"go"`
}

// Get reads this binary's build info.
func Get() Info { return From(debug.ReadBuildInfo()) }

// From extracts Info from build info; ok is false for a binary built without
// module support.
func From(bi *debug.BuildInfo, ok bool) Info {
	if !ok {
		return Info{Version: "unknown"}
	}
	info := Info{Version: bi.Main.Version, Go: bi.GoVersion}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			info.Revision = s.Value
		case "vcs.modified":
			info.Modified = s.Value == "true"
		}
	}
	return info
}
