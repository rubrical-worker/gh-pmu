package cmd

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWNetGetConnection = windows.NewLazySystemDLL("mpr.dll").NewProc("WNetGetConnectionW")

// driveShare returns the share that drive, such as Z:, is mapped to, and "" for
// a drive that is not mapped to one. WNetGetConnectionW is asked about a drive
// of this machine: of a link target it is given at most the drive letter, never
// a host or a path. Its return codes are listed at
// https://learn.microsoft.com/en-us/windows/win32/api/winnetwk/nf-winnetwk-wnetgetconnectionw
func driveShare(drive string) (string, error) {
	if err := procWNetGetConnection.Find(); err != nil {
		return "", err
	}
	local, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	// A longer name is an error, which refuses the link.
	var remote [1024]uint16
	length := uint32(len(remote))
	// #nosec G103 -- each pointer is to a local value that lives through the call, and length is the size of remote
	status, _, _ := procWNetGetConnection.Call(uintptr(unsafe.Pointer(local)), uintptr(unsafe.Pointer(&remote[0])), uintptr(unsafe.Pointer(&length)))
	switch code := windows.Errno(status); code {
	case windows.ERROR_SUCCESS:
		return windows.UTF16ToString(remote[:]), nil
	case windows.ERROR_NOT_CONNECTED:
		return "", nil
	default:
		return "", code
	}
}
