package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/google/cel-go/cel"
	"gopkg.in/yaml.v3"
)

func main() {
	raw, _ := os.ReadFile(os.Args[1])
	var doc struct {
		Spec struct {
			Validations []struct{ Expression, Message string } `yaml:"validations"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	var expr string
	for _, v := range doc.Spec.Validations {
		if strings.Contains(v.Message, "fixed tcpdump command") {
			expr = strings.ReplaceAll(v.Expression, "variables.added", "added")
		}
	}
	env, _ := cel.NewEnv(cel.Variable("added", cel.ListType(cel.DynType)))
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		panic(iss.Err())
	}
	prg, _ := env.Program(ast)
	head := []string{"timeout", "600", "tcpdump", "-n", "-l", "-tttt", "-s", "128", "-c", "100000", "-i", "any", "-Z", "root"}
	cmd := func(tail ...string) []interface{} {
		var o []interface{}
		for _, w := range append(append([]string{}, head...), tail...) {
			o = append(o, w)
		}
		return o
	}
	setHead := func(i int, v string) []interface{} { c := cmd("tcp"); c[i] = v; return c }
	cases := []struct {
		name string
		c    []interface{}
		want bool
	}{
		{"no filter at all (14 words)", cmd(), true},
		{"13 words", cmd()[:13], false},
		{"-Z other user", func() []interface{} { c := cmd("tcp"); c[13] = "nobody"; return c }(), false},
		{"one protocol word", cmd("tcp"), true},
		{"full filter", cmd("host", "10.0.0.5", "and", "tcp", "and", "port", "443"), true},
		{"ipv6 peer", cmd("host", "fd00::5", "tcp"), true},
		{"extra -w", cmd("tcp", "-w", "/x"), false},
		{"-w first in filter", cmd("-w", "/x"), false},
		{"-z in middle", cmd("host", "10.0.0.5", "-z", "sh", "tcp"), false},
		{"-s in filter", cmd("tcp", "-s", "9000"), false},
		{"too long", cmd("host", "10.0.0.5", "and", "tcp", "and", "port", "443", "and"), false},
		{"six digit port", cmd("tcp", "and", "port", "123456"), false},
		{"timeout 3600", setHead(1, "3600"), true},
		{"timeout 3601", setHead(1, "3601"), false},
		{"timeout 0", setHead(1, "0"), false},
		{"reordered prefix", setHead(2, "sh"), false},
		{"other binary", setHead(0, "sh"), false},
		{"snaplen 9000", setHead(7, "9000"), false},
		{"packets unlimited", setHead(9, "0"), false},
	}
	bad := 0
	for _, c := range cases {
		out, _, err := prg.Eval(map[string]interface{}{"added": []interface{}{map[string]interface{}{"command": c.c}}})
		got := err == nil && out.Value() == true
		if got != c.want {
			bad++
			fmt.Println("WRONG:", c.name, "got", got, "err", err)
		} else {
			fmt.Println("ok   ", c.name)
		}
	}
	os.Exit(bad)
}
