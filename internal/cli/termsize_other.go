//go:build !unix

package cli

import "os"

func termSize() (width, height int) {
	return termSizeFromEnv()
}

func notifyResize(ch chan<- os.Signal) {}
