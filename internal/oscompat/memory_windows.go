//go:build windows

package oscompat

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MemoryStatus holds host physical memory counters in bytes.
type MemoryStatus struct {
	TotalBytes     uint64
	FreeBytes      uint64
	AvailableBytes uint64
}

var (
	kernel32DLL             = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatus  = kernel32DLL.NewProc("GlobalMemoryStatusEx")
	procK32GetProcessMemory = kernel32DLL.NewProc("K32GetProcessMemoryInfo")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// SystemMemory reads host physical memory via GlobalMemoryStatusEx.
func SystemMemory() (*MemoryStatus, error) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r1, _, err := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if r1 == 0 {
		return nil, fmt.Errorf("GlobalMemoryStatusEx: %w", err)
	}
	return &MemoryStatus{
		TotalBytes:     ms.TotalPhys,
		FreeBytes:      ms.AvailPhys,
		AvailableBytes: ms.AvailPhys,
	}, nil
}

// AvailableRAMMB returns available physical RAM in MiB.
func AvailableRAMMB() (int, error) {
	st, err := SystemMemory()
	if err != nil {
		return 0, err
	}
	return int(st.AvailableBytes / (1024 * 1024)), nil
}
