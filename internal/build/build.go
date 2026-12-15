package build

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"stiletto/internal/spec"
)

func Binary(ctx context.Context, sources fs.FS, s spec.Spec, data []byte, dest string) error {
	dir, e := os.MkdirTemp("", "stiletto-build-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	if e = fs.WalkDir(sources, ".", func(name string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if strings.HasSuffix(name, "_test.go") {
			return nil
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if d.IsDir() {
			return os.MkdirAll(dst, 0700)
		}
		buf, e := fs.ReadFile(sources, name)
		if e != nil {
			return e
		}
		return os.WriteFile(dst, buf, 0600)
	}); e != nil {
		return e
	}
	dst := filepath.Join(dir, "cmd", "spider")
	if e = os.MkdirAll(dst, 0700); e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(dst, "spider.yaml"), data, 0600); e != nil {
		return e
	}
	if e = os.Rename(filepath.Join(dir, "stiletto-logo.jpeg"), filepath.Join(dst, "stiletto-logo.jpeg")); e != nil {
		return e
	}
	var fields strings.Builder
	for i, k := range s.Names() {
		typ := "string"
		switch s.Fields[k].Type {
		case "urls":
			typ = "[]string"
		case "int":
			typ = "int64"
		case "number", "currency":
			typ = "float64"
		case "bool":
			typ = "bool"
		}
		fmt.Fprintf(&fields, "Field%d %s %s\n", i+1, typ, strconv.Quote("json:"+strconv.Quote(k)))
	}
	src := `package main
import ("context";"embed";"fmt";"os";"os/signal";"syscall";"stiletto/internal/runner")
//go:embed spider.yaml
var data []byte
//go:embed stiletto-logo.jpeg
var assets embed.FS
type Record struct {
` + fields.String() + `}
func main(){
 ctx,cancel:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
 code,err:=runner.Execute(ctx,data,os.Args[1:],os.Stdout,os.Stderr,assets)
 cancel()
 if err!=nil{fmt.Fprintln(os.Stderr,err);if code==0{code=1}}
 os.Exit(code)
}
`
	if e = os.WriteFile(filepath.Join(dst, "main.go"), []byte(src), 0600); e != nil {
		return e
	}
	out, e := filepath.Abs(dest)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(out), 0755); e != nil {
		return e
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", out, "./cmd/spider")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=readonly")
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
