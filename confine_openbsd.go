package main

import "golang.org/x/sys/unix"

func confine() error { return unix.Pledge("stdio", "") }
