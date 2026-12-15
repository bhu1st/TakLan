//go:build !windows

package sysinfo

import "io"

type noopMutex struct{}

func (noopMutex) Close() error { return nil }

func AcquireMutex(name string) (io.Closer, bool, error) {
	return noopMutex{}, true, nil
}
