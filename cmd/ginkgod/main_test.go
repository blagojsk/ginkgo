package main

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"testing"

	"github.com/blagojsk/ginkgo/internal/version"
)

// TestMain lets a test run main itself in a child copy of this binary.
func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv("GINKGOD_TEST_ARGS"); ok {
		os.Args = []string{"ginkgod", args}
		main()
	}
	os.Exit(m.Run())
}

func ginkgod(t *testing.T, arg string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "GINKGOD_TEST_ARGS="+arg)
	// The child writes its coverage where this run collects it.
	if f := flag.Lookup("test.gocoverdir"); f != nil && f.Value.String() != "" {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+f.Value.String())
	}
	return cmd.Output()
}

func TestMainExitsWithTheCommandsStatus(t *testing.T) {
	out, err := ginkgod(t, "version")
	var info version.Info
	if err != nil || json.Unmarshal(out, &info) != nil || info.Go == "" {
		t.Errorf("ginkgod version: %v %s", err, out)
	}
	_, err = ginkgod(t, "no-such-command")
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 || len(ee.Stderr) == 0 {
		t.Errorf("unknown command: %v", err)
	}
}
