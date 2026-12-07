package version_test

import (
	"runtime/debug"
	"testing"

	"github.com/blagojsk/ginkgo/internal/version"
)

func TestFrom(t *testing.T) {
	bi := &debug.BuildInfo{GoVersion: "go1.27.4", Main: debug.Module{Version: "v1.2.3"}, Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"},
		{Key: "vcs.revision", Value: "0123456789abcdef"},
		{Key: "vcs.modified", Value: "true"},
	}}
	want := version.Info{Version: "v1.2.3", Revision: "0123456789abcdef", Modified: true, Go: "go1.27.4"}
	if got := version.From(bi, true); got != want {
		t.Errorf("From: %+v", got)
	}
	bi.Settings[2].Value = "false"
	if got := version.From(bi, true); got.Modified {
		t.Errorf("clean tree reported modified: %+v", got)
	}
	if got := version.From(nil, false); got != (version.Info{Version: "unknown"}) {
		t.Errorf("no build info: %+v", got)
	}
	if got := version.Get(); got.Go == "" {
		t.Errorf("this binary's build info: %+v", got)
	}
}
