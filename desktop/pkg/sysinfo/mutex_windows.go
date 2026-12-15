//go:build windows

package sysinfo

import (
	"io"

	"golang.org/x/sys/windows"
)

type windowsMutex struct {
	handle windows.Handle
}

func (m *windowsMutex) Close() error {
	if m.handle != 0 {
		err := windows.CloseHandle(m.handle)
		m.handle = 0
		return err
	}
	return nil
}

// AcquireMutex acquires a Windows session-local named mutex (e.g. `Local\TakLanAgent`).
// Returns (closer, true, nil) when acquired, or (nil, false, nil) if already held.
func AcquireMutex(name string) (io.Closer, bool, error) {
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	handle, err := windows.CreateMutex(nil, false, ptr)
	if handle == 0 {
		return nil, false, err
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(handle)
		return nil, false, nil
	}
	return &windowsMutex{handle: handle}, true, nil
}
