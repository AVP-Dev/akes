//go:build windows

package oscompat

import (
	"context"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProcessTree tracks a Windows Job Object wrapping the spawned process and all descendants.
type ProcessTree struct {
	mu  sync.Mutex
	pid int
	job windows.Handle
}

// ConfigureProcessGroup isolates cmd into a new Windows process group.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

// ConfigureProcessGroupCancel isolates cmd (created with CommandContext) and kills its process group on cancel.
func ConfigureProcessGroupCancel(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	ConfigureProcessGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return nil
		}
		return KillProcessGroup(cmd.Process.Pid)
	}
}

// AttachProcessTree binds cmd.Process to a Windows Job Object with KILL_ON_JOB_CLOSE.
func AttachProcessTree(cmd *exec.Cmd) *ProcessTree {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return &ProcessTree{}
	}
	pid := cmd.Process.Pid
	pt := &ProcessTree{pid: pid}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return pt
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return pt
	}
	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return pt
	}
	err = windows.AssignProcessToJobObject(job, procHandle)
	_ = windows.CloseHandle(procHandle)
	if err != nil {
		_ = windows.CloseHandle(job)
		return pt
	}
	pt.job = job
	return pt
}

// Kill terminates the Job Object (all descendants) or falls back to descendant snapshot kill.
func (t *ProcessTree) Kill() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	job := t.job
	pid := t.pid
	t.mu.Unlock()
	if job != 0 {
		return windows.TerminateJobObject(job, 1)
	}
	if pid > 0 {
		return KillProcessGroup(pid)
	}
	return nil
}

// Release closes the Job Object handle (terminating any lingering descendants via KILL_ON_JOB_CLOSE).
func (t *ProcessTree) Release() {
	if t == nil {
		return
	}
	t.mu.Lock()
	job := t.job
	t.job = 0
	t.mu.Unlock()
	if job != 0 {
		_ = windows.CloseHandle(job)
	}
}

// KillProcessGroup terminates pid and its Windows process-tree descendants via Toolhelp32 snapshot.
func KillProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	pids := collectDescendantPIDs(pid)
	for i := len(pids) - 1; i >= 0; i-- {
		terminatePID(pids[i])
	}
	terminatePID(pid)
	return nil
}

func terminatePID(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	_ = windows.TerminateProcess(h, 1)
	_ = windows.CloseHandle(h)
}

func collectDescendantPIDs(rootPID int) []int {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil
	}
	children := make(map[int][]int)
	for {
		children[int(entry.ParentProcessID)] = append(children[int(entry.ParentProcessID)], int(entry.ProcessID))
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}
	var out []int
	seen := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
				queue = append(queue, ch)
			}
		}
	}
	return out
}

// MeasureWindowsProcessTree counts active non-zombie processes and total WorkingSetSize RSS bytes under rootPID.
func MeasureWindowsProcessTree(rootPID int) (procCount int, totalRSSBytes int64) {
	if rootPID <= 0 {
		return 0, 0
	}
	pids := append([]int{rootPID}, collectDescendantPIDs(rootPID)...)
	for _, p := range pids {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, uint32(p))
		if err != nil {
			continue
		}
		var code uint32
		if windows.GetExitCodeProcess(h, &code) == nil && code != 259 { // STILL_ACTIVE == 259
			_ = windows.CloseHandle(h)
			continue
		}
		procCount++
		totalRSSBytes += processWorkingSetBytes(h)
		_ = windows.CloseHandle(h)
	}
	return procCount, totalRSSBytes
}

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func processWorkingSetBytes(h windows.Handle) int64 {
	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, _ := procK32GetProcessMemory.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r1 == 0 {
		return 0
	}
	return int64(pmc.WorkingSetSize)
}

// IsProcessAlive reports whether pid is currently active on Windows.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

// ProcessStartTime returns the UTC creation timestamp of pid via GetProcessTimes.
func ProcessStartTime(_ context.Context, pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var ct, et, kt, ut windows.Filetime
	if err := windows.GetProcessTimes(h, &ct, &et, &kt, &ut); err != nil {
		return ""
	}
	return time.Unix(0, ct.Nanoseconds()).UTC().Format(time.RFC3339)
}
