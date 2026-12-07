// Command sitecheck compares the rendered prod and DR overlays of one network
// definition and refuses a change that would break a VM's address at the other
// site.
//
//	kubectl kustomize overlays/prod > /tmp/prod.yaml
//	kubectl kustomize overlays/dr > /tmp/dr.yaml
//	sitecheck prod=/tmp/prod.yaml dr=/tmp/dr.yaml
//
// Exit 1 when a check fails, 2 on a usage or read error.
package main

import (
	"fmt"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: sitecheck <site>=<rendered.yaml> <site>=<rendered.yaml>")
		return 2
	}
	var names [2]string
	var objs [2][]*unstructured.Unstructured
	for i, arg := range args {
		name, path, ok := strings.Cut(arg, "=")
		if !ok || name == "" || path == "" {
			fmt.Fprintf(os.Stderr, "sitecheck: %q is not <site>=<file>\n", arg)
			return 2
		}
		loaded, err := Load(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sitecheck: %v\n", err)
			return 2
		}
		names[i], objs[i] = name, loaded
	}
	code := 0
	for _, f := range Check(names[0], names[1], objs[0], objs[1]) {
		fmt.Println(f)
		if f.Fail {
			code = 1
		}
	}
	return code
}
