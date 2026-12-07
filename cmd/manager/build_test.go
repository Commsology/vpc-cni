package main

import (
	"os"
	"regexp"
	"testing"
)

// A build that names main.go alone leaves out every other file in the package.
var singleFileBuild = regexp.MustCompile(`go build[^\n]*cmd/(manager|bff)/main\.go`)

func TestBuildsCompileWholePackages(t *testing.T) {
	for _, f := range []string{"../../Dockerfile", "../bff/Dockerfile", "../../Makefile"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if m := singleFileBuild.Find(b); m != nil {
			t.Errorf("%s builds a single file: %q", f, m)
		}
	}
}
