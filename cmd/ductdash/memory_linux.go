package main

import "syscall"

// prSetTHPDisable is PR_SET_THP_DISABLE from linux/prctl.h.
const prSetTHPDisable = 41

// disableHugePages turns off transparent huge pages for the process. If they are always on in the system
// (enabled=always), the kernel gives the heap and the SQLite cache 2 MB chunks, and even those
// that need only a couple of pages count as used.
func disableHugePages() error {
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetTHPDisable, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
