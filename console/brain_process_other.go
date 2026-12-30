//go:build !unix

package main

import "os/exec"

func cancelProcessGroup(*exec.Cmd) {}
