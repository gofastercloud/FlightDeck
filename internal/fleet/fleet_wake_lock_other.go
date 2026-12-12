//go:build !unix

package fleet

import "os"

func lockFleetWakeFile(_ *os.File) error {
	return nil
}

func unlockFleetWakeFile(_ *os.File) {}
