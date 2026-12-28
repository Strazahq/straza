//go:build windows

package agentguard

import (
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processReader returns what Windows says about a process: its parent and its
// program from one snapshot of the process table, and its start from the
// process itself.
func processReader() func(pid int) (processInfo, bool) {
	table := processTable()
	return func(pid int) (processInfo, bool) {
		entry, ok := table[uint32(pid)] // #nosec G115 -- a Windows process id fits a uint32
		if !ok {
			return processInfo{}, false
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) // #nosec G115 -- as above
		if err != nil {
			return processInfo{}, false
		}
		defer func() { _ = windows.CloseHandle(h) }()
		var created, exited, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
			return processInfo{}, false
		}
		return startedProcess(entry, created), true
	}
}

// startedProcess is the process of entry that Windows created at created.
// Windows keeps the id of a parent that has ended, so began says when.
func startedProcess(entry windows.ProcessEntry32, created windows.Filetime) processInfo {
	ns := created.Nanoseconds()
	return processInfo{parent: int(entry.ParentProcessID), start: strconv.FormatInt(ns, 10), began: ns,
		program: windows.UTF16ToString(entry.ExeFile[:])}
}

// processTable returns every process on the machine by its id, and nothing
// when the process table cannot be read.
func processTable() map[uint32]windows.ProcessEntry32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = windows.CloseHandle(snap) }()
	table := map[uint32]windows.ProcessEntry32{}
	entry := windows.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		table[entry.ProcessID] = entry
	}
	return table
}
