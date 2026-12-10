//go:build linux

// Package termios names the terminal-attribute ioctls the fake CLIs use, which differ by OS.
package termios

import "golang.org/x/sys/unix"

// Get and Set are the requests for unix.IoctlGetTermios and unix.IoctlSetTermios.
const (
	Get uint = unix.TCGETS
	Set uint = unix.TCSETS
)
