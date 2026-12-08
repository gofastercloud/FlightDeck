//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

func termSize() (width, height int) {
	var ws struct {
		Row, Col, Xpixel, Ypixel uint16
	}
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		os.Stdout.Fd(),
		uintptr(syscall.TIOCGWINSZ),
		uintptr(unsafe.Pointer(&ws)),
	)
	if errno == 0 && ws.Col >= 20 {
		return int(ws.Col), int(ws.Row)
	}
	return termSizeFromEnv()
}

func notifyResize(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGWINCH)
}
